package ops

import (
	"archive/tar"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/berth/internal/contract"
)

// Inspect (berth.inspect/v1): what a running org's container holds in its environment, by name and
// kind of value, and what is mounted in it. It only reads: the engine's inspect of the container
// and its image, the org's files on its host, and a copy of the supervised processes' specs out of
// the container. It never starts, stops, execs into or changes it.
//
// Values are classified here (ClassifyValue) and dropped. Nothing from the engine's answers or the
// files goes into the document but names, mount targets and kinds: every reason is a fixed string,
// never an error's text, which could quote what was read.

// Inspect's sources of environment variables, and InspectContainer: a variable set in the
// container's configuration that none of them accounts for.
const (
	InspectImage     = "image"
	InspectCompose   = "compose"
	InspectOrg       = "org"
	InspectProcesses = "processes"
	InspectContainer = "container"
)

// A source's status.
const (
	StatusInspected = "inspected"
	StatusUnknown   = "unknown"
)

// A mount's kinds, beyond the engine's own (bind, volume, tmpfs), and its flags.
const (
	MountSocket = "socket"
	MountTmpfs  = "tmpfs"
	// FlagDaemonSocket is a container engine's socket, or a directory that holds one.
	FlagDaemonSocket = "daemon-socket"
	// FlagCredentials is a place where keys, tokens or logins are kept, or one that holds such a
	// place.
	FlagCredentials = "credentials"
	// FlagHostRoot is the host's whole filesystem.
	FlagHostRoot = "host-root"
	// FlagUnknown is a bind-mounted directory whose entries berth couldn't all look at, for sockets:
	// it may hold one.
	FlagUnknown = "unknown"
)

// composeVars are what compose.yml's environment: adds to every org (host.NewOrgSpec);
// compose.mediated.yml's adds BERTH_CREDENTIALS to them.
var composeVars = []string{"ORG", "HOST_UID", "HOST_GID"}

// daemonSockets are the container engines' sockets, by file name, and daemonDirs the directories
// they are usually in, on a host or in a container.
var (
	daemonSockets = []string{"docker.sock", "podman.sock", "containerd.sock", "crio.sock", "dockerd.sock", "buildkitd.sock", "cri-dockerd.sock", "docker.raw.sock"}
	daemonDirs    = []string{"/run", "/var/run", "/run/docker", "/var/run/docker", "/run/podman", "/var/run/podman", "/run/containerd", "/var/run/containerd", "/run/crio", "/var/run/crio", "/run/buildkit", "/run/user"}
)

// credentialPaths are where the container keeps keys, tokens and logins, and credentialNames the
// directories that do wherever they are.
var (
	credentialPaths = []string{
		"/opt/claude-secrets", contract.SecretsEnv, contract.ClaudeDir, "/home/node/.config", "/home/node/.ssh",
		"/home/node/.aws", "/home/node/.kube", "/home/node/.docker", "/home/node/.gnupg", "/root", "/etc/ssh", "/run/secrets",
	}
	credentialNames = []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure", "gcloud", ".claude", "secrets"}
)

// maxSpec is the largest supervised process spec that is read, and maxDirEntries the most entries of
// a bind-mounted directory that are looked at for sockets.
const (
	maxSpec       = 1 << 20
	maxDirEntries = 1000
)

// engineInspect is what berth reads of `docker inspect` (Podman's is the same).
type engineInspect struct {
	State *struct {
		Running   bool
		StartedAt string
	}
	Image  string
	Config *struct{ Env []string }
	Mounts []struct {
		Type, Source, Destination string
		RW                        bool
	}
	HostConfig struct{ Tmpfs map[string]string }
}

