package repopolicy

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const relay, sockets = "/home/node/.mise/data/installs/github-acme-runner/1.2.3/runner", "/run/berth-mounts/runner"

// A synthetic checkouts.txt: lines every reader must take, then lines every reader must leave out.
var checkoutsTxt = "# <dir prefix>  <repo>  <relay program>  <socket dir>\n" +
	"\n" +
	"runner-1a2b- github.com/acme/app " + relay + " " + sockets + "\n" +
	"  runner-3c4d-\tgit@github.com:Acme/API.git\t" + relay + "\t" + sockets + "/runs  \r\n" +
	"other- github.com/globex/unregistered " + relay + " " + sockets + "\n" +
	// left out: each breaks one rule
	"#off- github.com/acme/app " + relay + " " + sockets + "\n" +
	"nodash github.com/acme/app " + relay + " " + sockets + "\n" +
	"- github.com/acme/app " + relay + " " + sockets + "\n" +
	".hidden- github.com/acme/app " + relay + " " + sockets + "\n" +
	"glob*- github.com/acme/app " + relay + " " + sockets + "\n" +
	"three- github.com/acme/app " + relay + "\n" +
	"five- github.com/acme/app " + relay + " " + sockets + " extra\n" +
	"repo- ext::sh " + relay + " " + sockets + "\n" +
	"rel- github.com/acme/app runner " + sockets + "\n" +
	"dots- github.com/acme/app /usr/../workspace/x " + sockets + "\n" +
	"slash- github.com/acme/app /usr//bin/runner " + sockets + "\n" +
	"pct- github.com/acme/app /usr/bin/%S " + sockets + "\n" +
	"ws- github.com/acme/app /workspace/app/runner " + sockets + "\n" +
	"tmp- github.com/acme/app /tmp/runner " + sockets + "\n" +
	"sock- github.com/acme/app " + relay + " /tmp/sockets\n" +
	"root- github.com/acme/app " + relay + " /run/berth-mounts\n" +
	"trail- github.com/acme/app " + relay + " " + sockets + "/\n" +
	"up- github.com/acme/app " + relay + " " + sockets + "/../../secrets\n" +
	"nbsp-\u00a0github.com/acme/app " + relay + " " + sockets + "\n" +
	"last- github.com/initech/last " + relay + " " + sockets // no trailing newline

const checkoutRepos = "app git@github.com:acme/app.git\napi git@github.com:acme/api.git\nlast github.com/initech/last\nrunner-1a2b-kept git@github.com:acme/kept.git\n"

