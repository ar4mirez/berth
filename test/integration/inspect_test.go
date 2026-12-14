//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/berth/internal/app"
	"github.com/ar4mirez/berth/internal/config"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/host/local"
	"github.com/ar4mirez/berth/internal/ops"
)

// TestInspect: berth.inspect/v1 of a real container on this machine's engine ($BERTH_ENGINE: docker
// by default, podman in the podman jobs): the engine's own inspect answers, and `cp` of /run/berth
// with a process that the real berth-proc supervises. Its variables are named and classified, its
// mounts listed, and no value is in the document.
func TestInspect(t *testing.T) {
	engine := os.Getenv("BERTH_ENGINE")
	if engine == "" {
		engine = "docker"
	}
	eng := func(stdin string, args ...string) string {
		t.Helper()
		c := exec.Command(engine, args...)
		c.Stdin = strings.NewReader(stdin)
		return run(t, c)
	}
	root, err := filepath.Abs("../..")
	mustDo(t, err)
	build := t.TempDir()
	b, err := os.ReadFile(filepath.Join(root, "image", "berth-proc"))
	mustDo(t, err)
	mustDo(t, os.WriteFile(filepath.Join(build, "berth-proc"), b, 0o755))
	mustDo(t, os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(`FROM docker.io/library/debian:stable-slim
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends jq procps >/dev/null && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 1000 node && install -d -m 755 -o node -g node /run/berth
ENV IMAGE_SETTING=from-the-image
COPY berth-proc /usr/local/bin/berth-proc
CMD ["sleep", "infinity"]
`), 0o644))
	eng("", "build", "-q", "-t", "berth-t-inspect:1", build)

	const o = "t-inspect"
	const name, volume = "claude-" + o, "berth-t-inspect-vol"
	// Put together here: not a credential.
	token := "gh" + "p_R4nd0mFixtureValueForTests0123456789"
	random := "q7Jd2LmZ9xVbR4tYk8NpW3sF"

	state := t.TempDir()
	mustDo(t, os.MkdirAll(filepath.Join(state, "orgs", o), 0o700))
	mustDo(t, os.WriteFile(filepath.Join(state, "orgs", o, "org.env"), []byte("MANAGER=berth\nGH_TOKEN="+token+"\n"), 0o600))
	work, conf, sock := t.TempDir(), t.TempDir(), t.TempDir()

	clean := func() {
		_ = exec.Command(engine, "rm", "-f", name).Run()
		_ = exec.Command(engine, "volume", "rm", "-f", volume).Run()
	}
	clean()
	t.Cleanup(clean)
	eng("", "run", "-d", "--name", name, "--env-file", filepath.Join(state, "orgs", o, "org.env"), "-e", "ORG="+o,
		"-v", work+":/workspace", "-v", conf+":/config:ro", "-v", sock+":/run/berth-mounts/agent",
		"-v", volume+":/var/data", "--tmpfs", "/scratch", "berth-t-inspect:1")

	a := app.New(config.State{Home: config.Home{Path: state}}, host.WithEngine(local.New(), engine), nil, &bytes.Buffer{}, &bytes.Buffer{}, os.Getenv)
	inspect := func() (ops.Inspect, string) {
		t.Helper()
		out, err := ops.GetInspect(context.Background(), a, o)
		mustDo(t, err)
		j, err := json.Marshal(out)
		mustDo(t, err)
		for _, v := range []string{token, random} {
			if strings.Contains(string(j), v) {
				t.Fatal("the document holds a value")
			}
		}
		for _, s := range out.Sources {
			if s.Status != ops.StatusInspected {
				t.Errorf("source %s: %s (%s)", s.Name, s.Status, s.Reason)
			}
		}
		if !out.Inspected || out.State != "running" {
			t.Fatalf("%s", j)
		}
		return out, string(j)
	}
	has := func(out ops.Inspect, doc, name, source, process, kind string) {
		t.Helper()
		if !slices.Contains(out.Environment, ops.InspectVar{Name: name, Source: source, Process: process, Kind: kind}) {
			t.Errorf("no %s from %s (%s) as %s in %s", name, source, process, kind, doc)
		}
	}

	// Before any process was started: /run/berth/procs isn't there, and that is not unknown.
	out, doc := inspect()
	has(out, doc, "GH_TOKEN", ops.InspectOrg, "", ops.KindGitHubToken)
	has(out, doc, "ORG", ops.InspectCompose, "", ops.KindNone)
	has(out, doc, "IMAGE_SETTING", ops.InspectImage, "", ops.KindNone)
	mounts := map[string]string{}
	for _, m := range out.Mounts {
		ro := "rw"
		if m.ReadOnly {
			ro = "ro"
		}
		mounts[m.Target] = strings.TrimSpace(m.Kind + " " + ro + " " + strings.Join(m.Flags, ","))
	}
	for target, want := range map[string]string{
		"/workspace": "bind rw", "/config": "bind ro credentials", "/run/berth-mounts/agent": "socket rw",
		"/var/data": "volume rw", "/scratch": "tmpfs rw",
	} {
		if mounts[target] != want {
			t.Errorf("mount %s: %q, want %q (%v)", target, mounts[target], want, mounts)
		}
	}

	// A process the real berth-proc supervises.
	eng(`{"argv":["sleep","600"],"cwd":"/tmp","env":{"API_KEY":"`+random+`"}}`, "exec", "-i", "-u", "node", name, "/usr/local/bin/berth-proc", "start", "worker")
	out, doc = inspect()
	has(out, doc, "API_KEY", ops.InspectProcesses, "worker", ops.KindHighEntropy)

	// Stopped is not inspected.
	eng("", "stop", "-t", "1", name)
	stopped, err := ops.GetInspect(context.Background(), a, o)
	mustDo(t, err)
	if stopped.Inspected || stopped.State != "stopped" || len(stopped.Environment) != 0 {
		t.Errorf("stopped: %+v", stopped)
	}
}
