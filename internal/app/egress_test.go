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
	"github.com/ar4mirez/berth/internal/ops"
)

// fwFake is t-acme's container as far as its firewall goes: `apply` takes the held narrowing from the
// org's config folder, and `egress` says what the last apply took. What the real script does with it
// is the image's to test (test/image/firewall_held.sh).
type fwFake struct {
	file    string // firewall.held on the host
	allowed []string
	down    bool
	old     bool // an image from before held narrowings
	owner   bool // the owner's own narrow list is in force
	fail    int  // how many applies fail from now on, with nothing in force
	exit    int  // what an apply that works exits with
	onApply func()
	applies int
	held    string
	live    string
}

func (f *fwFake) Run(_ context.Context, c host.Cmd) error {
	line, out, code := strings.Join(c.Args, " "), "", 0
	switch {
	case strings.HasPrefix(line, "docker ps "):
		if !f.down {
			out = "claude-t-acme\n"
		}
	case strings.HasSuffix(line, contract.FirewallScript+" apply"):
		f.applies++
		if f.onApply != nil {
			f.onApply()
		}
		if f.fail > 0 {
			f.fail--
			f.held, f.live, code = "", "on 0 narrowed (not applied yet)", 1
			break
		}
		b, err := os.ReadFile(f.file)
		f.held, f.live, code = strings.TrimRight(string(b), "\n"), "on 42", f.exit
		if err == nil || f.owner {
			f.live = "on 2 narrowed"
		}
	case strings.HasPrefix(line, "docker exec claude-t-acme sh -c ") && strings.Contains(line, contract.EgressHeader):
		if f.old {
			out = "unsupported\n"
			break
		}
		out = contract.EgressHeader + "\n"
		if f.owner {
			out += "owner-narrow\n"
		}
		out += "provider anthropic\n"
		for _, e := range c.Args[7:] /* docker exec <container> sh -c <script> sh <entries> */ {
			if !slices.Contains(f.allowed, e) {
				out += "refused " + e + "\n"
			}
		}
		out += "live " + f.live + "\n"
		if f.held != "" {
			out += "held " + strings.ReplaceAll(f.held, "\n", "\nheld ") + "\n"
		}
	}
	if c.Stdout != nil {
		_, _ = c.Stdout.Write([]byte(out))
	}
	if code != 0 {
		return &host.ExitError{Args: c.Args, Code: code}
	}
	return nil
}

func egressApp(t *testing.T) (*App, *fwFake, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "orgs", "t-acme")
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "org.env"), []byte("MANAGER=berth\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fwFake{file: filepath.Join(dir, "config", "firewall.held"), allowed: []string{"example.com", "pypi.org", "@provider"}, live: "on 42"}
	out := &bytes.Buffer{}
	return New(config.State{Home: config.Home{Path: root}}, host.New("t", local.FS{}, f, nil, nil, nil), nil, out, out, func(string) string { return "" }), f, out
}