func checkoutFiles(t *testing.T, repos, checkouts string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	r, c := filepath.Join(dir, "repos.txt"), filepath.Join(dir, "checkouts.txt")
	for f, body := range map[string]string{r: repos, c: checkouts} {
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return r, c
}

// TestCheckoutsAgreement: bash, node and Go read the same registrations from checkouts.txt.
func TestCheckoutsAgreement(t *testing.T) {
	want := []string{
		"runner-1a2b- github.com/acme/app " + relay + " " + sockets,
		"runner-3c4d- github.com/acme/api " + relay + " " + sockets + "/runs",
		"other- github.com/globex/unregistered " + relay + " " + sockets,
		"last- github.com/initech/last " + relay + " " + sockets,
	}
	var got []string
	for _, c := range Checkouts([]byte(checkoutsTxt)) {
		got = append(got, strings.Join([]string{c.Prefix, c.Repo, c.Program, c.SocketDir}, " "))
	}
	if !slices.Equal(got, want) {
		t.Errorf("Go:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	_, file := checkoutFiles(t, "", checkoutsTxt)
	check := func(name string, cmd *exec.Cmd) {
		t.Helper()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("%s:\n%s\nwant:\n%s", name, out, strings.Join(want, "\n"))
		}
	}
	if need(t, "bash") {
		check("bash", exec.Command("bash", "-c", `set -euo pipefail; . "$1"; CHECKOUTS_FILE="$2"; checkout_entries`, "bash", policySh, file))
	}
	if need(t, "node") {
		abs, _ := filepath.Abs(guardJS)
		check("node", exec.Command("node", "-e", `const { checkouts } = require(process.argv[1]);
for (const c of checkouts(process.argv[2])) console.log([c.prefix, c.canon, c.program, c.socketDir].join(' '));`, abs, file))
	}
}

func TestManagedDir(t *testing.T) {
	repos, cos := Entries([]byte(checkoutRepos)), Checkouts([]byte(checkoutsTxt))
	for name, want := range map[string]bool{
		"runner-1a2b-1": true, "runner-1a2b-c2": true, "runner-3c4d-0": true, "last-1": true,
		"runner-1a2b-":     false, // nothing after the prefix
		"runner-1a2b":      false,
		"runner-9999-1":    false,
		"xrunner-1a2b-1":   false,
		"runner-1a2b-a b":  false,
		"other-1":          false, // its repo isn't registered
		"runner-1a2b-kept": false, // registered by name: that repo, not a checkout
		"app":              false,
	} {
		if got := ManagedDir(repos, cos, name); got != want {
			t.Errorf("ManagedDir(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestSweepKeepsManagedCheckouts runs entrypoint.sh's sweep (repo_sweep) on a temporary workspace.
func TestSweepKeepsManagedCheckouts(t *testing.T) {
	if !need(t, "bash") {
		return
	}
	repos, checkouts := checkoutFiles(t, checkoutRepos, checkoutsTxt)
	sweep := func(t *testing.T, policy string) (ws, q []string) {
		t.Helper()
		root := t.TempDir()
		work, quarantine := filepath.Join(root, "workspace"), filepath.Join(root, "quarantine")
		for _, d := range []string{".claude", "app", "runner-1a2b-1", "runner-1a2b-c1", "runner-3c4d-0", "runner-1a2b-", "runner-9999-1", "other-1", "stray"} {
			if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(quarantine, 0o755); err != nil {
			t.Fatal(err)
		}
		// Only a real folder is a checkout: not a file, not a link.
		if err := os.WriteFile(filepath.Join(work, "runner-1a2b-file"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("app", filepath.Join(work, "runner-1a2b-link")); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", `set -euo pipefail; REPOS_FILE="$2"; . "$1"; CHECKOUTS_FILE="$3"; repo_sweep "$4" "$5" "$6"`,
			"bash", policySh, repos, checkouts, work, quarantine, filepath.Join(root, "log"))
		cmd.Env = append(os.Environ(), "REPO_POLICY="+policy)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("repo_sweep: %v\n%s", err, out)
		}
		names := func(dir string, strip bool) []string {
			es, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, e := range es {
				n := e.Name()
				if strip { // the quarantine's ".<date>-<time>"
					n = n[:len(n)-len(".20060102-150405")]
				}
				out = append(out, n)
			}
			slices.Sort(out)
			return out
		}
		return names(work, false), names(quarantine, true)
	}
	ws, q := sweep(t, "enforce")
	if want := []string{".claude", "app", "runner-1a2b-1", "runner-1a2b-c1", "runner-3c4d-0"}; !slices.Equal(ws, want) {
		t.Errorf("enforce: left in the workspace %v, want %v", ws, want)
	}
	if want := []string{"other-1", "runner-1a2b-", "runner-1a2b-file", "runner-1a2b-link", "runner-9999-1", "stray"}; !slices.Equal(q, want) {
		t.Errorf("enforce: quarantined %v, want %v", q, want)
	}
	if ws, q = sweep(t, "warn"); len(q) != 0 || len(ws) != 11 {
		t.Errorf("warn moved something: %v, %v", ws, q)
	}
}

// guardRun runs repo-guard.js's hook on a temporary workspace and returns its decision: "" (allowed),
// "deny" or "warn".
type guardRun struct{ ws, repos, checkouts string }

func newGuardRun(t *testing.T, repos, checkouts string) guardRun {
	t.Helper()
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"app", "runner-1a2b-1", "runner-1a2b-kept", "runner-9999-1", "other-1"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("app", filepath.Join(ws, "runner-1a2b-link")); err != nil {
		t.Fatal(err)
	}
	r, c := checkoutFiles(t, repos, checkouts)
	return guardRun{ws: ws, repos: r, checkouts: c}
}

func (g guardRun) hook(t *testing.T, policy, tool, cwd string, input map[string]string) string {
	t.Helper()
	abs, err := filepath.Abs(guardJS)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := json.Marshal(map[string]any{"tool_name": tool, "cwd": cwd, "tool_input": input})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", `const { main } = require(process.argv[1]);
main(process.argv[2], { ws: process.argv[3], repos: process.argv[4], checkouts: process.argv[5] });`,
		abs, string(ev), g.ws, g.repos, g.checkouts)
	cmd.Env = append(os.Environ(), "REPO_POLICY="+policy)
	out, err := cmd.CombinedOutput()
	switch {
	case err != nil:
		t.Fatalf("repo-guard.js: %v\n%s", err, out)
	case len(out) == 0:
		return ""
	case strings.Contains(string(out), `"permissionDecision":"deny"`):
		return "deny"
	case strings.Contains(string(out), "repo policy (warn)"):
		return "warn"
	}
	t.Fatalf("repo-guard.js: %s", out)
	return ""
}

func TestGuardAllowsManagedCheckouts(t *testing.T) {
	if !need(t, "node") {
		return
	}
	g := newGuardRun(t, checkoutRepos, checkoutsTxt)
	at := func(d string) string { return g.ws + "/" + d }
	for _, c := range []struct {
		cwd, command, want string
	}{
		{"runner-1a2b-1", "go test ./...", ""},
		{"runner-1a2b-c7", "git push origin HEAD", ""},
		{"app", "cat " + at("runner-1a2b-1") + "/README.md", ""},
		{"runner-9999-1", "ls", "deny"}, // no such prefix
		{"other-1", "ls", "deny"},       // its repo isn't registered
		{"app", "cat " + at("runner-9999-1") + "/README.md", "deny"},
	} {
		if got := g.hook(t, "enforce", "Bash", at(c.cwd), map[string]string{"command": c.command}); got != c.want {
			t.Errorf("in %s: %q: %q, want %q", c.cwd, c.command, got, c.want)
		}
	}
	for dir, want := range map[string]string{"runner-1a2b-1": "", "runner-9999-1": "deny"} {
		if got := g.hook(t, "enforce", "Read", g.ws, map[string]string{"file_path": at(dir) + "/main.go"}); got != want {
			t.Errorf("reading in %s: %q, want %q", dir, got, want)
		}
	}
}

// TestGuardRelayRemote: the orchestrator makes each checkout with its relay as origin, from its own
// process. In a managed checkout ordinary git by remote name is allowed; outside one it is refused;
// and a command that names an ext:: URL is refused everywhere, in any form.
func TestGuardRelayRemote(t *testing.T) {
	if !need(t, "node") {
		return
	}
	g := newGuardRun(t, checkoutRepos, checkoutsTxt)
	at := func(d string) string { return g.ws + "/" + d }
	declared := "ext::" + relay + " git-relay " + sockets + "/app.git %S"
	q := "'" + declared + "'"
	ordinary := []string{"git status", "git diff", "git commit -am wip", "git fetch origin", "git pull origin main", "git push origin HEAD"}
	for _, command := range ordinary {
		for dir, want := range map[string]string{
			"runner-1a2b-1":  "",
			"runner-1a2b-c7": "",
			"runner-9999-1":  "deny", // no such prefix
			"other-1":        "deny", // its repo isn't registered
		} {
			if got := g.hook(t, "enforce", "Bash", at(dir), map[string]string{"command": command}); got != want {
				t.Errorf("in %s: %q: %q, want %q", dir, command, got, want)
			}
		}
	}
	for _, command := range []string{
		"git remote set-url origin " + q,
		`git remote add relay "` + declared + `"`,
		"git remote set-url --push origin " + q,
		"git -C " + at("runner-1a2b-1") + " remote set-url origin " + q,
		"git remote set-url origin " + declared,
		"git fetch " + q,
		"git push " + q + " HEAD",
		"git clone " + q + " x",
		"git -c protocol.ext.allow=always clone --quiet -c protocol.ext.allow=always -- " + q + " " + at("runner-1a2b-2"),
		"git remote add x 'ext::sh -c id'",
	} {
		for _, dir := range []string{"runner-1a2b-1", "app"} {
			if got := g.hook(t, "enforce", "Bash", at(dir), map[string]string{"command": command}); got != "deny" {
				t.Errorf("in %s: %q: %q, want deny", dir, command, got)
			}
		}
	}
	// warn and off are as before: warn says so and lets it run, off says nothing.
	arbitrary := map[string]string{"command": "git remote add x 'ext::sh -c id'"}
	if got := g.hook(t, "warn", "Bash", at("runner-1a2b-1"), arbitrary); got != "warn" {
		t.Errorf("warn: %q", got)
	}
	if got := g.hook(t, "off", "Bash", at("runner-1a2b-1"), arbitrary); got != "" {
		t.Errorf("off: %q", got)
	}
	// With no registration, the folder isn't a repo.
	none := newGuardRun(t, checkoutRepos, "")
	if got := none.hook(t, "enforce", "Bash", none.ws+"/runner-1a2b-1", map[string]string{"command": "git push origin HEAD"}); got != "deny" {
		t.Errorf("with no checkouts.txt: %q, want deny", got)
	}
}

// TestSweepNeverFollowsALink: /quarantine is node's, and the sweep runs as root: a link waiting at
// the name a folder is about to get doesn't take it into the folder the link points at.
func TestSweepNeverFollowsALink(t *testing.T) {
	if runtime.GOOS != "linux" || !need(t, "bash") {
		t.Skip("repo_sweep runs in the Linux image (mv -T)")
	}
	root := t.TempDir()
	work, quarantine, victim := filepath.Join(root, "workspace"), filepath.Join(root, "quarantine"), filepath.Join(root, "roots")
	for _, d := range []string{work, quarantine, victim} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "planted"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(work, "planted-dir", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Every name the next minute could give them.
	for s := range 60 {
		at := time.Now().Add(time.Duration(s) * time.Second).Format("20060102-150405")
		for _, name := range []string{"planted", "planted-dir"} {
			if err := os.Symlink(victim, filepath.Join(quarantine, name+"."+at)); err != nil {
				t.Fatal(err)
			}
		}
	}
	repos, checkouts := checkoutFiles(t, checkoutRepos, checkoutsTxt)
	cmd := exec.Command("bash", "-c", `set -euo pipefail; REPOS_FILE="$2"; . "$1"; CHECKOUTS_FILE="$3"; repo_sweep "$4" "$5" "$6"`,
		"bash", policySh, repos, checkouts, work, quarantine, filepath.Join(root, "log"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("repo_sweep: %v\n%s", err, out)
	}
	if es, err := os.ReadDir(victim); err != nil || len(es) != 0 {
		t.Errorf("the sweep moved into the link's folder: %v %v", es, err)
	}
	for _, name := range []string{"planted", "planted-dir"} {
		if _, err := os.Lstat(filepath.Join(work, name)); !os.IsNotExist(err) {
			t.Errorf("%s not quarantined: %v", name, err)
		}
	}
	moved, err := filepath.Glob(filepath.Join(quarantine, "planted-dir.*", "src"))
	if err != nil || len(moved) != 1 {
		t.Fatalf("planted-dir isn't in quarantine, as a folder of its own: %v %v", moved, err)
	}
	if fi, err := os.Lstat(filepath.Dir(moved[0])); err != nil || !fi.IsDir() {
		t.Errorf("%s: %v %v, want the moved folder", filepath.Dir(moved[0]), fi, err)
	}
	if log, err := os.ReadFile(filepath.Join(root, "log")); err != nil || strings.Count(string(log), "quarantined /workspace/planted") != 2 {
		t.Errorf("log: %q %v, want both moves", log, err)
	}
}
