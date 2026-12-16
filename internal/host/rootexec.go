package host

import (
	"slices"
	"strings"
)

// RootPATH is the PATH berth gives what it runs as root in an org's container. The image's own PATH
// starts with folders node writes to (mise shims, ~/.local/bin), where a session could leave a file
// named like what berth is about to run, or like anything such a script runs.
const RootPATH = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// RootExec is args with RootPATH set, when they exec into an org's container as root; anything else
// is returned as it is. Every Execer applies it, so that no caller can forget to.
func RootExec(args []string) []string {
	if len(args) < 3 || !slices.Contains([]string{EngineDocker, EnginePodman, EngineApple}, args[0]) || args[1] != "exec" {
		return args
	}
	i := 2
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		flag, value, joined := strings.Cut(args[i], "=")
		switch flag {
		case "-u", "--user", "-e", "--env", "-w", "--workdir":
			if !joined && i+1 < len(args) {
				i++
				value = args[i]
			}
		}
		if (flag == "-u" || flag == "--user") && value != "root" && value != "0" {
			return args
		}
	}
	if i >= len(args) || !strings.HasPrefix(args[i], "claude-") {
		return args
	}
	return append([]string{args[0], "exec", "-e", RootPATH}, args[2:]...)
}
