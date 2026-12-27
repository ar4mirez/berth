package mcpsrv

import (
	"context"

	"github.com/ar4mirez/berth/internal/app"
	"github.com/ar4mirez/berth/internal/ops"
)

// Held narrowings: for one run, an org's container reaches only some of what its allowlist has. They
// have no command of their own: the owner's is `fw narrow`, and `fw unnarrow` lifts these too.

type egressHoldArgs struct {
	Org    string   `json:"org" jsonschema:"the org, as in acme, or acme@box1 for one on a registered host"`
	Holder string   `json:"holder" jsonschema:"who holds it: a name for the run, as in run-1a2b3c. Letters, digits, dot, underscore and dash, starting with a letter or digit, up to 64. It is shown to anyone who may read, so it is no secret"`
	Hosts  []string `json:"hosts" jsonschema:"all the container may reach: domains (each covers every name under it), IPv4 addresses or ranges, @presets, or @provider for the org's model provider. Each must be allowed by the org's allowlist already. Empty: nothing"`
}

func (a egressHoldArgs) auditArgs() map[string]any {
	return map[string]any{"org": a.Org, "holder": a.Holder, "hosts": a.Hosts}
}

type egressLiftArgs struct {
	Org    string `json:"org" jsonschema:"the org, as in acme, or acme@box1 for one on a registered host"`
	Holder string `json:"holder" jsonschema:"who holds the narrowing"`
}

func (a egressLiftArgs) auditArgs() map[string]any {
	return map[string]any{"org": a.Org, "holder": a.Holder}
}

func init() {
	// They are for what runs an agent in an org, never for the agent: it could lift its own.
	noMCP["egress_hold"], noMCP["egress_lift"] = true, true
}

func (s *server) egressTools() {
	addQuery(s, "egress_show", "What an org's container can reach now: the hosts, and the narrowing in force with its holder, if there is one.",
		func(ctx context.Context, c *call, in orgArg) (ops.Egress, error) {
			b, o, err := c.at(ctx, in.Org)
			if err != nil {
				return ops.Egress{}, err
			}
			out, err := ops.GetEgress(ctx, b, o)
			out.Org = in.Org
			return out, err
		})
	addWrite(s, "egress_hold", "Narrow a running org's egress for one run, until its holder lifts it: the container reaches only these hosts, each of which the org's allowlist must have already. It replaces the narrowing held before, if any. Connections to anywhere else are cut, and it answers once the firewall enforces it. It outlives a restart of the container. A host taken off the allowlist later drops out of it; one added later doesn't join it.",
		func(ctx context.Context, c *call, in egressHoldArgs) (ops.Egress, error) {
			if in.Hosts == nil {
				return ops.Egress{}, ops.Usage("hosts is required: [] for no host at all")
			}
			return c.egress(ctx, in.Org, func(b *app.App, o string) error { return b.HoldEgress(ctx, o, in.Holder, in.Hosts) })
		})
	addWrite(s, "egress_lift", "Lift an org's egress narrowing, if this holder holds it: the org's allowlist applies again. Otherwise nothing changes.",
		func(ctx context.Context, c *call, in egressLiftArgs) (ops.Egress, error) {
			return c.egress(ctx, in.Org, func(b *app.App, o string) error { return b.LiftEgress(ctx, o, in.Holder) })
		})
}

func (c *call) egress(ctx context.Context, org string, change func(b *app.App, o string) error) (ops.Egress, error) {
	b, o, err := c.at(ctx, org)
	if err != nil {
		return ops.Egress{}, err
	}
	if err := change(b, o); err != nil {
		return ops.Egress{}, err
	}
	out, err := ops.GetEgress(ctx, b, o)
	out.Org = org
	return out, err
}
