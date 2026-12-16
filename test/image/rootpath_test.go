package image

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestRootPath: what runs as root in the image looks nothing up where node writes, what is then
// started as node has the whole PATH again, and the scripts root runs source it.
func TestRootPath(t *testing.T) {
	for _, name := range []string{"entrypoint.sh", "init-firewall.sh", "git-transport", "rc-supervisor.sh"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		// `env bash` would find bash on the PATH before the script could say which PATH.
		if !strings.HasPrefix(string(b), "#!/bin/bash\n") || !strings.Contains(string(b), ". /usr/local/lib/claude-env/root-path.sh") {
			t.Errorf("%s runs as root: it needs #!/bin/bash and root-path.sh", name)
		}
	}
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
