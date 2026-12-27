//go:build integration

package integration

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/berth/internal/apiclient"
	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/ops"
)

// TestHeldEgress: a held narrowing (#261) through a running `berth serve`, on a real container: what it
// reaches before and after a restart, a `berth restart` (which recreates it) included, and who can lift
// it. What the firewall does with one in detail is test/image/firewall_held.sh's. On berth's own image, built
// here from this commit's image/: the published one other tests pull is from before held narrowings.
func TestHeldEgress(t *testing.T) {
	bin := os.Getenv("BERTH_BIN")
	if bin == "" {
		t.Skip("BERTH_BIN not set (the integration workflow builds berth and sets it)")
	}
	const o = "t-egress"
	home, err := os.MkdirTemp("", "berth-egress-")
	mustDo(t, err)
	state, sock := filepath.Join(home, "state"), filepath.Join(home, "b.sock")
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "BERTH_SPELLINGS=") }),
		"HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "cfg"), "BERTH_HOME="+state, "BERTH_PUBLISHED_IMAGE=none", "BERTH_SOCKET="+sock)
	must := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("berth %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	tag := strings.TrimSpace(must("image-tag"))
	t.Cleanup(func() {
		cmd := exec.Command(bin, "down", o)
		cmd.Env = env
		_ = cmd.Run()
		_ = exec.Command("docker", "run", "--rm", "-v", state+":/s", "--entrypoint", "rm", tag, "-rf", "/s/orgs", "/s/backups").Run()
		_ = os.RemoveAll(home)
	})
	must("org", "create", o, "--name", "Test User", "--email", "test@example.com")
	envFile := filepath.Join(state, "orgs", o, "org.env")
	b, err := os.ReadFile(envFile)
	mustDo(t, err)
	for k, v := range map[string]string{"SSH_PORT": "2393", "TTYD_PORT": "7893", "BIND_ADDR": "127.0.0.1"} {
		b = regexp.MustCompile(`(?m)^`+k+`=.*$`).ReplaceAll(b, []byte(k+"="+v))
	}
	mustDo(t, os.WriteFile(envFile, b, 0o600))
	mustDo(t, os.WriteFile(filepath.Join(state, "orgs", o, "config", "firewall.txt"), []byte("mode on\nexample.com\niana.org\n"), 0o644))

	srv := exec.Command(bin, "serve")
	srv.Env = env
	mustDo(t, srv.Start())
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	api := apiclient.Unix(sock)
	for i := 0; ; i++ {
		if _, err := api.Info(t.Context()); err == nil {
			break
		} else if i > 100 {
			t.Fatalf("berth serve never answered: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	kind := func(err error) ops.Kind {
		var e *ops.Error
		if errors.As(err, &e) {
			return e.Kind
		}
		return ""
	}

	if _, err := api.EgressHold(t.Context(), o, "run-1", []string{"example.com"}); kind(err) != ops.KindNotRunning {
		t.Fatalf("held with the org down: %v", err)
	}
	must("up", o)
	// settled waits for the container's own first apply: "on 4 narrowed", say, once it has started.
	settled := func(what, prefix, suffix string) {
		t.Helper()
		var st string
		for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			out, _ := exec.Command("docker", "exec", "claude-"+o, "cat", contract.FirewallStatus).Output()
			if st = strings.TrimSpace(string(out)); strings.HasPrefix(st, prefix) && strings.HasSuffix(st, suffix) {
				return
			}
			if narrow := strings.Contains(st, "narrowed"); suffix == "narrowed" && strings.HasPrefix(st, "on ") && !narrow {
				t.Fatalf("%s: the container came up with the whole allowlist: %q", what, st)
			}
		}
		t.Fatalf("%s: the firewall's status is %q", what, st)
	}
	reaches := func(host string) bool {
		for range 2 {
			if exec.Command("docker", "exec", "-u", "node", "claude-"+o, "curl", "-s", "-o", "/dev/null", "--max-time", "8", "https://"+host).Run() == nil {
				return true
			}
		}
		return false
	}
	only := func(what string, want map[string]bool) {
		t.Helper()
		for host, ok := range want {
			if reaches(host) != ok {
				t.Errorf("%s: %s reachable: %v, want %v", what, host, !ok, ok)
			}
		}
	}
	all := map[string]bool{"example.com": true, "iana.org": true, "github.com": true}
	narrow := map[string]bool{"example.com": true, "iana.org": false, "github.com": false}
	settled("up", "on ", "")
	only("before", all)

	if _, err := api.EgressHold(t.Context(), o, "run-1", []string{"example.com", "example.org"}); kind(err) != ops.KindUsage || !strings.Contains(err.Error(), "example.org") {
		t.Errorf("a host outside the allowlist: %v", err)
	}
	if e, err := api.EgressShow(t.Context(), o); err != nil || e.State != ops.EgressAllowlist || e.Narrowing != nil || !slices.Contains(e.Hosts, "iana.org") {
		t.Errorf("after a refused one: %+v %v", e, err)
	}
	e, err := api.EgressHold(t.Context(), o, "run-1", []string{"example.com"})
	if err != nil || e.State != ops.EgressNarrowed || e.Narrowing == nil || e.Narrowing.Holder != "run-1" || !e.Narrowing.Applied || !slices.Equal(e.Hosts, []string{"example.com"}) {
		t.Fatalf("held: %+v %+v %v", e, e.Narrowing, err)
	}
	only("held", narrow)
	if out := must("fw", "show", o); !strings.Contains(out, "held by run-1") {
		t.Errorf("fw show: %s", out)
	}

	// The status file outlives a restart: without it, what is read next is the new start's.
	if out, err := exec.Command("docker", "exec", "claude-"+o, "rm", contract.FirewallStatus).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	out, err := exec.Command("docker", "restart", "-t", "2", "claude-"+o).CombinedOutput()
	if err != nil {
		t.Fatalf("docker restart: %v %s", err, out)
	}
	settled("after a restart", "on ", "narrowed")
	only("after a restart", narrow)
	must("restart", o)
	settled("after berth restart", "on ", "narrowed")
	only("after berth restart", narrow)

	if e, err := api.EgressLift(t.Context(), o, "run-2"); err != nil || e.Narrowing == nil || e.Narrowing.Holder != "run-1" {
		t.Errorf("lifted by another: %+v %v", e, err)
	}
	only("after another holder's DELETE", narrow)
	if e, err := api.EgressLift(t.Context(), o, "run-1"); err != nil || e.Narrowing != nil || e.State != ops.EgressAllowlist {
		t.Errorf("lifted: %+v %v", e, err)
	}
	only("lifted", all)

	// What berth writes is what the container's script reads: both take the same holder names.
	for _, holder := range []string{"a", "0", "Run-1.2_b", strings.Repeat("r", 64)} {
		if e, err := api.EgressHold(t.Context(), o, holder, []string{"example.com"}); err != nil || e.Narrowing == nil || e.Narrowing.Holder != holder || !e.Narrowing.Applied {
			t.Errorf("held by %q: %+v %v", holder, e, err)
		}
	}
	held := filepath.Join(state, "orgs", o, "config", "firewall.held")
	for _, holder := range []string{"-x", ".x", "_x", "a b", "a/b", "../run", "a:b", strings.Repeat("r", 65)} {
		if ops.HolderName.MatchString(holder) {
			t.Errorf("berth takes the holder %q", holder)
		}
		mustDo(t, os.WriteFile(held, []byte(ops.HeldText(holder, "anthropic", []string{"example.com"})), 0o644))
		var exit *exec.ExitError
		if out, err := exec.Command("docker", "exec", "claude-"+o, contract.FirewallScript, "apply").CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Errorf("an apply with the holder %q: %v %s", holder, err, out)
		}
		if out, err := exec.Command("docker", "exec", "claude-"+o, "cat", contract.FirewallStatus).Output(); err != nil || !strings.HasPrefix(string(out), "on 0 narrowed (bad narrow list") {
			t.Errorf("the container takes the holder %q: %s %v", holder, out, err)
		}
	}

	// The owner's way out.
	if _, err := api.EgressHold(t.Context(), o, "run-3", []string{}); err != nil {
		t.Errorf("held to nothing: %v", err)
	}
	only("held to nothing", map[string]bool{"example.com": false})
	must("fw", "unnarrow", o)
	only("fw unnarrow", all)
}
