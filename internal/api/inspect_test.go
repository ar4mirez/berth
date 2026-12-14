package api

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ar4mirez/berth/internal/app"
	"github.com/ar4mirez/berth/internal/config"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/host/local"
	"github.com/ar4mirez/berth/internal/mcpsrv"
	"github.com/ar4mirez/berth/internal/ops"
)

// inspectFixtures are a value of each shape, put together at run time: none is a credential.
var inspectFixtures = map[string]struct{ value, kind string }{
	"T_GITHUB":        {"gh" + "p_R4nd0mFixtureValueForTests0123456789", ops.KindGitHubToken},
	"GITHUB_APP_KEY":  {"-----BEGIN RSA " + "PRIVATE KEY----- MIIfixtureAppKey", ops.KindGitHubAppKey},
	"T_ANTHROPIC":     {"sk-" + "ant-api03-FixtureFixtureFixture", ops.KindAnthropicKey},
	"T_OPENAI":        {"sk-" + "proj-FixtureFixtureFixtureFixture", ops.KindOpenAIKey},
	"T_PEM":           {"-----BEGIN OPENSSH " + "PRIVATE KEY----- b3BlbnNzaC1fixture", ops.KindPrivateKey},
	"T_OTHER":         {"postgres://app:hunter2fixture@db.example.com/app", ops.KindOtherCredential},
	"T_ENTROPY":       {"q7Jd2LmZ9xVbR4tYk8NpW3sF", ops.KindHighEntropy},
	"T_PLAIN_SETTING": {"plain-fixture-setting", ops.KindNone},
}

// engine answers what an inspect asks the engine for, with fixtures the test changes.
type engine struct {
	list, inspect, image string
	copy                 []byte
	fail                 map[string]bool // the verb that fails, after printing what it would have
	ran                  [][]string
}

func (e *engine) Run(_ context.Context, c host.Cmd) error {
	e.ran = append(e.ran, c.Args)
	verb, out := c.Args[1], ""
	switch verb {
	case "ps":
		out = e.list
	case "inspect":
		out = e.inspect
	case "image":
		out = e.image
	case "cp":
		out = string(e.copy)
	default:
		return &host.ExitError{Code: 1}
	}
	_, _ = io.WriteString(c.Stdout, out)
	if e.fail[verb] {
		if c.Stderr != nil {
			_, _ = io.WriteString(c.Stderr, "Error: "+out)
		}
		return &host.ExitError{Code: 1}
	}
	return nil
}

type tarEntry struct {
	name, body string
	typ        byte
}