// GetInspect is GET /v1/orgs/{org}/inspect.
func GetInspect(ctx context.Context, s System, org string) (Inspect, error) {
	out := Inspect{Schema: "berth.inspect/v1", Org: org, State: StatusUnknown,
		Sources: []InspectSource{}, Environment: []InspectVar{}, Mounts: []InspectMount{}}
	if err := NeedOrg(s, org); err != nil {
		return out, err
	}
	none := func(state, reason string) (Inspect, error) {
		out.State, out.Reason = state, reason
		for _, n := range []string{InspectImage, InspectCompose, InspectOrg, InspectProcesses} {
			out.Sources = append(out.Sources, InspectSource{Name: n, Status: StatusUnknown, Reason: reason})
		}
		return out, nil
	}
	name := contract.Container(org)
	list, err := s.Capture(ctx, true, "docker", "ps", "--format", "{{.Names}}")
	if err != nil {
		return none(StatusUnknown, "the container engine didn't list its containers")
	}
	if !slices.Contains(strings.Split(list, "\n"), name) {
		return none("stopped", "the container isn't running")
	}
	raw, err := s.Capture(ctx, true, "docker", "inspect", "-f", "{{json .}}", name)
	var c engineInspect
	if err != nil || json.Unmarshal([]byte(raw), &c) != nil || c.State == nil || c.Config == nil {
		return none(StatusUnknown, "berth couldn't read the container's configuration from its engine")
	}
	if !c.State.Running {
		return none("stopped", "the container isn't running")
	}
	out.State, out.Inspected = "running", true

	in := inspection{sources: map[string]string{}}
	in.containerEnv(ctx, s, org, c)
	in.orgFiles(s, org, c.State.StartedAt)
	in.processes(ctx, s, name, c.Config.Env)

	for _, n := range []string{InspectImage, InspectCompose, InspectOrg, InspectProcesses} {
		src := InspectSource{Name: n, Status: StatusInspected, Reason: in.sources[n]}
		if src.Reason != "" {
			src.Status = StatusUnknown
		}
		out.Sources = append(out.Sources, src)
	}
	slices.SortFunc(in.vars, func(a, b InspectVar) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Source, b.Source), cmp.Compare(a.Process, b.Process), cmp.Compare(a.Kind, b.Kind))
	})
	out.Environment = append(out.Environment, slices.Compact(in.vars)...)
	out.Mounts = inspectMounts(s, org, c)
	return out, nil
}

// inspection is the environment as it is gathered: the variables, and why a source is unknown.
type inspection struct {
	vars    []InspectVar
	sources map[string]string
}

func (in *inspection) add(name, source, process, kind string) {
	in.vars = append(in.vars, InspectVar{Name: name, Source: source, Process: process, Kind: kind})
}

// unknown records the first reason a source couldn't be seen.
func (in *inspection) unknown(source, reason string) {
	if in.sources[source] == "" {
		in.sources[source] = reason
	}
}

// containerEnv is the environment in the container's configuration: the image's, compose's and
// org.env's, each variable under the one it comes from. Every one is classified from the value the
// container has, whatever its source says.
func (in *inspection) containerEnv(ctx context.Context, s System, org string, c engineInspect) {
	image := map[string]bool{}
	var env []string
	var err error
	if c.Image != "" {
		var raw string
		raw, err = s.Capture(ctx, true, "docker", "image", "inspect", "-f", "{{json .Config.Env}}", c.Image)
		if err == nil {
			err = json.Unmarshal([]byte(raw), &env)
		}
	}
	if c.Image == "" || err != nil {
		in.unknown(InspectImage, "berth couldn't read the image's environment from the engine")
	}
	for _, kv := range env {
		image[kv] = true
	}
	orgVars := map[string]bool{}
	data, err := s.ReadFile(EnvPath(s, org))
	if err != nil {
		in.unknown(InspectOrg, "berth couldn't read org.env")
	}
	for _, l := range lines(data) {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, _, _ := strings.Cut(strings.TrimPrefix(l, "export "), "=")
		orgVars[strings.TrimSpace(k)] = true
	}
	for _, kv := range c.Config.Env {
		k, v, _ := strings.Cut(kv, "=")
		source := InspectContainer
		switch {
		case slices.Contains(composeVars, k), k == contract.CredentialsVar && v == CredentialsMediated:
			source = InspectCompose
		case orgVars[k]:
			source = InspectOrg
		case image[kv]:
			source = InspectImage
		}
		in.add(k, source, "", ClassifyValue(k, v))
	}
}

