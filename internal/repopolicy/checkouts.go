package repopolicy

import (
	"regexp"
	"slices"
	"strings"
)

// Managed checkouts (docs/repo-policy.md#managed-checkouts): checkouts.txt binds a folder-name
// prefix under /workspace to one registered repo and to one relay, for folders an orchestrator makes
// and names itself. image/repo-policy.sh and image/repo-guard.js keep the same rules.

// MountsRoot is where an org's socket mounts are in its container: a relay's socket is under it.
const MountsRoot = "/run/berth-mounts"

var (
	prefixRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*-$`)
	pathRE   = regexp.MustCompile(`^(/[A-Za-z0-9._+@-]+)+$`)
	nameRE   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// Checkout is one line of checkouts.txt.
type Checkout struct {
	// Prefix starts the folder's name under /workspace, and ends in "-".
	Prefix string
	// Repo is the canonical form of the repo those folders are checkouts of.
	Repo string
	// Program is the relay's path in the container: the orchestrator makes the checkouts'
	// origin "ext::<Program> git-relay <SocketDir>/<socket> %S" (the container doesn't check it).
	Program string
	// SocketDir is the directory under MountsRoot that holds the relay's sockets.
	SocketDir string
}

// ValidPrefix reports whether s can be a checkout's prefix.
func ValidPrefix(s string) bool { return prefixRE.MatchString(s) }

// plainPath reports whether p is absolute and plain: no . or .., no empty segment, and nothing a
// shell or ext:: splits or expands.
func plainPath(p string) bool {
	s := strings.Split(p, "/")
	return pathRE.MatchString(p) && !slices.Contains(s, ".") && !slices.Contains(s, "..")
}

// ValidProgram reports whether p can be a relay's program: a plain path that the workspace and /tmp
// don't hold, so nothing a repo or a task writes is named as the relay.
func ValidProgram(p string) bool {
	return plainPath(p) && !strings.HasPrefix(p, "/workspace/") && !strings.HasPrefix(p, "/tmp/")
}

// ValidSocketDir reports whether d can hold a relay's sockets: a plain path under MountsRoot.
func ValidSocketDir(d string) bool { return plainPath(d) && strings.HasPrefix(d, MountsRoot+"/") }

// Checkouts parses checkouts.txt like checkout_entries: one "<prefix> <repo> <program>
// <socket dir>" per line, fields split as in repos.txt. A line that breaks any rule is left out, so
// it allows nothing.
func Checkouts(data []byte) []Checkout {
	var out []Checkout
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.FieldsFunc(strings.TrimSuffix(line, "\r"), func(r rune) bool { return r == ' ' || r == '\t' })
		if len(f) != 4 || strings.HasPrefix(f[0], "#") {
			continue
		}
		c := Checkout{Prefix: f[0], Repo: Canon(f[1], ""), Program: f[2], SocketDir: f[3]}
		if ValidPrefix(c.Prefix) && c.Repo != "" && ValidProgram(c.Program) && ValidSocketDir(c.SocketDir) {
			out = append(out, c)
		}
	}
	return out
}

// Matches reports whether a folder called name falls under the checkout's prefix.
func (c Checkout) Matches(name string) bool {
	return len(name) > len(c.Prefix) && strings.HasPrefix(name, c.Prefix) && nameRE.MatchString(name)
}

// ManagedDir reports whether the folder called name is a managed checkout: not registered by name in
// repos, under the prefix of a checkout whose repo is registered there.
func ManagedDir(repos []Entry, checkouts []Checkout, name string) bool {
	if slices.ContainsFunc(repos, func(e Entry) bool { return e.Dir == name }) {
		return false
	}
	return slices.ContainsFunc(checkouts, func(c Checkout) bool { return c.Matches(name) && Allowed(repos, c.Repo) })
}
