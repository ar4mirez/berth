package contract

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/ar4mirez/berth"
)

func shipped(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(berth.Assets, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestImageAndComposeAgree checks every contract value against image/ and compose.yml as berth
// ships them (the embedded copy, which is also what legacy runs through legacy/image).
func TestImageAndComposeAgree(t *testing.T) {
	compose := shipped(t, "compose.yml")
	entrypoint := shipped(t, "image/entrypoint.sh")
	dockerfile := shipped(t, "image/Dockerfile")
	firewall := shipped(t, "image/init-firewall.sh")
	policy := shipped(t, "image/repo-policy.sh")
	guard := shipped(t, "image/repo-guard.js")
	secretsEnv := shipped(t, "image/secrets-env.sh")

	checks := []struct {
		what, in, want string
	}{
		{"container name", compose, "container_name: " + Container("${ORG}")},
		{"org.env is the container's env", compose, "env_file: ${ORG_DIR}/org.env"},
		{"workspace mount", compose, "${ORG_DIR}/workspace:" + Workspace + "\n"},
		{"claude dir mount", compose, "${ORG_DIR}/claude:" + ClaudeDir + "\n"},
		{"config mount, read-only", compose, "${ORG_DIR}/config:" + Config + ":ro"},
		{"ssh port", compose, "${SSH_PORT}:" + SSHPortInside + `"`},
		{"ttyd port", compose, "${TTYD_PORT}:" + TTYDPortInside + `"`},
		{"CLAUDE_CONFIG_DIR", dockerfile, "CLAUDE_CONFIG_DIR=" + ClaudeDir},
		{"repos.txt (repo-policy.sh)", policy, `REPOS_FILE="${REPOS_FILE:-` + ReposFile + `}"`},
		{"repos.txt (repo-guard.js)", guard, "const REPOS = '" + ReposFile + "';"},
		{"checkouts.txt (repo-policy.sh)", policy, "CHECKOUTS_FILE=" + CheckoutsFile + "\n"},
		{"checkouts.txt (repo-guard.js)", guard, "const CHECKOUTS = '" + CheckoutsFile + "';"},
		{"firewall.txt", firewall, "CONF=" + FirewallFile + "\n"},
		{"firewall status", firewall, "STATUS=" + FirewallStatus + "\n"},
		{"firewall narrow list", firewall, "NARROW=" + FirewallNarrow + " "},
		{"firewall narrow list: its directory", dockerfile, "install -d -m 755 -o root -g root " + path.Dir(FirewallNarrow) + "\n"},
		{"firewall presets subcommand, apply the default", firewall, `if [ "${1:-apply}" = "presets" ]; then`},
		{"git transport: shipped on PATH", dockerfile, "COPY git-ssh-guard git-remote-berth " + GitTransport + " " + SecretDrop + " /usr/local/bin/"},
		{"secret drop: what env accept calls", shipped(t, "image/"+SecretDrop), "  --list)\n"},
		{"secret drop: what env accept reads", shipped(t, "image/"+SecretDrop), "  --show)\n"},
		{"secret drop: off-limits to Claude", guard, "'/home/node/.config/berth-drop'"},
		{"git transport: chosen at start", entrypoint, "/usr/local/bin/" + GitTransport + " apply || "},
		{"git transport: show, apply the default", shipped(t, "image/"+GitTransport), `if [ "${1:-apply}" = show ]; then`},
		{"authorized_keys", entrypoint, "install -o root -g root -m 644 " + AuthorizedKeys + " "},
		{"ttyd credential", entrypoint, `-c "$(cat ` + TTYDCredential + `)"`},
		{"tmux session (created)", entrypoint, "tmux new-session -d -s " + TmuxSession + " "},
		{"tmux session (ttyd joins it)", entrypoint, "tmux new-session -A -s " + TmuxSession + " "},
		{"Remote Control log", entrypoint, `RC_LOG="$CFG/` + strings.TrimPrefix(RemoteControlLog, ClaudeDir+"/") + `"`},
		{"Remote Control log dir", entrypoint, "CFG=" + ClaudeDir + "\n"},
		{"custom env vars snapshot for SSH", entrypoint, "${" + EnvKeys + ":-}"},
		{"secrets as files: the dir", secretsEnv, "for _f in " + SecretsEnv + "/*; do"},
		{"secrets as files: loaded before the snapshot", entrypoint, ". /usr/local/lib/claude-env/secrets-env.sh\n"},
		{"secrets as files: shipped", dockerfile, "secrets-env.sh uid-remap.sh /usr/local/lib/claude-env/"},
		{"runtime UID remap: compose passes the host user", compose, "HOST_UID: ${HOST_UID:-}\n      HOST_GID: ${HOST_GID:-}\n"},
		{"profile setup script, copied", entrypoint, "install -m 644 " + SetupScript + " /run/berth-setup.sh\n"},
		{"profile setup script, as node", entrypoint, "as_node timeout 300 bash /run/berth-setup.sh ) > " + SetupLog + " 2>&1"},
		{"firewall provider line", firewall, `"provider "*)`},
		{"Remote Control supervisor: its own script", entrypoint, `CFG="$CFG" RC_LOG="$RC_LOG" /usr/local/bin/rc-supervisor.sh &`},
		{"Remote Control supervisor: shipped", dockerfile, "COPY init-firewall.sh entrypoint.sh rc-supervisor.sh /usr/local/bin/"},
		{"Remote Control supervisor: the retry file", shipped(t, "image/rc-supervisor.sh"), `RETRY="${RC_RETRY:-` + RemoteRetry + "}\"\n"},
		{"Remote Control supervisor: the process restart stops", shipped(t, "image/rc-supervisor.sh"), `PROC="^$CLAUDE remote-control"`},
		{"Remote Control supervisor: the log line restart waits for", shipped(t, "image/rc-supervisor.sh"), `log "` + RemoteControlStarting + `"`},
		{"Remote Control supervisor: the blocked line", shipped(t, "image/rc-supervisor.sh"), `log "` + RemoteControlBlocked + `, retrying in 1h"`},
		{"mirror mode: the firewall reads the host's file", firewall, "MIRROR_CONF=" + MirrorFile + "\n"},
		{"mirror mode: the mirror's name on the allowlist", firewall, "MIRROR_NAME=" + MirrorName + "\n"},
		{"mirror mode: the entrypoint copies the host's file", entrypoint, "install -m 644 " + MirrorFile + " /etc/claude-env/mirror\n"},
		{"mirror mode: the variables, for what starts", entrypoint, ". " + MirrorEnvScript + "\n"},
		{"mirror mode: the variables, for shells", shipped(t, "image/bashrc.sh"), ". " + MirrorEnvScript + "; fi\n"},
		{"mirror mode: the variables' script is shipped", dockerfile, "mirror-env.sh secrets-env.sh uid-remap.sh /usr/local/lib/claude-env/"},
		{"runtime UID remap: first in the entrypoint", entrypoint, ". /usr/local/lib/claude-env/uid-remap.sh\n"},
	}
	for _, c := range checks {
		if !strings.Contains(c.in, c.want) {
			t.Errorf("%s: the image no longer has %q", c.what, c.want)
		}
	}
	// The init-firewall.sh berth runs must be the one on the image's PATH.
	if !regexp.MustCompile(`(?m)^COPY .*\b` + regexp.QuoteMeta(FirewallScript) + `\b.* /usr/local/bin/`).MatchString(dockerfile) {
		t.Errorf("Dockerfile doesn't put %s in /usr/local/bin", FirewallScript)
	}
}
