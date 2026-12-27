// Package contract is what the host tool and the container image must agree on: where things are
// mounted, the files the container reads from /config, what it writes for the host to read, the
// tmux session, and the env vars it takes from org.env. berth's commands use these constants, and
// contract_test.go checks each against image/ and compose.yml as shipped, so a change on one side
// fails until the other matches. These are wire contracts: they keep ccenv's names (plan).
package contract

// Container is the name of an org's container (compose.yml: container_name: claude-${ORG}).
func Container(org string) string { return "claude-" + org }

// Mounts in the container (compose.yml volumes).
const (
	Workspace = "/workspace"         // ${ORG_DIR}/workspace
	ClaudeDir = "/home/node/.claude" // ${ORG_DIR}/claude, and CLAUDE_CONFIG_DIR (Dockerfile)
	Config    = "/config"            // ${ORG_DIR}/config, read-only
	// MediatedConfig is where ${ORG_DIR}/config is instead for an org whose credentials are
	// mediated (compose.mediated.yml), read-only, its secrets folder covered by an empty folder
	// (MediatedSecrets). The entrypoint links Config to it.
	MediatedConfig  = "/run/berth-config"
	MediatedSecrets = MediatedConfig + "/secrets"
)

// Files the container reads from /config (the host writes them under <org>/config/).
const (
	ReposFile      = Config + "/repos.txt"               // repo-policy.sh, repo-guard.js, the git guard
	CheckoutsFile  = Config + "/checkouts.txt"           // repo-policy.sh (the sweep), repo-guard.js
	FirewallFile   = Config + "/firewall.txt"            // init-firewall.sh
	AuthorizedKeys = Config + "/authorized_keys"         // entrypoint.sh, installed for sshd
	TTYDCredential = Config + "/secrets/ttyd_credential" // entrypoint.sh, ttyd -c
	// SecretsEnv holds one file per secret or custom variable (#37): secrets-env.sh exports them at
	// start, and berth's exec loader for `claude`/`run` reads them.
	SecretsEnv = Config + "/secrets/env"
	// MirrorFile is there for an org in mirror mode, and holds the mirror's address (MirrorURL):
	// init-firewall.sh takes the registries the mirror serves off the allowlist, and entrypoint.sh
	// points the package clients at it.
	MirrorFile = Config + "/mirror"
	// What the owner answered to what the firewall refused (`berth fw <org> answer`), and what was
	// asked to be allowed by someone who may not allow it. All are the host's to write.
	FirewallOnce     = Config + "/firewall.once"     // "<expiry> <entry>": init-firewall.sh, berth-asks
	FirewallDeny     = Config + "/firewall.deny"     // one entry per line, never asked again: berth-asks
	FirewallRequests = Config + "/firewall.requests" // "<time> <entry>": berth-asks
	// FirewallHeld is a narrowing held through the API (PUT /v1/orgs/{org}/egress/{holder}), which the
	// host writes: FirewallHeldHeader, "holder <name>", "provider <name> [region]", then its entries.
	FirewallHeld = Config + "/firewall.held"
	// SetupScript is a profile's setup (berth init --profile): entrypoint.sh runs it as node at start.
	SetupScript = Config + "/setup.sh"
)

// A held narrowing's file, and what `init-firewall.sh egress` prints first: an image that doesn't
// can't hold one.
const (
	FirewallHeldHeader = "# berth held narrowing v1"
	EgressHeader       = "berth-egress v1"
	EgressHolder       = `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` // a holder's name, as both sides check it
)

// The package mirror (docs/guides/mirror.md): one container per engine host, attached to the
// network of each org in mirror mode.
const (
	MirrorContainer = "berth-mirror"
	MirrorVolume    = "berth-mirror-cache"
	MirrorName      = "mirror.berth.internal" // its name on an org's network
	MirrorPort      = "8080"
	MirrorURL       = "http://" + MirrorName + ":" + MirrorPort
	MirrorVar       = "BERTH_MIRROR" // org.env: "on" for mirror mode
)

// What the container writes for the host to read.
const (
	FirewallStatus   = "/run/firewall.status"            // init-firewall.sh; `fw show`'s live line
	FirewallNarrow   = "/var/lib/berth-firewall/narrow"  // init-firewall.sh: the narrow list in force; `fw show`
	RemoteControlLog = ClaudeDir + "/remote-control.log" // entrypoint.sh (RC_LOG); `remote`, `ls`, `login`
	Credentials      = ClaudeDir + "/.credentials.json"  // Claude Code's full login ($CLAUDE_CONFIG_DIR)
	SetupLog         = "/run/berth-setup.log"            // entrypoint.sh: the setup script's output
	FirewallScript   = "init-firewall.sh"                // on PATH: `apply` (the default), `narrow`, `unnarrow`, `egress` and `presets`
	AsksFile         = "/run/berth-asks/asks.jsonl"      // berth-asks record: what the firewall refused
	AsksScript       = "berth-asks"                      // on PATH: the recorder, the agent's view and its hook
	SecretDrop       = "berth-secret-drop"               // on PATH: --list and --show KEY, for `env accept` (#10)
	RemoteRetry      = "/run/rc-retry"                   // rc-supervisor.sh: created to end its wait now (#7)
	// MirrorEnvScript points the package clients at the mirror (POSIX sh, sourced).
	MirrorEnvScript = "/usr/local/lib/claude-env/mirror-env.sh"
	GitTransport    = "git-transport"     // on PATH: `apply` (the default) and `show` (#103)
	TmuxSession     = "main"              // entrypoint.sh; attach and ttyd join it
	EnvKeys         = "CCENV_ENV_KEYS"    // org.env: custom vars the entrypoint snapshots for SSH
	CredentialsVar  = "BERTH_CREDENTIALS" //nolint:gosec // a variable's name: "mediated" or stored (org.env, compose.mediated.yml)
	SSHPortInside   = "2222"              // compose.yml: ${SSH_PORT}:2222
	TTYDPortInside  = "7681"              // compose.yml: ${TTYD_PORT}:7681
)

// Lines Claude Code itself writes to the Remote Control log, which the host greps for. They come
// from Claude Code, not from image/, so contract_test.go can't check them; the parity scenarios pin
// how they are matched.
const (
	RemoteControlBlocked  = "blocked by organization policy"
	RemoteControlCapacity = "Capacity"
	RemoteControlStarting = "starting remote-control" // rc-supervisor.sh logs it before each attempt
)

// Remote Control's own process and files, which belong to Claude Code (#187).
const (
	// RemoteControlProcess matches `claude remote-control` itself (pgrep/pkill -f), and not the
	// runuser that rc-supervisor.sh starts it with: a runuser that is killed returns before Claude
	// has exited, and the supervisor would start a second one beside it.
	RemoteControlProcess = "^claude remote-control"
	// BridgePointer is where `claude remote-control`, run in /workspace, records the environment and
	// session it serves (and its pid), and reuses them at its next start.
	BridgePointer = ClaudeDir + "/projects/-workspace/bridge-pointer.json"
)
