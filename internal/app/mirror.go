package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/berth/internal/assets"
	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/ops"
)

// The package mirror (docs/guides/mirror.md; berth-only). An org in mirror mode (org.env's
// BERTH_MIRROR=on) takes its Go modules, npm and PyPI packages from berth-mirror, one container per
// engine host, so those registries leave its allowlist. The setting is saved by `fw mirror on|off`
// and taken at the org's next up or restart, like any other setting of its container:
// config/mirror says what the running container was made with.
//
// The mirror is attached to the org's network after the container starts and detached before compose
// recreates or removes it, or the network couldn't be removed. An org with mirror mode off, and
// never on, costs none of this: no engine call is made for it.

// mirrorSpecLabel says which image and arguments the mirror container was made with.
const mirrorSpecLabel = "berth.mirror"

// mirroredHosts are the registries the mirror serves. init-firewall.sh leaves them out of its own
// lists for an org in mirror mode; what firewall.txt names itself stays until its owner removes it.
var mirroredHosts = []string{"registry.npmjs.org", "registry.yarnpkg.com", "proxy.golang.org", "sum.golang.org",
	"pypi.org", "files.pythonhosted.org"}

// mirrorWanted is whether o's next start is in mirror mode. A value that is neither is an error:
// guessing would give the org more, or less, than its owner asked for.
func (a *App) mirrorWanted(o string) (bool, error) {
	v := strings.Trim(strings.TrimSpace(a.env(o, contract.MirrorVar)), `"'`)
	switch v {
	case "on":
		return true, nil
	case "", "off":
		return false, nil
	}
	return false, ops.State("%s's org.env has %s=%q: it is on or off (%s fw %s mirror on|off)", o, contract.MirrorVar, v, Tool, o)
}

func (a *App) mirrorFile(o string) string { return path.Join(a.Orgs.Dir, o, "config", "mirror") }

// mirrorApplied is whether o's container was made in mirror mode.
func (a *App) mirrorApplied(o string) bool { return a.isFile(a.mirrorFile(o)) }

// mirrorEngine refuses an engine that can't attach a second container to an org's network.
func (a *App) mirrorEngine() error {
	if a.Host.EngineName() == host.EngineApple {
		return &ops.Error{Kind: ops.KindRefused, Code: 1, Msg: "mirror mode isn't available with Apple's container: the mirror can't be attached to an org's network there (docs/guides/mirror.md)"}
	}
	return nil
}

func orgNetwork(o string) string { return contract.Container(o) + "_default" }

// withMirror runs a compose up or down of o, with the mirror brought up, attached or detached
// around it as o's mode asks.
func (a *App) withMirror(ctx context.Context, o, verb string, run func() error) error {
	applied := a.mirrorApplied(o)
	switch verb {
	case "down":
		if !applied {
			return run()
		}
		a.detachMirror(ctx, o)
		if err := run(); err != nil {
			return err
		}
		return a.removeIfThere(a.mirrorFile(o))
	case "up":
	default:
		return run()
	}
	wanted, err := a.mirrorWanted(o)
	if err != nil {
		return err
	}
	if !wanted && !applied {
		return run()
	}
	// Everything that can fail on the mirror's side fails here, before the org's container is
	// touched.
	if wanted {
		if err := a.mirrorEngine(); err != nil {
			return err
		}
		a.Progress.Step("mirror", "starting the package mirror")
		if err := a.ensureMirror(ctx); err != nil {
			return fmt.Errorf("%s is in mirror mode and the package mirror isn't ready, so nothing was restarted: %w", o, err)
		}
	}
	if applied {
		a.detachMirror(ctx, o)
	}
	set := func(on bool) error {
		if !on {
			return a.removeIfThere(a.mirrorFile(o))
		}
		if err := a.Host.FS.MkdirAll(path.Dir(a.mirrorFile(o)), 0o755); err != nil {
			return err
		}
		return a.Host.FS.WriteFileAtomic(a.mirrorFile(o), []byte(contract.MirrorURL+"\n"), 0o644)
	}
	if err := set(wanted); err != nil {
		return err
	}
	if err := run(); err != nil {
		// The container that was there may still be: it keeps what it had.
		if rerr := set(applied); rerr != nil {
			return errors.Join(err, rerr)
		}
		if applied {
			if aerr := a.attachMirror(ctx, o); aerr != nil {
				sayf(a.Stderr, "%s: %v\n", Tool, aerr)
			}
		}
		return err
	}
	if !wanted {
		return nil
	}
	return a.attachMirror(ctx, o)
}

