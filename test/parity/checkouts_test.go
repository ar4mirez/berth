package parity

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	checkoutsFile = "state/orgs/acme/config/checkouts.txt"
	relayProg     = "/usr/local/bin/runner"
	relaySockets  = "/run/berth-mounts/runner"
)

// checkoutOrg is acme with a registered repo, the socket mount an orchestrator's relay uses, two
// managed checkouts (one of a repo that isn't registered), and their folders in its workspace.
var checkoutOrg = merge(repoOrg, map[string]File{
	"state/orgs/acme/config/repos.txt": {Content: "app git@github.com:acme/app.git\n", Mode: 0o644},
	mountsFile:                         {Content: `{"mounts":[{"name":"runner","source":"/srv/runner/runner.sock","target":"` + relaySockets + `/runner.sock","mode":"rw"}]}`, Mode: 0o600},
	checkoutsFile: {Content: "# kept\nrunner-1- github.com/acme/app " + relayProg + " " + relaySockets + "\n" +
		"runner-2- github.com/acme/gone " + relayProg + " " + relaySockets + "\n", Mode: 0o644},
	"state/orgs/acme/workspace/app/.git":   {Dir: true},
	"state/orgs/acme/workspace/runner-1-0": {Dir: true},
	"state/orgs/acme/workspace/runner-2-0": {Dir: true},
	"state/orgs/acme/workspace/stray":      {Dir: true},
	"state/orgs/acme/quarantine":           {Dir: true, Mode: 0o700},
	"state/orgs/acme/quarantine/old.2026":  {Dir: true},
})