// orgFiles are the org's variables kept as files (#37), which the container's entrypoint exports
// from /config/secrets/env. A file or the directory written since the container started means the
// processes in it may still have what was there before: that is unknown.
func (in *inspection) orgFiles(s System, org, startedAt string) {
	dir := path.Join(s.OrgsDir(), org, "config", "secrets", "env")
	di, err := s.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return // the org keeps none
	}
	unread := "berth couldn't read the org's variable files"
	if err != nil {
		in.unknown(InspectOrg, unread)
		return
	}
	names, err := s.DirNames(dir)
	if err != nil {
		in.unknown(InspectOrg, unread)
		return
	}
	started, ok := parseStartedAt(startedAt)
	changed := func(t time.Time) {
		// Second precision: a registered host's files are read over SFTP, which has no more.
		if !ok || !t.Before(started.Truncate(time.Second)) {
			in.unknown(InspectOrg, "the org's variable files changed since the container started: its processes may still have what was there before")
		}
	}
	changed(di.ModTime())
	for _, k := range names {
		if !envName.MatchString(k) {
			continue // secrets-env.sh exports nothing for it
		}
		p := path.Join(dir, k)
		fi, err := s.Stat(p)
		if err == nil && fi.IsDir() {
			continue
		}
		b, rerr := s.ReadFile(p)
		if err != nil || rerr != nil {
			in.unknown(InspectOrg, unread)
			in.add(k, InspectOrg, "", KindUnread)
			continue
		}
		changed(fi.ModTime())
		in.add(k, InspectOrg, "", ClassifyValue(k, strings.TrimRight(string(b), "\n")))
	}
}

// processes are the variables of the org's supervised processes (#216), from each one's spec as
// berth-proc keeps it under /run/berth/procs. The engine copies /run/berth out as a tar stream
// (`docker cp`), which runs nothing in the container; only the specs are read from it.
func (in *inspection) processes(ctx context.Context, s System, container string, env []string) {
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); k == "BERTH_PROC_DIR" {
			in.unknown(InspectProcesses, "BERTH_PROC_DIR moves the supervised processes' specs from where berth looks")
		}
	}
	r, w := io.Pipe()
	done := make(chan struct{})
	var vars []InspectVar
	var reason string
	go func() {
		defer close(done)
		vars, reason = readSpecs(r)
		_, _ = io.Copy(io.Discard, r) // the rest of the stream, so the copy can end
	}()
	err := s.Stream(ctx, w, "docker", "cp", container+":/run/berth", "-")
	_ = w.Close()
	<-done
	if err != nil {
		reason = "berth couldn't copy the supervised processes' specs out of the container"
	}
	if reason != "" {
		in.unknown(InspectProcesses, reason)
	}
	in.vars = append(in.vars, vars...)
}

// readSpecs reads the specs in a tar of /run/berth: procs/<name>/spec.json, under "berth/" or not.
// reason is why some process's variables may be missing from vars ("" when none are).
func readSpecs(r io.Reader) (vars []InspectVar, reason string) {
	const bad = "a supervised process's spec couldn't be read"
	specs := map[string]bool{} // each process's directory, and whether its spec was read
	t := tar.NewReader(r)
	entries := 0
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return vars, "berth couldn't read the copy of the supervised processes' specs"
		}
		entries++
		parts := strings.Split(strings.Trim(path.Clean("/"+h.Name), "/"), "/")
		if parts[0] == "berth" {
			parts = parts[1:]
		}
		if len(parts) == 0 || parts[0] != "procs" {
			continue
		}
		switch {
		case len(parts) <= 2:
			if h.Typeflag != tar.TypeDir {
				reason = bad // a link, or something berth-proc doesn't make
			} else if len(parts) == 2 && !specs[parts[1]] {
				specs[parts[1]] = false
			}
		case len(parts) == 3 && parts[2] == "spec.json":
			name := parts[1]
			var spec struct {
				Env map[string]string `json:"env"`
			}
			b, err := io.ReadAll(io.LimitReader(t, maxSpec+1))
			if h.Typeflag != tar.TypeReg || err != nil || len(b) > maxSpec || !procName.MatchString(name) || json.Unmarshal(b, &spec) != nil {
				reason = bad
				continue
			}
			specs[name] = true
			for k, v := range spec.Env {
				vars = append(vars, InspectVar{Name: k, Source: InspectProcesses, Process: name, Kind: ClassifyValue(k, v)})
			}
		}
	}
	if entries == 0 {
		return vars, "berth couldn't read the copy of the supervised processes' specs"
	}
	for _, read := range specs {
		if !read {
			reason = bad
		}
	}
	return vars, reason
}

