package ops

import (
	"path"

	"github.com/ar4mirez/berth/internal/repopolicy"
)

// Managed checkouts (berth-only, docs/repo-policy.md#managed-checkouts): an orchestrator's own
// folders under /workspace, allowed by a name prefix that is bound, from the host, to one registered
// repo and one relay. The list is orgs/<org>/config/checkouts.txt, which the container reads at
// /config/checkouts.txt: a change applies within 30s, and restarts nothing.

// CheckoutsFile is an org's checkouts.txt.
func CheckoutsFile(s System, org string) string {
	return path.Join(s.OrgsDir(), org, "config", "checkouts.txt")
}

// readCheckouts is the checkouts the container would honour (none when there is no file).
func readCheckouts(s System, org string) []repopolicy.Checkout {
	data, err := s.ReadFile(CheckoutsFile(s, org))
	if err != nil {
		return nil
	}
	return repopolicy.Checkouts(data)
}

// ManagedCheckout is one registration.
type ManagedCheckout struct {
	Prefix string `json:"prefix"`
	// Repo is the registered repo the folders are checkouts of, as host/path.
	Repo string `json:"repo"`
	// Relay is the relay program's path in the container, and SocketDir the directory of its
	// sockets: the orchestrator makes a checkout's origin "ext::<relay> git-relay <socket_dir>/<socket> %S".
	Relay     string `json:"relay"`
	SocketDir string `json:"socket_dir"`
	// Active is false while the repo isn't registered: the prefix then allows nothing.
	Active bool `json:"active"`
}

// Checkouts is `repo checkouts <org>` (berth.checkouts/v1).
type Checkouts struct {
	Schema    string            `json:"schema"`
	Org       string            `json:"org"`
	Checkouts []ManagedCheckout `json:"checkouts"`
}

// CheckoutDoc is one registration as the API set it (berth.checkout/v1).
type CheckoutDoc struct {
	Schema    string `json:"schema"`
	Org       string `json:"org"`
	Prefix    string `json:"prefix"`
	Repo      string `json:"repo"`
	Relay     string `json:"relay"`
	SocketDir string `json:"socket_dir"`
}

// GetCheckouts is `repo checkouts <org> ls`.
func GetCheckouts(s System, org string) (Checkouts, error) {
	out := Checkouts{Schema: "berth.checkouts/v1", Org: org, Checkouts: []ManagedCheckout{}}
	if err := NeedOrg(s, org); err != nil {
		return out, err
	}
	repos := repoEntries(s, org)
	for _, c := range readCheckouts(s, org) {
		out.Checkouts = append(out.Checkouts, ManagedCheckout{Prefix: c.Prefix, Repo: c.Repo, Relay: c.Program,
			SocketDir: c.SocketDir, Active: repopolicy.Allowed(repos, c.Repo)})
	}
	return out, nil
}
