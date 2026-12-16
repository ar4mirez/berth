//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/berth/internal/contract"
)

// TestMirrorAttach: the package mirror on this machine's Docker. berth builds berth-egress, makes
// berth-mirror, and keeps it on the network of an org in mirror mode across up, restart and down.
// The org runs the released image with this tree's firewall on top, which is what allows the mirror's
// name (.github/workflows/image.yml installs through the mirror with the whole image).
func TestMirrorAttach(t *testing.T) {
	bin := os.Getenv("BERTH_BIN")
	if bin == "" {
		t.Skip("BERTH_BIN not set (the integration workflow builds berth and sets it)")
	}
	if e := os.Getenv("BERTH_ENGINE"); e != "" && e != "docker" {
		t.Skip("the mirror is tested on Docker")
	}
	requireDocker(t)
	const o = "t-mir"
	network := "claude-" + o + "_default"
	home, err := os.MkdirTemp("", "berth-mirror-")
	mustDo(t, err)
	state := filepath.Join(home, "state")
	env := append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "cfg"),
		"BERTH_HOME="+state, "BERTH_PUBLISHED_IMAGE=none", "BERTH_PUBLISHED_EGRESS_IMAGE=none")
	berth := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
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

	// The org's image, under the tag berth expects, so that up takes it as it is.
	root, err := filepath.Abs("../..")
	mustDo(t, err)
	build := t.TempDir()
	for _, f := range []string{"init-firewall.sh", "mirror-env.sh"} {
		b, err := os.ReadFile(filepath.Join(root, "image", f))
		mustDo(t, err)
		mustDo(t, os.WriteFile(filepath.Join(build, f), b, 0o755))
	}
	mustDo(t, os.WriteFile(filepath.Join(build, "Dockerfile"), []byte("FROM "+publishedImage+
		"\nCOPY init-firewall.sh /usr/local/bin/\nCOPY mirror-env.sh /usr/local/lib/claude-env/\n"), 0o644))
	tag := strings.TrimSpace(must("image-tag"))
	_ = exec.Command("docker", "rm", "-f", contract.MirrorContainer).Run()
	t.Cleanup(func() {
		_, _ = berth("down", o)
		_ = exec.Command("docker", "rm", "-f", contract.MirrorContainer).Run()
		_ = exec.Command("docker", "volume", "rm", contract.MirrorVolume).Run()
		_ = exec.Command("docker", "run", "--rm", "-v", state+":/s", "--entrypoint", "rm", tag, "-rf", "/s/orgs").Run()
		_ = exec.Command("docker", "rmi", "-f", tag).Run() // other tests expect their own under it
		_ = os.RemoveAll(home)
	})
	docker(t, "build", "-q", "-t", tag, build)

	// attached is whether the mirror is on the org's network, under its name.
	attached := func() bool {
		out, err := exec.Command("docker", "inspect", "-f",
			`{{with index .NetworkSettings.Networks "`+network+`"}}{{range .Aliases}}{{.}} {{end}}{{end}}`,
			contract.MirrorContainer).CombinedOutput()
		return err == nil && strings.Contains(string(out), contract.MirrorName)
	}
	// reaches waits for the org to get an answer from url.
	reaches := func(url string, wait time.Duration) bool {
		deadline := time.Now().Add(wait)
		for {
			if exec.Command("docker", "exec", "claude-"+o, "curl", "-fsS", "-o", "/dev/null", "-m", "8", url).Run() == nil {
				return true
			}
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(2 * time.Second)
		}
	}
	healthz := contract.MirrorURL + "/healthz"
	mirrorID := func() string {
		return strings.TrimSpace(docker(t, "inspect", "-f", "{{.Id}}", contract.MirrorContainer))
	}

	must("org", "create", o, "--name", "Test User", "--email", "test@example.com")
	must("fw", o, "mirror", "on")
	must("up", o)
	if !attached() {
		t.Fatalf("after up, %s isn't on %s", contract.MirrorContainer, network)
	}
	if !reaches(healthz, 3*time.Minute) {
		out, _ := exec.Command("docker", "logs", "claude-"+o).CombinedOutput()
		t.Fatalf("the org can't reach the mirror:\n%s", out)
	}
	if reaches("https://registry.npmjs.org/", 0) {
		t.Error("an org in mirror mode reaches the npm registry")
	}
	first := mirrorID()

	must("restart", o)
	if !attached() || !reaches(healthz, time.Minute) {
		t.Errorf("after restart: attached %v", attached())
	}
	if got := mirrorID(); got != first {
		t.Error("restart replaced the mirror")
	}

	must("down", o)
	if attached() {
		t.Error("after down, the mirror is still on the org's network")
	}
	if out := docker(t, "network", "ls", "--format", "{{.Name}}"); strings.Contains(out, network) {
		t.Errorf("down left the org's network:\n%s", out)
	}

	// Up again, and a stopped mirror is started.
	docker(t, "stop", contract.MirrorContainer)
	must("up", o)
	if !attached() || !reaches(healthz, time.Minute) {
		t.Errorf("after up again: attached %v", attached())
	}

	// Off: the next restart takes it off.
	must("fw", o, "mirror", "off")
	if !attached() {
		t.Error("fw mirror off changed the running org")
	}
	must("restart", o)
	if attached() {
		t.Error("after mirror off and restart, the mirror is still attached")
	}
	if reaches(healthz, 0) {
		t.Error("after mirror off, the org still reaches the mirror")
	}
	must("down", o)
}
