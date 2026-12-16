package host

import (
	"slices"
	"strings"
	"testing"
)

func TestRootExec(t *testing.T) {
	for in, rooted := range map[string]bool{
		"docker exec claude-acme init-firewall.sh apply":      true,
		"podman exec claude-acme sh -c true":                  true,
		"container exec claude-acme cat /run/firewall.status": true,
		"docker exec -i claude-acme cat":                      true,
		"docker exec -u root claude-acme id":                  true,
		"docker exec --user=0 claude-acme id":                 true,
		"docker exec -e A=1 claude-acme id":                   true,
		// Run as node, the session's own PATH is what is wanted.
		"docker exec -it -u node claude-acme tmux": false,
		"docker exec --user=node claude-acme id":   false,
		"docker exec -u 1000 claude-acme id":       false,
		// Not an org's container, not an exec.
		"docker exec berth-host-guard bash": false,
		"docker inspect claude-acme":        false,
		"git exec claude-acme":              false,
		"docker exec":                       false,
	} {
		args := strings.Fields(in)
		got := RootExec(args)
		if rooted != slices.Contains(got, RootPATH) {
			t.Errorf("%s: %q", in, got)
			continue
		}
		if rooted {
			got = slices.Delete(slices.Clone(got), 2, 4)
		}
		if !slices.Equal(got, args) {
			t.Errorf("%s: changed to %q", in, got)
		}
	}
}