func (a *App) removeIfThere(p string) error {
	if err := a.Host.FS.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// attachMirror gives the mirror its name on o's network.
func (a *App) attachMirror(ctx context.Context, o string) error {
	err := a.quietRun(ctx, "docker", "network", "connect", "--alias", contract.MirrorName, orgNetwork(o), contract.MirrorContainer)
	if err == nil {
		return nil
	}
	if m, ok := a.inspectMirror(ctx); ok && slices.Contains(m.networks, orgNetwork(o)) {
		return nil
	}
	return fmt.Errorf("couldn't attach %s to %s's network, so package installs fail in it until it is (%s restart %s tries again): %w",
		contract.MirrorContainer, o, Tool, o, err)
}

// detachMirror takes the mirror off o's network. It may not be on it, or not be there at all; if it
// is and stays, the compose command that follows says so.
func (a *App) detachMirror(ctx context.Context, o string) {
	_ = a.quietRun(ctx, "docker", "network", "disconnect", orgNetwork(o), contract.MirrorContainer)
}

type mirrorState struct {
	spec     string
	running  bool
	networks []string
}

func (a *App) inspectMirror(ctx context.Context) (mirrorState, bool) {
	out, err := a.capture(ctx, true, "docker", "inspect", "-f",
		`{{index .Config.Labels "`+mirrorSpecLabel+`"}}|{{.State.Running}}|{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}`,
		contract.MirrorContainer)
	if err != nil {
		return mirrorState{}, false
	}
	f := strings.SplitN(strings.TrimSpace(out), "|", 3)
	if len(f) != 3 {
		return mirrorState{}, false
	}
	return mirrorState{spec: f[0], running: f[1] == "true", networks: strings.Fields(f[2])}, true
}

// mirrorRunArgs are the `docker run` arguments of the mirror: no published port, a read-only root,
// no capability, and its cache volume the only thing it writes. It doesn't forward packets between
// the org networks it is on.
func mirrorRunArgs(tag, spec string, goHosts []string) []string {
	args := []string{"run", "-d", "--name", contract.MirrorContainer, "--restart", "always",
		"--label", mirrorSpecLabel + "=" + spec, "--network", "bridge",
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--sysctl", "net.ipv4.ip_forward=0", "--memory", "1g", "--pids-limit", "512",
		"-v", contract.MirrorVolume + ":/cache", tag, "mirror"}
	for _, h := range goHosts {
		args = append(args, "--go-host", h)
	}
	return args
}

// ensureMirror leaves a mirror of this berth's build running and answering. One from another build,
// or with other settings, is replaced, and put back on the networks it was on: the orgs' containers
// aren't touched.
func (a *App) ensureMirror(ctx context.Context) error {
	set, _, err := a.composeAssets()
	if err != nil {
		return err
	}
	if set.EgressTag == "" {
		return errors.New("the package mirror needs berth's own compose files")
	}
	goHosts := strings.FieldsFunc(a.State.MirrorGoHosts, func(r rune) bool { return r == ',' })
	slices.Sort(goHosts)
	spec := set.EgressTag + " " + strings.Join(goHosts, ",")
	m, there := a.inspectMirror(ctx)
	if there && m.spec == spec {
		if !m.running {
			if err := a.quietRun(ctx, "docker", "start", contract.MirrorContainer); err != nil {
				return fmt.Errorf("starting %s: %w", contract.MirrorContainer, err)
			}
		}
		return a.mirrorAnswers(ctx)
	}
	if err := a.egressImage(ctx, set); err != nil {
		return err
	}
	if there {
		sayf(a.Stdout, "Replacing %s (a new build or new settings). No org is restarted; an install running in one may fail once.\n", contract.MirrorContainer)
		if err := a.quietRun(ctx, "docker", "rm", "-f", contract.MirrorContainer); err != nil {
			return fmt.Errorf("removing the old %s: %w", contract.MirrorContainer, err)
		}
	}
	if _, err := a.capture(ctx, true, append([]string{"docker"}, mirrorRunArgs(set.EgressTag, spec, goHosts)...)...); err != nil {
		// Another up can have started it between the look and here.
		if again, ok := a.inspectMirror(ctx); !ok || again.spec != spec {
			return fmt.Errorf("starting %s: %w", contract.MirrorContainer, err)
		}
	}
	for _, n := range m.networks {
		if !strings.HasPrefix(n, contract.Container("")) {
			continue
		}
		if err := a.quietRun(ctx, "docker", "network", "connect", "--alias", contract.MirrorName, n, contract.MirrorContainer); err != nil {
			sayf(a.Stderr, "%s: couldn't attach the new %s to %s; package installs there fail until that org's next restart\n", Tool, contract.MirrorContainer, n)
		}
	}
	return a.mirrorAnswers(ctx)
}

// mirrorAnswers waits a little for the mirror to serve.
func (a *App) mirrorAnswers(ctx context.Context) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = a.quietRun(ctx, "docker", "exec", contract.MirrorContainer, "/berth-egress", "healthcheck"); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("%s doesn't answer (docker logs %s): %w", contract.MirrorContainer, contract.MirrorContainer, err)
}