// inspectMounts is every mount of the container, in target order.
func inspectMounts(s System, org string, c engineInspect) []InspectMount {
	// The socket mounts as listed, for each one's socket name: only its directory is in the engine's
	// answer.
	sockets := map[string]string{}
	if ms, err := ReadMounts(s, org); err == nil {
		for _, m := range ms {
			_, dst := m.Binding()
			sockets[dst] = path.Base(m.Target)
		}
	}
	out := []InspectMount{}
	seen := map[string]bool{}
	for _, m := range c.Mounts {
		kind := cmp.Or(m.Type, "bind")
		var names []string // the files the mount is, or holds, that may be a socket
		complete := true   // whether berth looked at every entry of a directory it is
		if kind == "bind" {
			names = []string{path.Base(m.Source), path.Base(m.Destination)}
			fi, err := s.Stat(m.Source)
			socket := (err == nil && fi.Mode()&fs.ModeSocket != 0) || isSocketName(m.Destination) || isSocketName(m.Source)
			if under(m.Destination, MountsRoot) {
				socket = true
				names = append(names, sockets[m.Destination])
			}
			if err == nil && fi.IsDir() {
				var held []string
				held, complete = heldSockets(s, m.Source)
				socket = socket || len(held) > 0
				names = append(names, held...)
			}
			if socket {
				kind = MountSocket
			}
		}
		seen[m.Destination] = true
		flags := mountFlags(m.Type, m.Source, m.Destination, names)
		if !complete {
			flags = append(flags, FlagUnknown)
		}
		out = append(out, InspectMount{Kind: kind, Target: m.Destination, ReadOnly: !m.RW, Flags: flags})
	}
	for target, opts := range c.HostConfig.Tmpfs {
		if !seen[target] {
			ro := slices.Contains(strings.Split(opts, ","), "ro")
			out = append(out, InspectMount{Kind: MountTmpfs, Target: target, ReadOnly: ro, Flags: mountFlags(MountTmpfs, "", target, nil)})
		}
	}
	slices.SortFunc(out, func(a, b InspectMount) int { return cmp.Compare(a.Target, b.Target) })
	return out
}

// heldSockets are the names of the sockets directly in dir, a bind mount's source on the host. Only
// its entries' names and types are read: nothing deeper, and no file's contents. complete is false if
// berth couldn't look at every entry, or there are more than maxDirEntries.
func heldSockets(s System, dir string) (held []string, complete bool) {
	names, err := s.DirNames(dir)
	if err != nil {
		return nil, false
	}
	complete = len(names) <= maxDirEntries
	if !complete {
		names = names[:maxDirEntries]
	}
	for _, n := range names {
		fi, err := s.Stat(path.Join(dir, n))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// gone since, or a link to nothing
		case err != nil:
			complete = false
		case fi.Mode()&fs.ModeSocket != 0:
			held = append(held, n)
		}
	}
	return held, complete
}

func isSocketName(p string) bool {
	return strings.HasSuffix(p, ".sock") || strings.HasSuffix(p, ".socket")
}

// under is whether p is dir or inside it.
func under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// mountFlags are what is sensitive about a mount. source is the host's path, for a bind mount.
func mountFlags(typ, source, target string, names []string) []string {
	flags := []string{}
	bind := typ == "" || typ == "bind"
	target = path.Clean(target)
	daemon := slices.ContainsFunc(names, func(n string) bool { return slices.Contains(daemonSockets, n) }) ||
		slices.Contains(daemonDirs, target)
	if bind {
		source = path.Clean(source)
		daemon = daemon || source == "/" || slices.Contains(daemonDirs, source) || isUserRuntime(source)
	}
	if daemon {
		flags = append(flags, FlagDaemonSocket)
	}
	credentials := slices.ContainsFunc(credentialPaths, func(p string) bool { return under(target, p) || under(p, target) })
	if bind {
		credentials = credentials || source == "/" || slices.Contains(credentialNames, path.Base(source))
	}
	if credentials {
		flags = append(flags, FlagCredentials)
	}
	if bind && source == "/" {
		flags = append(flags, FlagHostRoot)
	}
	return flags
}

// isUserRuntime is a user's runtime directory, or its podman or docker directory: where a rootless
// engine's socket is.
func isUserRuntime(p string) bool {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(p, "/var"), "/run/user/")
	if !ok {
		return false
	}
	_, sub, _ := strings.Cut(rest, "/")
	return sub == "" || sub == "podman" || sub == "docker"
}
