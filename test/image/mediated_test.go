package image

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSecretDropMediated: in an org whose credentials are mediated (the entrypoint's marker),
// image/berth-secret-drop takes no value and leaves nothing behind.
func TestSecretDropMediated(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(dir, "berth-secret-drop"))
	if err != nil {
		t.Fatal(err)
	}
	const marker = "/etc/claude-env/mediated"
	if !strings.Contains(string(src), marker) {
		t.Fatalf("berth-secret-drop no longer looks for %s", marker)
	}
	d := t.TempDir()
	mine := filepath.Join(d, "mediated")
	script := filepath.Join(d, "berth-secret-drop")
	for p, body := range map[string]string{mine: "", script: strings.ReplaceAll(string(src), marker, mine)} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	drop := filepath.Join(d, "drop")
	run := func(args ...string) (string, error) {
		cmd := exec.Command("bash", append([]string{script}, args...)...)
		cmd.Env = append(os.Environ(), "BERTH_DROP_DIR="+drop)
		cmd.Stdin = strings.NewReader("value\n")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("OPENROUTER_API_KEY"); err == nil || !strings.Contains(out, "mediated") {
		t.Errorf("a drop was taken: %v %q", err, out)
	}
	if _, err := os.Stat(drop); !os.IsNotExist(err) {
		t.Errorf("something was written: %v", err)
	}
	if out, err := run("--list"); err != nil || out != "" {
		t.Errorf("--list: %v %q", err, out)
	}
}
