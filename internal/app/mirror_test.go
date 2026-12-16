package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/berth/internal/config"
	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/host/local"
)

// engineFake is a container engine with berth-mirror on it, or not: it keeps the container's spec,
// whether it runs and the networks it is on, and records every command.
type engineFake struct {
	calls    []string
	spec     string
	there    bool
	stopped  bool
	networks []string
	// fail names commands, by their first words, that fail.
	fail []string
}

func (e *engineFake) Run(_ context.Context, c host.Cmd) error {
	line := strings.Join(c.Args, " ")
	e.calls = append(e.calls, line)
	exit := &host.ExitError{Args: c.Args, Code: 1}
	for _, f := range e.fail {
		if strings.HasPrefix(line, f) {
			return exit
		}
	}
	out := ""
	args := c.Args[1:]
	switch {
	case args[0] == "inspect":
		if !e.there {
			return exit
		}
		out = e.spec + "|" + map[bool]string{false: "true", true: "false"}[e.stopped] + "|bridge " + strings.Join(e.networks, " ") + "\n"
	case args[0] == "run":
		e.there, e.stopped, e.networks = true, false, nil
		e.spec = strings.TrimPrefix(args[slices.Index(args, "--label")+1], mirrorSpecLabel+"=")
	case args[0] == "rm":
		e.there, e.networks = false, nil
	case args[0] == "start":
		e.stopped = false
	case args[0] == "network" && args[1] == "connect":
		n := args[len(args)-2]
		if slices.Contains(e.networks, n) {
			return exit
		}
		e.networks = append(e.networks, n)
	case args[0] == "network" && args[1] == "disconnect":
		i := slices.Index(e.networks, args[2])
		if i < 0 {
			return exit
		}
		e.networks = slices.Delete(e.networks, i, i+1)
	}
	if c.Stdout != nil {
		_, _ = c.Stdout.Write([]byte(out))
	}
	return nil
}

// did is the calls made, each cut to what tells it apart.
func (e *engineFake) did() []string {
	var out []string
	for _, c := range e.calls {
		f := strings.Fields(c)
		n := 2
		if f[1] == "network" || f[1] == "image" {
			n = 3
		}
		out = append(out, strings.Join(f[1:n], " "))
	}
	e.calls = nil
	return out
}