func tarOf(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o700, Size: int64(len(e.body))}
		if e.typ == 0 {
			h.Typeflag = tar.TypeReg
			if strings.HasSuffix(e.name, "/") {
				h.Typeflag = tar.TypeDir
			}
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type inspectRig struct {
	t              *testing.T
	state, dir     string
	eng            *engine
	stdout, stderr bytes.Buffer
	server         *httptest.Server
	started        time.Time
}

// newInspectRig is berth serve for one org, t-acme, whose engine answers from fixtures: every
// shape is in org.env, in a variable's file and in a supervised process.
func newInspectRig(t *testing.T) *inspectRig {
	t.Helper()
	home := t.TempDir()
	r := &inspectRig{t: t, state: filepath.Join(home, "state"), started: time.Now().Add(time.Minute)}
	r.dir = filepath.Join(r.state, "orgs", "t-acme")
	secrets := filepath.Join(r.dir, "config", "secrets", "env")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(secrets, 0o700))
	must(os.MkdirAll(filepath.Join(r.dir, "workspace"), 0o700))

	orgEnv := "MANAGER=berth\n# a comment\nSSH_PORT=2201\n"
	env := []string{"ORG=t-acme", "HOST_UID=1000", "NODE_VERSION=26.0.0", "PATH=/usr/local/bin:/usr/bin", "ADDED_BY_HAND=x", "SSH_PORT=2201", "MANAGER=berth"}
	spec := map[string]string{}
	for k, f := range inspectFixtures {
		orgEnv += k + "=" + f.value + "\n"
		env = append(env, k+"="+f.value)
		must(os.WriteFile(filepath.Join(secrets, k), []byte(f.value+"\n"), 0o600))
		spec[k] = f.value
	}
	must(os.WriteFile(filepath.Join(r.dir, "org.env"), []byte(orgEnv), 0o600))

	bind := func(src, dst string, rw bool) map[string]any {
		return map[string]any{"Type": "bind", "Source": src, "Destination": dst, "RW": rw}
	}
	r.eng = &engine{
		list:  "claude-t-acme\nclaude-other\n",
		image: jsonOf(t, []string{"NODE_VERSION=26.0.0", "PATH=/usr/local/bin:/usr/bin"}),
		fail:  map[string]bool{},
	}
	r.setInspect(map[string]any{
		"State":  map[string]any{"Running": true, "StartedAt": r.started.UTC().Format(time.RFC3339Nano)},
		"Image":  "sha256:fixture",
		"Config": map[string]any{"Env": env},
		"Mounts": []any{
			bind(filepath.Join(r.dir, "workspace"), "/workspace", true),
			bind(filepath.Join(r.dir, "claude"), "/home/node/.claude", true),
			bind(filepath.Join(r.dir, "config"), "/config", false),
			bind("/var/run/docker.sock", "/var/run/docker.sock", true),
			bind("/", "/host", false),
			bind("/srv/agent", "/run/berth-mounts/agent", true),
			map[string]any{"Type": "volume", "Source": "/var/lib/docker/volumes/x/_data", "Destination": "/var/cache/x", "RW": true},
		},
		"HostConfig": map[string]any{"Tmpfs": map[string]string{"/tmp/scratch": "rw,size=1m", "/run/secrets": "ro"}},
	})
	r.eng.copy = tarOf(t,
		tarEntry{name: "berth/"},
		tarEntry{name: "berth/placement/"},
		tarEntry{name: "berth/placement/worker", body: inspectFixtures["T_ENTROPY"].value},
		tarEntry{name: "berth/procs/"},
		tarEntry{name: "berth/procs/worker/"},
		tarEntry{name: "berth/procs/worker/log", body: inspectFixtures["T_GITHUB"].value},
		tarEntry{name: "berth/procs/worker/spec.json", body: jsonOf(t, map[string]any{"argv": []string{"worker"}, "env": spec})},
	)

	h := local.New()
	h.Exec = r.eng
	newApp := func(stdout, stderr io.Writer) *app.App {
		return app.New(config.State{Home: config.Home{Path: r.state}}, h, nil,
			io.MultiWriter(stdout, &r.stdout), io.MultiWriter(stderr, &r.stderr), func(k string) string {
				if k == "HOME" {
					return home
				}
				return ""
			})
	}
	r.server = httptest.NewServer(Handler(Options{Version: "test", NewApp: newApp,
		Caller: func(*http.Request) (mcpsrv.Caller, error) { return mcpsrv.Caller{Via: "api"}, nil }}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *inspectRig) setInspect(v any) { r.eng.inspect = jsonOf(r.t, v) }

// get answers GET /v1/orgs/t-acme/inspect, having checked that no value is in the answer, in what
// berth printed, or in the audit log.
func (r *inspectRig) get() (ops.Inspect, string) {
	r.t.Helper()
	resp, err := http.Get(r.server.URL + "/v1/orgs/t-acme/inspect")
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	r.noValues("the answer", string(body))
	var out ops.Inspect
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &out) != nil {
		r.t.Fatalf("%d %s", resp.StatusCode, body)
	}
	return out, string(body)
}

func (r *inspectRig) noValues(where, s string) {
	r.t.Helper()
	audit, _ := os.ReadFile(filepath.Join(r.state, "audit.log"))
	for where, s := range map[string]string{where: s, "stdout": r.stdout.String(), "stderr": r.stderr.String(), "the audit log": string(audit)} {
		for name, f := range inspectFixtures {
			// Each value whole, and the part of it that is its own.
			for _, v := range []string{f.value, f.value[len(f.value)-16:]} {
				if strings.Contains(s, v) {
					r.t.Errorf("%s holds %s's value", where, name)
				}
			}
		}
	}
}

func status(out ops.Inspect) map[string]string {
	m := map[string]string{}
	for _, s := range out.Sources {
		m[s.Name] = s.Status
	}
	return m
}

// TestInspect: every variable by name, source and kind, and every mount with its flags, from the
// engine's inspect, the org's files and the processes' specs; nothing is exec'd in the container,
// and no value is in the answer, whatever its shape or source.
func TestInspect(t *testing.T) {
	r := newInspectRig(t)
	out, _ := r.get()
	if out.Schema != "berth.inspect/v1" || out.Org != "t-acme" || out.State != "running" || !out.Inspected {
		t.Fatalf("%+v", out)
	}
	for name, st := range status(out) {
		if st != ops.StatusInspected {
			t.Errorf("source %s: %s (%+v)", name, st, out.Sources)
		}
	}
	kinds := map[string]string{}
	for _, v := range out.Environment {
		kinds[v.Source+" "+v.Name] = v.Kind
		if (v.Source == ops.InspectProcesses) != (v.Process == "worker") {
			t.Errorf("process of %+v", v)
		}
	}
	for name, f := range inspectFixtures {
		// The org's (org.env and its files are one source), and the process's.
		for _, source := range []string{ops.InspectOrg, ops.InspectProcesses} {
			if kinds[source+" "+name] != f.kind {
				t.Errorf("%s from %s: %q, want %q", name, source, kinds[source+" "+name], f.kind)
			}
		}
	}
	for _, want := range []string{"compose ORG", "compose HOST_UID", "image NODE_VERSION", "image PATH", "org SSH_PORT", "container ADDED_BY_HAND"} {
		if kinds[want] != ops.KindNone {
			t.Errorf("%s: %q, want none (%v)", want, kinds[want], kinds)
		}
	}

	var mounts []string
	for _, m := range out.Mounts {
		ro := "rw"
		if m.ReadOnly {
			ro = "ro"
		}
		mounts = append(mounts, strings.TrimSpace(m.Target+" "+m.Kind+" "+ro+" "+strings.Join(m.Flags, ",")))
	}
	want := []string{
		"/config bind ro credentials",
		"/home/node/.claude bind rw credentials",
		"/host bind ro daemon-socket,credentials,host-root",
		"/run/berth-mounts/agent socket rw",
		"/run/secrets tmpfs ro credentials",
		"/tmp/scratch tmpfs rw",
		"/var/cache/x volume rw",
		"/var/run/docker.sock socket rw daemon-socket",
		"/workspace bind rw",
	}
	if !slices.Equal(mounts, want) {
		t.Errorf("mounts:\n%s\nwant:\n%s", strings.Join(mounts, "\n"), strings.Join(want, "\n"))
	}
	for _, argv := range r.eng.ran {
		if !slices.Contains([]string{"ps", "inspect", "image", "cp"}, argv[1]) || (argv[1] == "cp" && argv[len(argv)-1] != "-") {
			t.Errorf("an inspect ran %v", argv)
		}
	}
}

// TestInspectDirectorySockets: a bind-mounted directory that holds a socket, wherever it is mounted,
// is a socket, and a daemon-socket if that socket is a container engine's (docs/api.md, what a
// container holds). One whose entries berth couldn't all look at is unknown, never clean.
func TestInspectDirectorySockets(t *testing.T) {
	r := newInspectRig(t)
	// Short: a socket's path has a limit.
	base, err := os.MkdirTemp("", "bi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(base, "locked"), 0o700); _ = os.RemoveAll(base) })
	dir := func(name string) string {
		t.Helper()
		d := filepath.Join(base, name)
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	listen := func(p string) {
		t.Helper()
		l, err := net.Listen("unix", p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
	}
	engineDir, agentDir, plainDir, manyDir := dir("engine"), dir("agent"), dir("plain"), dir("many")
	listen(filepath.Join(engineDir, "docker.sock"))
	listen(filepath.Join(agentDir, "agent.sock"))
	for _, d := range []string{engineDir, agentDir, plainDir} {
		// Not a socket, whatever its name.
		if err := os.WriteFile(filepath.Join(d, "x.sock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 1001 {
		if err := os.WriteFile(filepath.Join(manyDir, fmt.Sprint(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bind := func(src, dst string) map[string]any {
		return map[string]any{"Type": "bind", "Source": src, "Destination": dst, "RW": true}
	}
	mounts := []any{bind(engineDir, "/var/run/engine"), bind(agentDir, "/opt/agent"), bind(plainDir, "/opt/plain"), bind(manyDir, "/opt/many")}
	want := []string{"/opt/agent socket", "/opt/many bind unknown", "/opt/plain bind", "/var/run/engine socket daemon-socket"}
	if os.Geteuid() != 0 { // root reads it anyway
		locked := dir("locked")
		listen(filepath.Join(locked, "docker.sock"))
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		mounts = append(mounts, bind(locked, "/opt/locked"))
		want = append(want, "/opt/locked bind unknown")
		slices.Sort(want)
	}
	r.setInspect(map[string]any{
		"State":  map[string]any{"Running": true, "StartedAt": r.started.UTC().Format(time.RFC3339Nano)},
		"Image":  "sha256:fixture",
		"Config": map[string]any{"Env": []string{"ORG=t-acme"}},
		"Mounts": mounts,
	})
	out, _ := r.get()
	var got []string
	for _, m := range out.Mounts {
		got = append(got, strings.TrimSpace(m.Target+" "+m.Kind+" "+strings.Join(m.Flags, ",")))
	}
	if !slices.Equal(got, want) {
		t.Errorf("mounts:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestInspectUnknown: what berth can't see is unknown or not inspected, never clean, and no error
// quotes what was read.
func TestInspectUnknown(t *testing.T) {
	notInspected := func(t *testing.T, r *inspectRig, state string) {
		t.Helper()
		out, _ := r.get()
		if out.Inspected || out.State != state || out.Reason == "" || len(out.Environment) != 0 || len(out.Mounts) != 0 || len(out.Sources) != 4 {
			t.Errorf("%+v", out)
		}
		for name, st := range status(out) {
			if st != ops.StatusUnknown {
				t.Errorf("source %s: %s", name, st)
			}
		}
	}
	unknown := func(t *testing.T, r *inspectRig, source string) ops.Inspect {
		t.Helper()
		out, _ := r.get()
		for name, st := range status(out) {
			if want := map[bool]string{true: ops.StatusUnknown, false: ops.StatusInspected}[name == source]; st != want {
				t.Errorf("source %s: %s, want %s (%+v)", name, st, want, out.Sources)
			}
		}
		return out
	}
	t.Run("stopped", func(t *testing.T) {
		r := newInspectRig(t)
		r.eng.list = "claude-other\n"
		notInspected(t, r, "stopped")
		if len(r.eng.ran) != 1 {
			t.Errorf("a stopped org's inspect ran %v", r.eng.ran)
		}
	})
	for _, verb := range []string{"ps", "inspect"} {
		t.Run("the engine's "+verb+" fails", func(t *testing.T) {
			r := newInspectRig(t)
			r.eng.fail[verb] = true
			notInspected(t, r, "unknown")
		})
	}
	t.Run("an answer that isn't an inspect", func(t *testing.T) {
		r := newInspectRig(t)
		r.eng.inspect = inspectFixtures["T_GITHUB"].value
		notInspected(t, r, "unknown")
		r.eng.inspect = `[{"id":"claude-t-acme"}]`
		notInspected(t, r, "unknown")
	})
	t.Run("the image's environment", func(t *testing.T) {
		r := newInspectRig(t)
		r.eng.fail["image"] = true
		unknown(t, r, ops.InspectImage)
	})
	t.Run("the processes' copy fails", func(t *testing.T) {
		r := newInspectRig(t)
		r.eng.fail["cp"] = true
		unknown(t, r, ops.InspectProcesses)
	})
	for what, entries := range map[string][]tarEntry{
		"nothing copied":            nil,
		"a spec that isn't one":     {{name: "berth/procs/w/spec.json", body: inspectFixtures["T_ANTHROPIC"].value}},
		"a process with no spec":    {{name: "berth/procs/w/"}},
		"procs replaced by a link":  {{name: "berth/procs", typ: tar.TypeSymlink}},
		"a spec replaced by a link": {{name: "berth/procs/w/spec.json", typ: tar.TypeSymlink}},
	} {
		t.Run(what, func(t *testing.T) {
			r := newInspectRig(t)
			r.eng.copy = tarOf(t, append([]tarEntry{}, entries...)...)
			if entries == nil {
				r.eng.copy = []byte{}
			}
			unknown(t, r, ops.InspectProcesses)
		})
	}
	t.Run("no processes", func(t *testing.T) {
		r := newInspectRig(t)
		r.eng.copy = tarOf(t, tarEntry{name: "berth/"})
		unknown(t, r, "")
	})
	t.Run("a variable's file changed since the start", func(t *testing.T) {
		r := newInspectRig(t)
		later := r.started.Add(time.Hour)
		if err := os.Chtimes(filepath.Join(r.dir, "config", "secrets", "env", "T_OPENAI"), later, later); err != nil {
			t.Fatal(err)
		}
		unknown(t, r, ops.InspectOrg)
	})
	t.Run("a variable's file removed since the start", func(t *testing.T) {
		r := newInspectRig(t)
		later := r.started.Add(time.Hour)
		if err := os.Chtimes(filepath.Join(r.dir, "config", "secrets", "env"), later, later); err != nil {
			t.Fatal(err)
		}
		unknown(t, r, ops.InspectOrg)
	})
	t.Run("no such org", func(t *testing.T) {
		r := newInspectRig(t)
		resp, err := http.Get(r.server.URL + "/v1/orgs/nope/inspect")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || len(r.eng.ran) != 0 {
			t.Errorf("%d, ran %v", resp.StatusCode, r.eng.ran)
		}
	})
}

// TestInspectOverMCP: the same document through MCP, with no value in it either.
func TestInspectOverMCP(t *testing.T) {
	r := newInspectRig(t)
	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: r.server.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "org_inspect", Arguments: map[string]any{"org": "t-acme"}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	all := jsonOf(t, res)
	if !strings.Contains(all, "berth.inspect/v1") {
		t.Errorf("%s", all)
	}
	r.noValues("the tool's result", all)
}
