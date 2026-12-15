package mcpsrv

import (
	"context"

	"github.com/ar4mirez/berth/internal/ops"
)

// Credentials mode (docs/api.md#mediated-credentials): whether an org's container is given its
// credential stores and variables, or none of them because something outside it does what needs
// them. Setting it only writes org.env: the restart that applies it is its own operation.

type credentialsSetArgs struct {
	Org  string `json:"org" jsonschema:"the org, as in acme, or acme@box1 for one on a registered host"`
	Mode string `json:"mode" jsonschema:"stored (the default): the container gets the org's credential stores and variables; mediated: it gets none of them"`
}

func (a credentialsSetArgs) auditArgs() map[string]any {
	return map[string]any{"org": a.Org, "mode": a.Mode}
}

func init() {
	// Going back to stored gives a container its credentials again: for a person to decide through
	// the API, never for an agent to give itself.
	noMCP["credentials_set"] = true
}

func (s *server) credentialsTools() {
	add(s, "credentials_show", "credentials", "", "Whether an org's container gets its credential stores and variables (stored) or none of them (mediated), whether the running container still has the other, and the names of the variables kept from it. Never a value.",
		func(ctx context.Context, c *call, in orgArg) (ops.Credentials, error) {
			b, o, err := c.at(ctx, in.Org)
			if err != nil {
				return ops.Credentials{}, err
			}
			out, err := ops.GetCredentials(ctx, b, o)
			out.Org = in.Org
			return out, err
		})
	add(s, "credentials_set", "credentials", "<mode>", "Set an org's credentials mode: mediated gives its container no credential store and no credential variable; stored, the default, gives it them again. Saved for the org; it applies at the org's next up or restart, which this doesn't do.",
		func(ctx context.Context, c *call, in credentialsSetArgs) (ops.Credentials, error) {
			b, o, err := c.at(ctx, in.Org)
			if err != nil {
				return ops.Credentials{}, err
			}
			if in.Mode != ops.CredentialsStored && in.Mode != ops.CredentialsMediated {
				return ops.Credentials{}, ops.Usage("mode %q: it is %s or %s", in.Mode, ops.CredentialsStored, ops.CredentialsMediated)
			}
			if err := b.Credentials(ctx, o, []string{in.Mode}); err != nil {
				return ops.Credentials{}, err
			}
			out, err := ops.GetCredentials(ctx, b, o)
			out.Org = in.Org
			return out, err
		})
}