func (f *fwFake) onHost(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

const heldBy = "# berth held narrowing v1\nholder "

// TestHoldEgress: a narrowing is kept on the host and held once the container enforces it, another
// replaces it, and only its holder lifts it.
func TestHoldEgress(t *testing.T) {
	a, f, _ := egressApp(t)
	ctx, _ := Requesting(t.Context()) // a caller with the write scope and no more
	if err := a.HoldEgress(ctx, "t-acme", "run-1", []string{"https://example.com/x", "@provider"}); err != nil {
		t.Fatal(err)
	}
	first := heldBy + "run-1\nprovider anthropic\nexample.com\n@provider\n"
	if got := f.onHost(t); got != first {
		t.Fatalf("on the host:\n%s", got)
	}
	if st, _ := os.Stat(f.file); st.Mode().Perm() != 0o644 {
		t.Errorf("mode %v: the container's root must be able to read it", st.Mode())
	}
	got, err := ops.GetEgress(ctx, a, "t-acme")
	if err != nil || got.State != ops.EgressNarrowed || got.Narrowing == nil || got.Narrowing.Holder != "run-1" || !got.Narrowing.Applied || !*got.Supported {
		t.Fatalf("%+v %+v %v", got, got.Narrowing, err)
	}

	// Another holder's DELETE changes nothing, and runs nothing.
	n := f.applies
	if err := a.LiftEgress(ctx, "t-acme", "run-2"); err != nil || f.onHost(t) != first || f.applies != n {
		t.Errorf("lifted by another: %v, %d applies\n%s", err, f.applies-n, f.onHost(t))
	}
	// A new one replaces it in one apply, with the file never gone. An empty list is a narrowing too.
	f.onApply = func() {
		if f.onHost(t) == "" {
			t.Error("an apply ran with nothing held")
		}
	}
	if err := a.HoldEgress(ctx, "t-acme", "run-2", []string{}); err != nil || f.onHost(t) != heldBy+"run-2\nprovider anthropic\n" || f.applies != n+1 {
		t.Errorf("replaced: %v, %d applies\n%s", err, f.applies-n, f.onHost(t))
	}
	f.onApply = nil
	if err := a.LiftEgress(ctx, "t-acme", "run-1"); err != nil || f.onHost(t) == "" {
		t.Errorf("lifted by the one before: %v", err)
	}
	if err := a.LiftEgress(ctx, "t-acme", "run-2"); err != nil || f.onHost(t) != "" || f.live != "on 42" {
		t.Errorf("lifted by its holder: %v %s", err, f.live)
	}
	if err := a.LiftEgress(ctx, "t-acme", "run-2"); err != nil {
		t.Errorf("lifted twice: %v", err)
	}
	// DNS that doesn't answer, say, is no reason to call it not enforced.
	f.exit = 3
	if err := a.HoldEgress(ctx, "t-acme", "run-3", []string{"pypi.org"}); err != nil {
		t.Errorf("in force with a warning: %v", err)
	}
}

// TestHoldEgressRefused: what can't be held changes nothing, on the host or in the container.
func TestHoldEgressRefused(t *testing.T) {
	many := make([]string, egressMax+1)
	for i := range many {
		many[i] = "example.com"
	}
	for _, c := range []struct {
		name, holder string
		hosts        []string
		set          func(*fwFake)
		kind         ops.Kind
		says         string
	}{
		{"outside the allowlist", "run-2", []string{"example.com", "evil.example"}, nil, ops.KindUsage, "allowlist doesn't have evil.example"},
		{"outside the owner's list", "run-2", []string{"evil.example"}, func(f *fwFake) { f.owner = true }, ops.KindUsage, "the owner's narrow list"},
		{"an entry nobody can use", "run-2", []string{"web-*.example.com"}, nil, ops.KindUsage, "wildcard"},
		{"a line of its own", "run-2", []string{"example.com\niana.org"}, nil, ops.KindUsage, "isn't a hostname"},
		{"too many", "run-2", many, nil, ops.KindUsage, "at most"},
		{"no holder", "", []string{"example.com"}, nil, ops.KindUsage, "holder"},
		{"a path", "../run", []string{"example.com"}, nil, ops.KindUsage, "holder"},
		{"a flag", "-run", []string{"example.com"}, nil, ops.KindUsage, "holder"},
		{"a newline", "run\nprovider x", []string{"example.com"}, nil, ops.KindUsage, "holder"},
		{"a trailing newline", "run\n", []string{"example.com"}, nil, ops.KindUsage, "holder"},
		{"too long", strings.Repeat("r", 65), []string{"example.com"}, nil, ops.KindUsage, "holder"},
		{"the org is down", "run-2", []string{"example.com"}, func(f *fwFake) { f.down = true }, ops.KindNotRunning, "not running"},
		{"an older image", "run-2", []string{"example.com"}, func(f *fwFake) { f.old = true }, ops.KindUnsupported, "from before held narrowings"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, f, _ := egressApp(t)
			if err := a.HoldEgress(t.Context(), "t-acme", "run-1", []string{"example.com"}); err != nil {
				t.Fatal(err)
			}
			before, n := f.onHost(t), f.applies
			if c.set != nil {
				c.set(f)
			}
			err := a.HoldEgress(t.Context(), "t-acme", c.holder, c.hosts)
			if !ops.IsKind(err, c.kind) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v, want a %s error with %q", err, c.kind, c.says)
			}
			if f.onHost(t) != before || f.applies != n {
				t.Errorf("it changed something: %d applies\n%s", f.applies-n, f.onHost(t))
			}
		})
	}
	a, f, _ := egressApp(t)
	a.State.ReadOnly = true
	if err := a.HoldEgress(t.Context(), "t-acme", "run-1", nil); err == nil || f.applies != 0 || f.onHost(t) != "" {
		t.Errorf("--read-only: %v", err)
	}
	if err := a.LiftEgress(t.Context(), "t-acme", "a b"); !ops.IsKind(err, ops.KindUsage) && !a.State.ReadOnly {
		t.Errorf("lift with a bad holder: %v", err)
	}
}