// TestCheckoutsCommand: `berth repo checkouts` (berth-only). A prefix is bound to one registered
// repo and one relay in one of the org's socket mounts; anything else is refused before anything is
// written; nothing restarts; and the audit and adopt leave the managed folders alone.
func TestCheckoutsCommand(t *testing.T) {
	raw := allCalls()
	restarts := regexp.MustCompile(`"compose"|"restart"|"stop"|"exec"`)
	add := func(args ...string) []string { return append([]string{"repo", "checkouts", "acme", "add"}, args...) }

	r := run(t, raw, Scenario{Args: add("runner-3-", "git@github.com:Acme/App.git", relayProg, relaySockets), Files: checkoutOrg, Rules: running("acme")})
	if r.Exit != 0 || !strings.HasPrefix(r.Stdout, "Registered /workspace/runner-3-* as checkouts of github.com/acme/app, with the relay ext::"+relayProg+" git-relay "+relaySockets+"/<socket> %S\nNothing was restarted.") {
		t.Fatalf("add: exit %d\nstdout %q\nstderr %q", r.Exit, r.Stdout, r.Stderr)
	}
	saved := treeLine(r, checkoutsFile)
	for _, want := range []string{checkoutsFile + " 0644 ", "# kept", "runner-1- github.com/acme/app", `\nrunner-3- github.com/acme/app ` + relayProg + " " + relaySockets + `\n`} {
		if !strings.Contains(saved, want) {
			t.Errorf("checkouts.txt lacks %q: %s", want, saved)
		}
	}
	if n := callsMatching(r, restarts); n != 0 {
		t.Errorf("add touched the container:\n%s", strings.Join(r.Calls, "\n"))
	}
	// The same prefix again replaces its line.
	r = run(t, raw, Scenario{Args: add("runner-1-", "acme/app", "/opt/runner/bin/runner", relaySockets+"/runs"), Files: checkoutOrg})
	if saved = treeLine(r, checkoutsFile); r.Exit != 0 || !strings.HasPrefix(r.Stdout, "Updated /workspace/runner-1-*") ||
		strings.Count(saved, "runner-1-") != 1 || !strings.Contains(saved, "/opt/runner/bin/runner "+relaySockets+"/runs") {
		t.Errorf("replace: exit %d %q %q\n%s", r.Exit, r.Stdout, r.Stderr, saved)
	}

	for _, c := range []struct {
		args []string
		want string
	}{
		{add("runner", "acme/app", relayProg, relaySockets), "ending with '-'"},
		{add("runner-3-", "acme/other", relayProg, relaySockets), "isn't a registered repo of acme"},
		{add("runner-3-", "ext::sh", relayProg, relaySockets), "can't parse repo"},
		{add("runner-3-", "acme/app", "runner", relaySockets), "absolute path"},
		{add("runner-3-", "acme/app", "/workspace/app/runner", relaySockets), "not under /workspace"},
		{add("runner-3-", "acme/app", relayProg, "/tmp/sockets"), "under /run/berth-mounts/"},
		{add("runner-3-", "acme/app", relayProg, "/run/berth-mounts/other"), "isn't in one of acme's socket mounts"},
		{add("runner-1-x-", "acme/app", relayProg, relaySockets), "overlaps"},
		{add("ru-", "acme/app", relayProg, relaySockets), ""}, // not an overlap: "ru-" doesn't start "runner-1-"
		{[]string{"repo", "checkouts", "acme", "rm", "nope-"}, "has no managed checkouts"},
		{[]string{"repo", "checkouts", "acme", "add", "runner-3-"}, "usage: "},
	} {
		r = run(t, raw, Scenario{Args: c.args, Files: checkoutOrg})
		if c.want == "" {
			if r.Exit != 0 {
				t.Errorf("%v: exit %d %q", c.args, r.Exit, r.Stderr)
			}
			continue
		}
		if r.Exit == 0 || !strings.Contains(r.Stderr, c.want) {
			t.Errorf("%v: exit %d, stderr %q, want %q", c.args, r.Exit, r.Stderr, c.want)
		}
		if got := treeLine(r, checkoutsFile); !strings.Contains(got, "runner-1- github.com/acme/app "+relayProg) || strings.Contains(got, "runner-3-") {
			t.Errorf("%v wrote checkouts.txt: %s", c.args, got)
		}
	}

	r = run(t, raw, Scenario{Args: []string{"repo", "checkouts", "acme"}, Files: checkoutOrg})
	if r.Exit != 0 || !strings.Contains(r.Stdout, "runner-1-") || !strings.Contains(r.Stdout, "allows nothing: github.com/acme/gone isn't registered") {
		t.Errorf("ls: exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}

	// rm, in a running org: says what the sweep will do.
	r = run(t, raw, Scenario{Args: []string{"repo", "checkouts", "acme", "rm", "runner-1-"}, Files: checkoutOrg, Rules: running("acme")})
	if got := treeLine(r, checkoutsFile); r.Exit != 0 || strings.Contains(got, "runner-1-") || !strings.Contains(got, "runner-2-") || !strings.Contains(r.Stdout, "quarantine") {
		t.Errorf("rm: exit %d %q\n%s", r.Exit, r.Stdout, got)
	}

	// The audit lists what isn't allowed: not a managed checkout, but one whose repo is gone.
	r = run(t, raw, Scenario{Args: []string{"repo", "audit", "acme"}, Files: checkoutOrg})
	listed, _, _ := strings.Cut(r.Stdout[strings.Index(r.Stdout, ": ")+1:], "\n")
	if names := strings.Fields(listed); r.Exit != 0 || !slices.Contains(names, "runner-2-0") || !slices.Contains(names, "stray") || slices.Contains(names, "runner-1-0") {
		t.Errorf("audit: exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}

	// adopt never registers a managed checkout by name.
	r = run(t, raw, Scenario{Args: []string{"repo", "adopt", "acme", "runner-1-0"}, Files: checkoutOrg})
	if r.Exit != 0 || !strings.Contains(r.Stdout, "skip runner-1-0: a managed checkout") || strings.Contains(treeLine(r, "state/orgs/acme/config/repos.txt"), "runner-1-0") {
		t.Errorf("adopt: exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}

	// Only a real folder is a managed checkout, as for the sweep: a link or a file with such a name is
	// listed by the audit and handled by adopt like any other name, and adopt restores nothing from
	// quarantine just because its name has a prefix.
	odd := merge(checkoutOrg, map[string]File{
		"state/orgs/acme/workspace/runner-1-link":    {Link: "app"},
		"state/orgs/acme/workspace/runner-1-file":    {Content: "x"},
		"state/orgs/acme/quarantine/runner-1-9.2026": {Dir: true},
	})
	r = run(t, raw, Scenario{Args: []string{"repo", "audit", "acme"}, Files: odd})
	listed, _, _ = strings.Cut(r.Stdout[strings.Index(r.Stdout, ": ")+1:], "\n")
	if names := strings.Fields(listed); r.Exit != 0 || !slices.Contains(names, "runner-1-link") || !slices.Contains(names, "runner-1-file") || slices.Contains(names, "runner-1-0") {
		t.Errorf("audit of a link and a file: exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}
	r = run(t, raw, Scenario{Args: []string{"repo", "adopt", "acme", "--all"}, Files: odd})
	if r.Exit != 0 || !strings.Contains(r.Stdout, "runner-1-link") || !strings.Contains(r.Stdout, "skip runner-1-file: not a git repo") || strings.Contains(r.Stdout, "runner-1-0") {
		t.Errorf("adopt --all: exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}
	r = run(t, raw, Scenario{Args: []string{"repo", "adopt", "acme", "runner-1-9"}, Files: odd})
	if r.Exit != 0 || strings.Contains(r.Stdout, "managed checkout") || treeLine(r, "state/orgs/acme/workspace/runner-1-9") != "" ||
		treeLine(r, "state/orgs/acme/quarantine/runner-1-9.2026") == "" {
		t.Errorf("adopt from quarantine: exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}

	// Unregistering the repo says its checkouts allow nothing now.
	r = run(t, raw, Scenario{Args: []string{"repo", "rm", "acme", "app"}, Files: checkoutOrg})
	if r.Exit != 0 || !strings.Contains(r.Stdout, "The managed checkouts /workspace/runner-1-* are of github.com/acme/app, which isn't registered") {
		t.Errorf("repo rm: exit %d\n%s%s", r.Exit, r.Stdout, r.Stderr)
	}
}

// TestCheckoutsAPI: the API registers, lists and removes a managed checkout, and audits each write.
func TestCheckoutsAPI(t *testing.T) {
	ctx := context.Background()
	c, _, snap := apiSession(t, checkoutOrg, nil)
	set, err := c.CheckoutSet(ctx, "acme", "runner-3-", "acme/app", relayProg, relaySockets)
	if got := asJSON(set); err != nil || !strings.Contains(got, `"schema":"berth.checkout/v1"`) || !strings.Contains(got, `"repo":"github.com/acme/app"`) {
		t.Fatalf("set: %v %s", err, got)
	}
	list, err := c.CheckoutsList(ctx, "acme")
	if got := asJSON(list); err != nil || !strings.Contains(got, `"prefix":"runner-3-"`) || !strings.Contains(got, `"active":false`) {
		t.Errorf("list: %v %s", err, got)
	}
	removed, err := c.CheckoutRemove(ctx, "acme", "runner-3-")
	if got := asJSON(removed); err != nil || strings.Contains(got, "runner-3-") {
		t.Errorf("remove: %v %s", err, got)
	}
	if _, err := c.CheckoutSet(ctx, "acme", "--help", "acme/app", relayProg, relaySockets); err == nil {
		t.Error("a prefix that reads as a flag was accepted")
	}
	audit := strings.Join(auditLines(t, snap()), "\n")
	for _, w := range []string{
		`checkout_set|ok|{"org":"acme","prefix":"runner-3-","relay":"` + relayProg + `","repo":"acme/app","socket_dir":"` + relaySockets + `"}`,
		`checkout_remove|ok|{"org":"acme","prefix":"runner-3-"}`,
	} {
		if !strings.Contains(audit, w) {
			t.Errorf("the audit log lacks %s:\n%s", w, audit)
		}
	}
}