func mirrorApp(t *testing.T, env string) (*App, *engineFake, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	for _, o := range []string{"t-acme", "t-globex"} {
		dir := filepath.Join(root, "orgs", o)
		if err := os.MkdirAll(filepath.Join(dir, "config"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "org.env"), []byte("MANAGER=berth\n"+env), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := &engineFake{}
	out := &bytes.Buffer{}
	a := New(config.State{Home: config.Home{Path: root}}, host.New("t", local.FS{}, e, nil, nil, nil), nil, out, out, func(string) string { return "" })
	return a, e, out
}

// compose stands in for the compose command withMirror runs around.
func compose(e *engineFake, verb string, err error) func() error {
	return func() error {
		e.calls = append(e.calls, "docker "+verb)
		return err
	}
}

func TestMirrorOffCostsNothing(t *testing.T) {
	ctx := context.Background()
	for _, env := range []string{"", "BERTH_MIRROR=off\n"} {
		a, e, _ := mirrorApp(t, env)
		for _, verb := range []string{"up", "down"} {
			if err := a.withMirror(ctx, "t-acme", verb, compose(e, verb, nil)); err != nil {
				t.Fatal(err)
			}
			if got := e.did(); len(got) != 1 || got[0] != verb {
				t.Errorf("%q %s: %v, want compose alone", env, verb, got)
			}
		}
		if a.mirrorApplied("t-acme") {
			t.Error("an org with mirror mode off has config/mirror")
		}
	}
}

func TestMirrorAcrossUpRestartAndDown(t *testing.T) {
	ctx := context.Background()
	a, e, _ := mirrorApp(t, "BERTH_MIRROR=on\n")
	up := func(o string, want ...string) {
		t.Helper()
		if err := a.withMirror(ctx, o, "up", compose(e, "up", nil)); err != nil {
			t.Fatal(err)
		}
		if got := e.did(); !slices.Equal(got, want) {
			t.Errorf("up %s: %v, want %v", o, got, want)
		}
	}
	// The first: the image, the container, then compose, then the network compose made.
	up("t-acme", "inspect", "image inspect", "run", "exec", "up", "network connect")
	b, err := os.ReadFile(a.mirrorFile("t-acme"))
	if err != nil || string(b) != contract.MirrorURL+"\n" {
		t.Errorf("config/mirror: %q %v", b, err)
	}
	// Again (restart, rebuild): off the network before compose, back on after.
	up("t-acme", "inspect", "exec", "network disconnect", "up", "network connect")
	up("t-globex", "inspect", "exec", "up", "network connect")
	if want := []string{"claude-t-acme_default", "claude-t-globex_default"}; !slices.Equal(e.networks, want) {
		t.Errorf("networks %v, want %v", e.networks, want)
	}
	// A stopped mirror is started, not replaced.
	e.stopped = true
	up("t-acme", "inspect", "start", "exec", "network disconnect", "up", "network connect")
	// Another build's is replaced, and it goes back on every org's network: no org is restarted.
	e.spec = "berth-egress:older"
	up("t-acme", "inspect", "image inspect", "rm", "run", "network connect", "network connect", "exec", "network disconnect", "up", "network connect")
	if e.spec == "berth-egress:older" || len(e.networks) != 2 {
		t.Errorf("replaced: spec %q, networks %v", e.spec, e.networks)
	}
	// down: off the network first, so compose can remove it.
	if err := a.withMirror(ctx, "t-acme", "down", compose(e, "down", nil)); err != nil {
		t.Fatal(err)
	}
	if got := e.did(); !slices.Equal(got, []string{"network disconnect", "down"}) {
		t.Errorf("down: %v", got)
	}
	if a.mirrorApplied("t-acme") || !slices.Equal(e.networks, []string{"claude-t-globex_default"}) {
		t.Errorf("after down: applied %v, networks %v", a.mirrorApplied("t-acme"), e.networks)
	}
}

func TestMirrorTurnedOff(t *testing.T) {
	ctx := context.Background()
	a, e, _ := mirrorApp(t, "BERTH_MIRROR=on\n")
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", nil)); err != nil {
		t.Fatal(err)
	}
	e.did()
	if err := a.Orgs.Set("t-acme", contract.MirrorVar, "off"); err != nil {
		t.Fatal(err)
	}
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", nil)); err != nil {
		t.Fatal(err)
	}
	if got := e.did(); !slices.Equal(got, []string{"network disconnect", "up"}) {
		t.Errorf("up after off: %v", got)
	}
	if a.mirrorApplied("t-acme") {
		t.Error("config/mirror is still there")
	}
}