// TestHoldEgressFails: a change that isn't in force is an error, and what was held before is held again.
func TestHoldEgressFails(t *testing.T) {
	a, f, _ := egressApp(t)
	f.fail = 1
	if err := a.HoldEgress(t.Context(), "t-acme", "run-1", []string{"example.com"}); !ops.IsKind(err, ops.KindCommand) || f.onHost(t) != "" || f.live != "on 42" {
		t.Errorf("the first one: %v %q %s", err, f.onHost(t), f.live)
	}
	if err := a.HoldEgress(t.Context(), "t-acme", "run-1", []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	before := f.onHost(t)
	f.fail = 1
	if err := a.HoldEgress(t.Context(), "t-acme", "run-2", []string{"pypi.org"}); err == nil || f.onHost(t) != before || f.held+"\n" != before {
		t.Errorf("replacing: %v\n%s\nin force: %s", err, f.onHost(t), f.held)
	}
	f.fail = 1
	if err := a.LiftEgress(t.Context(), "t-acme", "run-1"); err == nil || f.onHost(t) != before || f.held+"\n" != before {
		t.Errorf("lifting: %v\n%s\nin force: %s", err, f.onHost(t), f.held)
	}
	// Another change that comes in meanwhile: this one isn't in force, and the other isn't undone.
	other := heldBy + "run-9\nprovider anthropic\npypi.org\n"
	f.onApply = func() { _ = os.WriteFile(f.file, []byte(other), 0o644) }
	if err := a.HoldEgress(t.Context(), "t-acme", "run-2", []string{"example.com"}); !ops.IsKind(err, ops.KindState) || f.onHost(t) != other {
		t.Errorf("overtaken: %v\n%s", err, f.onHost(t))
	}
	// The caller going away stops nothing half way.
	f.onApply = nil
	ctx, cancel := context.WithCancel(t.Context())
	f.onApply = cancel
	if err := a.HoldEgress(ctx, "t-acme", "run-3", []string{"example.com"}); err != nil || !strings.Contains(f.held, "holder run-3") {
		t.Errorf("a caller that left: %v", err)
	}
}

// TestHeldEgressWithTheOrgDown: a narrowing is still there, not in force, and its holder and the owner
// can lift it.
func TestHeldEgressWithTheOrgDown(t *testing.T) {
	for _, lift := range []func(*App) error{
		func(a *App) error { return a.LiftEgress(t.Context(), "t-acme", "run-1") },
		func(a *App) error { return a.Fw(t.Context(), "t-acme", []string{"unnarrow"}) },
	} {
		a, f, _ := egressApp(t)
		if err := a.HoldEgress(t.Context(), "t-acme", "run-1", []string{"example.com"}); err != nil {
			t.Fatal(err)
		}
		f.down = true
		got, err := ops.GetEgress(t.Context(), a, "t-acme")
		if err != nil || got.State != ops.EgressDown || got.Supported != nil || got.Narrowing == nil || got.Narrowing.Applied || got.Narrowing.Holder != "run-1" {
			t.Errorf("%+v %+v %v", got, got.Narrowing, err)
		}
		if err := lift(a); err != nil || f.onHost(t) != "" {
			t.Errorf("lifting: %v\n%s", err, f.onHost(t))
		}
	}
}

// TestHeldEgressOwner: the owner sees who holds a narrowing, and lifts it with fw unnarrow, which a
// caller that may only write can't use. A file that isn't a narrowing is lifted the same way.
func TestHeldEgressOwner(t *testing.T) {
	a, f, out := egressApp(t)
	if err := a.HoldEgress(t.Context(), "t-acme", "run-1", []string{"example.com"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := a.Fw(t.Context(), "t-acme", []string{"show"}); err != nil || !strings.Contains(out.String(), "NARROWED, held by run-1: only these are allowed") || !strings.Contains(out.String(), "fw t-acme unnarrow") {
		t.Errorf("show: %v\n%s", err, out)
	}
	ctx, _ := Requesting(t.Context())
	if err := a.Fw(ctx, "t-acme", []string{"unnarrow"}); !ops.IsKind(err, ops.KindRefused) || f.onHost(t) == "" {
		t.Errorf("unnarrow by a caller with the write scope: %v", err)
	}
	if err := a.Fw(t.Context(), "t-acme", []string{"unnarrow"}); err != nil || f.onHost(t) != "" || !strings.Contains(out.String(), "held by run-1") {
		t.Errorf("unnarrow: %v\n%s", err, out)
	}
	if err := os.WriteFile(f.file, []byte("holder ../x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := ops.ReadHeld(a, "t-acme"); h == nil || h.Holder != "" || len(h.Entries) != 0 {
		t.Errorf("a damaged file: %+v", h)
	}
	if err := a.LiftEgress(t.Context(), "t-acme", "run-1"); err != nil || f.onHost(t) == "" {
		t.Errorf("a damaged file, lifted by a holder: %v", err)
	}
	if err := a.Fw(t.Context(), "t-acme", []string{"unnarrow"}); err != nil || f.onHost(t) != "" {
		t.Errorf("a damaged file, lifted by the owner: %v", err)
	}
}
