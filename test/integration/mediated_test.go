//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/berth/internal/app"
	"github.com/ar4mirez/berth/internal/config"
	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/host/local"
	"github.com/ar4mirez/berth/internal/ops"
)

// TestEngineLifecycleMediated: an org with mediated credentials on this machine's engine, on berth's
// real image, built here from this commit's image/ (the published image other tests pull predates
// mediated mode's entrypoint handling): it starts without any credential store, everything it runs
// comes up, a socket mount works, and `inspect` finds no credential mount and no credential
// variable. Through the Engine API (Docker) and through compose.
func TestEngineLifecycleMediated(t *testing.T) {
	bin := os.Getenv("BERTH_BIN")
	if bin == "" {
		t.Skip("BERTH_BIN not set (the integration workflow builds berth and sets it)")
	}
	engine := os.Getenv("BERTH_ENGINE")
	if engine == "" {
		engine = "docker"
	}
	const o = "t-med"
	home, err := os.MkdirTemp("", "berth-mediated-")
	mustDo(t, err)
	state := filepath.Join(home, "state")
	env := append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(home, "cfg"),
		"BERTH_SPELLINGS=ccenv", "BERTH_HOME="+state, "BERTH_PUBLISHED_IMAGE=none")
	if engine != "podman" {
		env = append(env, "HOME="+home)
	}
	var api string // BERTH_ENGINE_API for the next commands
	berth := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		if api != "" {
			cmd.Env = append(append([]string{}, env...), "BERTH_ENGINE_API="+api)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := berth(args...)
		if err != nil {
			t.Fatalf("berth %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	eng := func(args ...string) (string, error) {
		b, err := exec.Command(engine, args...).CombinedOutput()
		return strings.TrimSpace(string(b)), err
	}
	tag := strings.TrimSpace(must("image-tag"))
	t.Cleanup(func() {
		_, _ = berth("down", o)
		_, _ = eng("run", "--rm", "-v", state+":/s", "--entrypoint", "rm", tag, "-rf", "/s/orgs")
		if engine == "podman" {
			_ = exec.Command("podman", "unshare", "rm", "-rf", home).Run()
		}
		_ = os.RemoveAll(home)
		// Later tests find berth's tag missing, as they did before, and pull the published image.
		_, _ = eng("rmi", "-f", tag)
	})
	// Whatever is under berth's tag (a stub, or the published image an earlier test pulled) is
	// not this commit's image: build that one.
	_, _ = eng("rmi", "-f", tag)
	must("build")

	// A socket of this user's, in a directory of its own.
	dir, err := os.MkdirTemp("", "bm")
	mustDo(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	mustDo(t, os.Chmod(dir, 0o700))
	l, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	mustDo(t, err)
	t.Cleanup(func() { _ = l.Close() })

	must("init", o, "--name", "Test User", "--email", "test@example.com", "--credentials", "mediated")
	// Credentials the org holds on the host, put together here: none is real.
	token := "gh" + "p_R4nd0mFixtureValueForTests0123456789"
	envPath := filepath.Join(state, "orgs", o, "org.env")
	b, err := os.ReadFile(envPath)
	mustDo(t, err)
	mustDo(t, os.WriteFile(envPath, []byte(strings.Replace(string(b), "GH_TOKEN=\n", "GH_TOKEN="+token+"\n", 1)), 0o600))
	must("mount", o, "add", "agent", filepath.Join(dir, "agent.sock"), "/run/berth-mounts/agent/agent.sock")

	name := "claude-" + o
	diag := func() string {
		st, _ := eng("inspect", "-f", "{{json .State}}", name)
		logs, _ := eng("logs", "--tail", "40", name)
		return st + "\n" + logs
	}
	a := app.New(config.State{Home: config.Home{Path: state}}, host.WithEngine(local.New(), engine), nil, &bytes.Buffer{}, &bytes.Buffer{}, os.Getenv)
	check := func(how string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Minute)
		for {
			st, _ := eng("exec", name, "cat", contract.FirewallStatus)
			logs, _ := eng("logs", name)
			if strings.HasPrefix(st, "on") && strings.Contains(logs, "claude-env["+o+"]: ready") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the container never became ready (%q):\n%s", how, st, diag())
			}
			time.Sleep(2 * time.Second)
		}
		sh := func(script string) {
			t.Helper()
			var out string
			var err error
			// The tmux session and sshd start just after the ready line.
			for range 15 {
				if out, err = eng("exec", name, "sh", "-c", script); err == nil {
					return
				}
				time.Sleep(2 * time.Second)
			}
			t.Errorf("%s: %s: %v %s\n%s", how, script, err, out, diag())
		}
		sh(`[ -L /config ] && [ -s /config/firewall.txt ] && grep -q acme/widgets /config/repos.txt && [ -e /config/authorized_keys ]`)
		sh(`[ -z "$(ls -A /config/secrets)" ] && [ ! -e /opt/claude-secrets/ssh/id_ed25519 ]`)
		sh(`[ -z "${GH_TOKEN+set}" ] && [ -z "${CLAUDE_CODE_OAUTH_TOKEN+set}" ] && [ "$BERTH_CREDENTIALS" = mediated ]`)
		sh(`[ -e /etc/claude-env/mediated ] && ! grep -q TOKEN /etc/claude-env/env`)
		sh(`pgrep -x sshd >/dev/null && ! pgrep -x ttyd >/dev/null && ! pgrep -f '[r]c-supervisor' >/dev/null`)
		sh(`runuser -u node -- tmux has-session -t main`)
		sh(`runuser -u node -- sh -c 'touch /home/node/.claude/t /workspace/.claude-t && rm /workspace/.claude-t && mkdir -p /home/node/.config/t'`)
		sh(`[ -S /run/berth-mounts/agent/agent.sock ]`)

		out, err := ops.GetInspect(context.Background(), a, o)
		mustDo(t, err)
		j, err := json.Marshal(out)
		mustDo(t, err)
		if !out.Inspected || len(out.Mounts) == 0 || strings.Contains(string(j), token) {
			t.Fatalf("%s: %s", how, j)
		}
		for _, m := range out.Mounts {
			if len(m.Flags) != 0 {
				t.Errorf("%s: mount %s is flagged %v", how, m.Target, m.Flags)
			}
		}
		for _, v := range out.Environment {
			if v.Kind != ops.KindNone {
				t.Errorf("%s: variable %s (%s) is %s", how, v.Name, v.Source, v.Kind)
			}
		}
	}

	up := must("up", o)
	if !strings.Contains(up, "not given to the container: GH_TOKEN") {
		t.Errorf("up doesn't name what it withholds:\n%s", up)
	}
	must("repo", "add", o, "acme/widgets", "--no-clone")
	check("up")
	api = "0" // and through compose
	must("restart", o)
	check("restart through compose")
	must("down", o)
}
