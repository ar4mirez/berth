package image

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TestRootPath: root-path.sh, which the image's root scripts source, leaves only absolute folders
// outside /home and /workspace on PATH, and keeps the whole PATH for what is then started as node.
// That the scripts do source it, before they look anything up, is shown by running them in the
// image (.github/workflows/image.yml, "root runs nothing a session can plant").
func TestRootPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("root-path.sh runs in the Linux image")
	}
	script, err := filepath.Abs(filepath.Join(dir, "root-path.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const image = "/home/node/.mise/data/shims:/home/node/.local/bin:/workspace/bin:.::relative:/usr/local/bin:/usr/bin:/tmp/stub"
	c := exec.Command("/bin/bash", "-euo", "pipefail", "-c", `. "$1"; printf '%s|%s' "$PATH" "$(/usr/bin/env | /bin/sed -n 's/^BERTH_SESSION_PATH=//p')"`, "x", script)
	c.Env = []string{"PATH=" + image}
	out, err := c.CombinedOutput()
	if want := "/usr/local/bin:/usr/bin:/tmp/stub|" + image; err != nil || string(out) != want {
		t.Errorf("%v: %s\nwant %s", err, out, want)
	}
}
