// Package berth holds the files berth ships with: the container image's build context (image/) and
// the per-org compose.yml, with compose.mediated.yml for orgs whose credentials are mediated. internal/assets writes them out to the state root.
package berth

import "embed"

// Assets is image/ (every file, dotfiles included), compose.yml and compose.mediated.yml, as in
// this checkout.
//
//go:embed compose.yml compose.mediated.yml all:image
//go:embed egress/Dockerfile go.mod go.sum cmd/berth-egress/*.go internal/mirror/*.go
var Assets embed.FS

// Docs is berth's documentation and PARITY.md, as in this checkout: `berth mcp` serves them to
// agents as reference (#61). The generated command reference and the PRDs are left out.
//
//go:embed PARITY.md docs/*.md docs/guides/*.md
var Docs embed.FS