func TestMirrorFailsClosed(t *testing.T) {
	ctx := context.Background()

	// No mirror: nothing is restarted.
	a, e, _ := mirrorApp(t, "BERTH_MIRROR=on\n")
	e.fail = []string{"docker run"}
	err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", nil))
	if err == nil || !strings.Contains(err.Error(), "nothing was restarted") {
		t.Errorf("no mirror: %v", err)
	}
	if got := e.did(); slices.Contains(got, "up") {
		t.Errorf("no mirror: compose ran: %v", got)
	}
	if a.mirrorApplied("t-acme") {
		t.Error("no mirror: config/mirror was written")
	}

	// compose fails: the container that was there keeps what it had.
	a, e, _ = mirrorApp(t, "BERTH_MIRROR=on\n")
	boom := errors.New("boom")
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", boom)); !errors.Is(err, boom) {
		t.Errorf("compose fails: %v", err)
	}
	if a.mirrorApplied("t-acme") || len(e.networks) != 0 {
		t.Errorf("a failed first up left: applied %v, networks %v", a.mirrorApplied("t-acme"), e.networks)
	}
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", nil)); err != nil {
		t.Fatal(err)
	}
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", boom)); !errors.Is(err, boom) {
		t.Errorf("compose fails again: %v", err)
	}
	if !a.mirrorApplied("t-acme") || !slices.Equal(e.networks, []string{"claude-t-acme_default"}) {
		t.Errorf("a failed restart left: applied %v, networks %v", a.mirrorApplied("t-acme"), e.networks)
	}

	// The network can't be attached: said so, as an error.
	a, e, _ = mirrorApp(t, "BERTH_MIRROR=on\n")
	e.fail = []string{"docker network connect"}
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", nil)); err == nil || !strings.Contains(err.Error(), "package installs fail") {
		t.Errorf("no attach: %v", err)
	}

	// A value that isn't on or off.
	a, e, _ = mirrorApp(t, "BERTH_MIRROR=yes\n")
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", nil)); err == nil || len(e.calls) != 0 {
		t.Errorf("BERTH_MIRROR=yes: %v, calls %v", err, e.calls)
	}

	// Apple's container can't attach a second container to a network.
	a, e, _ = mirrorApp(t, "BERTH_MIRROR=on\n")
	a.Host = host.WithEngine(a.Host, host.EngineApple)
	if err := a.withMirror(ctx, "t-acme", "up", compose(e, "up", nil)); err == nil || !strings.Contains(err.Error(), "Apple") || len(e.calls) != 0 {
		t.Errorf("apple: %v, calls %v", err, e.calls)
	}
	if err := a.fwMirror(ctx, "t-acme", nil, []string{"on"}); err == nil || !strings.Contains(err.Error(), "Apple") {
		t.Errorf("apple, fw mirror on: %v", err)
	}
}

func TestFwMirror(t *testing.T) {
	ctx := context.Background()
	a, e, out := mirrorApp(t, "")
	// registry.yarnpkg.com stays: yarn 1 goes on fetching its tarballs there.
	firewall := "# registry.npmjs.org\n@node\nregistry.npmjs.org\n*.npmjs.org\npythonhosted.org\nexample.com\nnotpypi.org\nregistry.yarnpkg.com\nstatic.crates.io\nrubygems.org\n10.0.0.0/8\n"
	path := filepath.Join(a.Orgs.Dir, "t-acme", "config", "firewall.txt")
	if err := os.WriteFile(path, []byte(firewall), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Fw(ctx, "t-acme", []string{"mirror"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "mirror mode: off\n" || len(e.calls) != 0 {
		t.Errorf("off: %q, calls %v", got, e.calls)
	}
	out.Reset()
	if err := a.Fw(ctx, "t-acme", []string{"mirror", "on"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Nothing was restarted", "berth fw t-acme deny registry.npmjs.org '*.npmjs.org' pythonhosted.org static.crates.io rubygems.org\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("on: %q lacks %q", out.String(), want)
		}
	}
	// A setting, saved: nothing restarted, and firewall.txt as it was.
	if on, err := a.mirrorWanted("t-acme"); !on || err != nil {
		t.Errorf("wanted %v %v", on, err)
	}
	for _, c := range e.calls {
		if !strings.HasPrefix(c, "docker ps") {
			t.Errorf("fw mirror on ran %q", c)
		}
	}
	if b, _ := os.ReadFile(path); string(b) != firewall {
		t.Errorf("firewall.txt was edited: %q", b)
	}
	for _, bad := range [][]string{{"mirror", "yes"}, {"mirror", "on", "off"}} {
		if err := a.Fw(ctx, "t-acme", bad); err == nil || !strings.Contains(err.Error(), "mirror [on|off]") {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if err := a.Fw(ctx, "t-nobody", []string{"mirror", "on"}); err == nil {
		t.Error("an org that isn't there")
	}
}
