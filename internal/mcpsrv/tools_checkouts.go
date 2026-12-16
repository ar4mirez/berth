package mcpsrv

import (
	"context"
	"errors"

	"github.com/ar4mirez/berth/internal/ops"
)

// Managed checkouts (internal/repopolicy/checkouts.go): folders an orchestrator makes in an org's
// /workspace, allowed by a name prefix bound to one registered repo and one relay. Only the host
// writes the list; the container reads it, so a change applies with no restart.

type checkoutSetArgs struct {
	Org       string `json:"org" jsonschema:"the org, as in acme, or acme@box1 for one on a registered host"`
	Prefix    string `json:"prefix" jsonschema:"what the folders' names under /workspace start with, ending in '-' (as in runner-1a2b3c-)"`
	Repo      string `json:"repo" jsonschema:"the repo the folders are checkouts of, already registered for the org: owner/repo, or a git URL"`
	Relay     string `json:"relay" jsonschema:"the relay program's absolute path in the container, which the orchestrator makes the checkouts' origin with: ext::<relay> git-relay <socket_dir>/<socket> %S"`
	SocketDir string `json:"socket_dir" jsonschema:"the directory of the relay's sockets in the container, in one of the org's socket mounts under /run/berth-mounts/"`
}

func (a checkoutSetArgs) auditArgs() map[string]any {
	return map[string]any{"org": a.Org, "prefix": a.Prefix, "repo": a.Repo, "relay": a.Relay, "socket_dir": a.SocketDir}
}

type checkoutRemoveArgs struct {
	Org    string `json:"org" jsonschema:"the org, as in acme, or acme@box1 for one on a registered host"`
	Prefix string `json:"prefix" jsonschema:"the prefix, as checkouts_list shows it"`
}

func (a checkoutRemoveArgs) auditArgs() map[string]any {
	return map[string]any{"org": a.Org, "prefix": a.Prefix}
}

func (s *server) checkoutTools() {
	add(s, "checkouts_list", "repo", "checkouts/ls", "An org's managed checkouts: each folder-name prefix under /workspace, the registered repo it is bound to, and its relay.",
		func(ctx context.Context, c *call, in orgArg) (ops.Checkouts, error) {
			b, o, err := c.at(ctx, in.Org)
			if err != nil {
				return ops.Checkouts{}, err
			}
			out, err := ops.GetCheckouts(b, o)
			out.Org = in.Org
			return out, err
		})
	add(s, "checkout_set", "repo", "checkouts/add", "Allow an orchestrator's folders in an org's /workspace: those whose names start with prefix are checkouts of one registered repo, which the orchestrator serves through its relay. Applied by a running org within 30s; nothing restarts.",
		func(ctx context.Context, c *call, in checkoutSetArgs) (ops.CheckoutDoc, error) {
			b, o, err := c.at(ctx, in.Org)
			if err != nil {
				return ops.CheckoutDoc{}, err
			}
			for what, v := range map[string]string{"prefix": in.Prefix, "repo": in.Repo, "relay": in.Relay, "socket_dir": in.SocketDir} {
				if v == "" {
					return ops.CheckoutDoc{}, errors.New(what + " is required")
				}
				if err := flagLike(what, v); err != nil {
					return ops.CheckoutDoc{}, err
				}
			}
			if err := b.Repo(ctx, "checkouts", o, []string{"add", in.Prefix, in.Repo, in.Relay, in.SocketDir}); err != nil {
				return ops.CheckoutDoc{}, err
			}
			list, err := ops.GetCheckouts(b, o)
			for _, x := range list.Checkouts {
				if x.Prefix == in.Prefix {
					return ops.CheckoutDoc{Schema: "berth.checkout/v1", Org: in.Org, Prefix: x.Prefix, Repo: x.Repo, Relay: x.Relay, SocketDir: x.SocketDir}, err
				}
			}
			return ops.CheckoutDoc{}, err
		})
	add(s, "checkout_remove", "repo", "checkouts/rm", "Remove one of an org's managed checkouts. Its folders are no longer allowed: a running org's workspace sweep moves them to quarantine within 30s.",
		func(ctx context.Context, c *call, in checkoutRemoveArgs) (ops.Checkouts, error) {
			b, o, err := c.at(ctx, in.Org)
			if err != nil {
				return ops.Checkouts{}, err
			}
			if in.Prefix == "" {
				return ops.Checkouts{}, errors.New("prefix is required")
			}
			if err := flagLike("prefix", in.Prefix); err != nil {
				return ops.Checkouts{}, err
			}
			if err := b.Repo(ctx, "checkouts", o, []string{"rm", in.Prefix}); err != nil {
				return ops.Checkouts{}, err
			}
			out, err := ops.GetCheckouts(b, o)
			out.Org = in.Org
			return out, err
		})
}