// publishedEgressImage is the released berth-egress this build pulls, as publishedImage is.
func (a *App) publishedEgressImage() string {
	src := assets.PublishedEgressImage
	if v := a.Getenv("BERTH_PUBLISHED_EGRESS_IMAGE"); v != "" {
		src = v
	}
	if src == "none" {
		return ""
	}
	return src
}

// egressImage makes sure set's berth-egress image is there: pulled by the release's digest, else
// built.
func (a *App) egressImage(ctx context.Context, set assets.Set) error {
	if a.quietRun(ctx, "docker", "image", "inspect", set.EgressTag) == nil {
		return nil
	}
	if src := a.publishedEgressImage(); src != "" {
		sayf(a.Stderr, "%s: pulling the released image %s\n", Tool, src)
		if err := a.passthrough(ctx, false, "docker", "pull", src); err == nil {
			if err := a.quietRun(ctx, "docker", "tag", src, set.EgressTag); err == nil {
				return nil
			}
		}
		sayf(a.Stderr, "%s: couldn't pull it; building the image locally instead\n", Tool)
	}
	if err := a.passthrough(ctx, false, "docker", "build", "-t", set.EgressTag, set.EgressDir); err != nil {
		return fmt.Errorf("building %s: %w", set.EgressTag, err)
	}
	return nil
}

// registryEntries are firewall.txt's own lines that let the org reach a registry the mirror serves:
// the name, or a domain above it.
func registryEntries(firewall []byte) []string {
	var out []string
	for _, line := range fileLines(firewall) {
		e, _, _ := strings.Cut(line, "#")
		e = strings.TrimSpace(e)
		name := strings.TrimPrefix(e, "*.")
		if name == "" || strings.HasPrefix(e, "@") || strings.ContainsAny(e, " \t") || !strings.Contains(name, ".") {
			continue
		}
		if slices.ContainsFunc(mirroredHosts, func(h string) bool { return h == name || strings.HasSuffix(h, "."+name) }) {
			out = append(out, e)
		}
	}
	return out
}

// fwMirror is `berth fw <org> mirror [on|off]`.
func (a *App) fwMirror(ctx context.Context, o string, firewall []byte, args []string) error {
	usage := fmt.Errorf("usage: %s fw %s mirror [on|off]", Tool, o)
	switch {
	case len(args) > 1:
		return usage
	case len(args) == 1:
		if args[0] != "on" && args[0] != "off" {
			return usage
		}
		return a.setMirror(o, args[0], firewall)
	}
	wanted, err := a.mirrorWanted(o)
	if err != nil {
		return err
	}
	mode := "off"
	if wanted {
		mode = "on"
	}
	sayf(a.Stdout, "mirror mode: %s\n", mode)
	applied := a.mirrorApplied(o)
	if applied != wanted && a.running(ctx, o) {
		was := "without"
		if applied {
			was = "with"
		}
		sayf(a.Stdout, "The running container was made %s it: that changes with %s restart %s, which stops the work running in it.\n", was, Tool, o)
	}
	if wanted || applied {
		state := "not there (the next up starts it)"
		if m, ok := a.inspectMirror(ctx); ok {
			switch {
			case !m.running:
				state = "stopped: package installs fail"
			case applied && !slices.Contains(m.networks, orgNetwork(o)):
				state = fmt.Sprintf("running, but not on %s's network: package installs fail", o)
			default:
				state = "running"
			}
		}
		sayf(a.Stdout, "%s: %s\n", contract.MirrorContainer, state)
		a.sayRegistryEntries(o, firewall)
	}
	return nil
}

func (a *App) setMirror(o, mode string, firewall []byte) error {
	if err := a.writable(o, "change "+o+"'s mirror mode"); err != nil {
		return err
	}
	if mode == "on" {
		if err := a.mirrorEngine(); err != nil {
			return err
		}
	}
	if err := a.Orgs.Set(o, contract.MirrorVar, mode); err != nil { // under the state root's lock
		return err
	}
	sayf(a.Stdout, "Mirror mode %s for %s. Nothing was restarted: it applies at %s restart %s, which stops the work running in it.\n", mode, o, Tool, o)
	if mode == "on" {
		a.sayRegistryEntries(o, firewall)
	}
	return nil
}

// sayRegistryEntries proposes removing what firewall.txt still lets the org reach past the mirror.
// berth doesn't edit those lines itself.
func (a *App) sayRegistryEntries(o string, firewall []byte) {
	entries := registryEntries(firewall)
	if len(entries) == 0 {
		return
	}
	sayf(a.Stdout, "firewall.txt still lets %s reach a registry the mirror serves. berth leaves those lines; to remove them:\n", o)
	quoted := make([]string, len(entries))
	for i, e := range entries {
		quoted[i] = e
		if strings.Contains(e, "*") {
			quoted[i] = "'" + e + "'"
		}
	}
	sayf(a.Stdout, "  %s fw %s deny %s\n", Tool, o, strings.Join(quoted, " "))
}
