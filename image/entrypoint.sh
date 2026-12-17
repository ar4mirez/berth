#!/bin/bash
# Runs as root: firewall, identity, sshd/ttyd/tmux/remote-control; user-facing work runs as `node`.
set -euo pipefail
. /usr/local/lib/claude-env/root-path.sh   # before anything is looked up by name

ORG="${ORG:?ORG must be set}"
as_node() { runuser -u node -- env PATH="$BERTH_SESSION_PATH" "$@"; }
# A per-start default written as node in node's own folders. A session may have left a link at the
# name that node can't write through: warn and skip that default, never abort the start, and never
# write it as root instead.
node_default() {  # node_default <path> <command...>
  local path=$1; shift
  as_node "$@" || echo "entrypoint: WARNING could not write $path as node (a link there may point where node can't write); skipped it. The org's owner can remove the link." >&2
}

# --- node becomes the host user (HOST_UID/HOST_GID), before anything runs as node (#38) ---
. /usr/local/lib/claude-env/uid-remap.sh

mkdir -p /etc/claude-env
echo "$ORG" > /etc/claude-env/org

# --- Mediated credentials (berth org credentials <org> mediated; compose.mediated.yml) ---
# No credential store is mounted: the config folder is at /run/berth-config with its secrets folder
# covered, and /config links to it. The marker is for what runs without the container's environment.
if [ "${BERTH_CREDENTIALS:-}" = mediated ]; then
  [ -e /config ] || ln -s /run/berth-config /config
  : > /etc/claude-env/mediated
  chmod 644 /etc/claude-env/mediated
else
  rm -f /etc/claude-env/mediated
fi

# --- Secrets kept as files (#37): exported here, so every session below inherits them ---
. /usr/local/lib/claude-env/secrets-env.sh

# --- The package mirror (berth fw <org> mirror on): its address is the host's, in /config/mirror ----
# Copied where node can read it; mirror-env.sh points the package clients at it, for what starts
# below, and every shell and `docker exec` of berth's sources it too.
# cargo and gem are told in a file: cargo's in /, above every working directory and CARGO_HOME, so a
# project's own .cargo/config.toml wins. Both are the container's own, gone with mirror mode.
rm -f /etc/claude-env/gemrc /.cargo/config.toml
if [ -f /config/mirror ]; then
  install -m 644 /config/mirror /etc/claude-env/mirror
  mirror=$(head -n 1 /etc/claude-env/mirror)
  printf -- '---\n:sources:\n- %s/rubygems/\n' "$mirror" > /etc/claude-env/gemrc
  install -d -m 755 /.cargo
  printf '[source.crates-io]\nreplace-with = "berth-mirror"\n\n[source.berth-mirror]\nregistry = "sparse+%s/crates/index/"\n' \
    "$mirror" > /.cargo/config.toml
  chmod 644 /etc/claude-env/gemrc /.cargo/config.toml
else
  rm -f /etc/claude-env/mirror
fi
. /usr/local/lib/claude-env/mirror-env.sh

# --- Firewall (re-applied every 5 min so CDN IP changes and edits are picked up) ---
# 3 is "applied, but it had to skip something" (#104): the org still starts, and says so in its logs.
/usr/local/bin/init-firewall.sh apply || [ $? -eq 3 ]
( while sleep 300; do /usr/local/bin/init-firewall.sh apply >/dev/null || true; done ) &
# The egress proxy is what a session reaches the network through: when it stops, nothing gets out
# until it is back, so it is looked at every few seconds (and the status says when it isn't there).
( while sleep 5; do /usr/local/bin/init-firewall.sh proxy >/dev/null 2>&1 || true; done ) &

# --- Asks: what the firewall refuses is recorded for the org's owner to answer on the host -------
# Root's, in a directory only root writes, so the session asking can't write its own question. The
# blocks don't depend on it: with it down, refusals are only not recorded, and berth says so.
( while true; do
    /usr/local/bin/node /usr/local/bin/berth-asks record || true
    sleep 5
  done ) &

# --- Env snapshot for SSH sessions (they don't inherit container env) --------
: > /etc/claude-env/env
for v in ORG CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY GH_TOKEN CLAUDE_CONFIG_DIR \
         DISABLE_AUTOUPDATER LANG ANTHROPIC_MODEL REPO_POLICY BERTH_CREDENTIALS \
         HTTPS_PROXY https_proxy NO_PROXY no_proxy NODE_USE_ENV_PROXY ${CCENV_ENV_KEYS:-}; do   # + custom: berth env set <org>
  [ -n "${!v:-}" ] && printf '%s=%q\n' "$v" "${!v}" >> /etc/claude-env/env
done
chown root:node /etc/claude-env/env && chmod 640 /etc/claude-env/env

# --- Git identity (per org) --------------------------------------------------
# The git key is mounted at /opt/claude-secrets/ssh (root-only). Git's transport is the system-wide
# git-ssh-guard (see Dockerfile), which only connects for repos in /config/repos.txt.
# As node: /home/node is node's, and root would chown and chmod whatever a link left there points at.
node_default /home/node/.ssh install -d -m 700 /home/node/.ssh
# Supervised processes' state (berth-proc, #216): the container's own, gone with it. A container
# that starts again (its restart policy, a reboot) keeps its writable layer: none of it survives.
rm -rf /run/berth/procs
install -d -m 755 -o node -g node /run/berth
node_default /home/node/.gitconfig git config --global init.defaultBranch main
node_default /home/node/.gitconfig git config --global --replace-all safe.directory '*'
[ -z "${GIT_USER_NAME:-}" ]  || node_default /home/node/.gitconfig git config --global user.name  "$GIT_USER_NAME"
[ -z "${GIT_USER_EMAIL:-}" ] || node_default /home/node/.gitconfig git config --global user.email "$GIT_USER_EMAIL"
# github.com over HTTPS with gh's token when gh is signed in, else SSH with the org's key (#103).
# Re-checked every 30 seconds, so a sign-in or sign-out inside the container is picked up.
/usr/local/bin/git-transport apply || echo "git: WARNING could not choose a transport; github.com stays as it was" >&2
( while sleep 30; do /usr/local/bin/git-transport apply >/dev/null 2>&1 || true; done ) &

# --- Workspace sweep: only registered repos may live in /workspace ------------------
# REPO_POLICY=enforce moves anything else to /quarantine (orgs/<org>/quarantine on the host);
# warn only logs it; off disables. repo_sweep (repo-policy.sh) also leaves managed checkouts.
. /usr/local/lib/claude-env/repo-policy.sh
if [ "${REPO_POLICY:-enforce}" != off ]; then
  ( while true; do repo_sweep || true; sleep 30; done ) &
fi

# --- Claude Code defaults (model + permissions are enforced by managed settings) ---
CFG=/home/node/.claude
# A bind mount shared through virtiofs (Apple's container, #95) refuses a chown of the mount itself.
# Its files are the host user's whoever writes them, so node can use them anyway.
if ! chown -R node:node "$CFG" 2>/dev/null; then
  [ "$(awk -v m="$CFG" '$2 == m { print $3 }' /proc/mounts)" = virtiofs ] || { echo "entrypoint: can't make $CFG node's" >&2; exit 1; }
fi
# Written as node: the folder is node's, and root would write through a link left at these names.
# shellcheck disable=SC2016  # the inner shell expands these
node_default "$CFG/settings.json" sh -c '[ -f "$1" ] || echo "{ \"includeCoAuthoredBy\": true }" > "$1"' sh "$CFG/settings.json"
# shellcheck disable=SC2016  # the inner shell expands these
node_default "$CFG/.claude.json" sh -ec '
  [ -f "$1" ] || echo "{}" > "$1"
  tmp=$(mktemp)
  jq "$2" "$1" > "$tmp" && cat "$tmp" > "$1" && rm -f "$tmp" || :' sh "$CFG/.claude.json" \
  '.hasCompletedOnboarding = true
    | .bypassPermissionsModeAccepted = true
    | .remoteDialogSeen = true
    | .projects["/workspace"].hasTrustDialogAccepted = true'

# berth attaches the mirror to this network right after the container starts: what installs at a
# start (the setup script, the pinned tools) waits for it, a while.
if [ -s /etc/claude-env/mirror ]; then
  mirror=$(head -n 1 /etc/claude-env/mirror)
  for _ in $(seq 1 30); do
    ! curl --noproxy '*' -fsS --max-time 2 "$mirror/healthz" >/dev/null 2>&1 || break
    sleep 1
  done
  curl --noproxy '*' -fsS --max-time 2 "$mirror/healthz" >/dev/null 2>&1 \
    || echo "mirror: WARNING $mirror doesn't answer: package installs fail until it does" >&2
fi

# --- Profile setup (berth org create --profile): as node, at every start, before any session opens ---
# Its output goes to /run/berth-setup.log. A failure or a timeout is logged; the container still starts.
# Root copies it first: node may not be able to read /config (another owner, a 0700 dir).
if [ -s /config/setup.sh ]; then
  install -m 644 /config/setup.sh /run/berth-setup.sh
  if ( cd /home/node && as_node timeout 300 bash /run/berth-setup.sh ) > /run/berth-setup.log 2>&1; then
    echo "setup: done"
  else
    echo "setup: failed (exit $?), see /run/berth-setup.log" >&2
  fi
fi

# --- Pinned tools (berth tool, #216): as node, at every start, with mise's checks on ---
# Root copies the list first, as for setup.sh. berth waits for /run/berth/tools.status at an up or
# restart and fails it when one didn't install; the container's other services don't wait. It runs
# without a list too: it then removes the mise config it owns, so a pin removed is gone, and
# writes no status.
rm -f /run/berth/tools.status /run/berth/tools.txt
[ ! -s /config/tools.txt ] || install -m 644 /config/tools.txt /run/berth/tools.txt
# Its log is opened as node too: /run/berth is node's, and root would write through a link left there.
( cd /home/node && as_node sh -c 'BERTH_TOOLS_LIST=/run/berth/tools.txt exec /usr/local/bin/berth-tools > /run/berth/tools.log 2>&1' ) &

# --- sshd ---------------------------------------------------------------------
mkdir -p /etc/ssh/keys
[ -f /etc/ssh/keys/ssh_host_ed25519_key ] || ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/keys/ssh_host_ed25519_key
[ -f /etc/ssh/keys/ssh_host_rsa_key ]     || ssh-keygen -q -t rsa -b 4096 -N '' -f /etc/ssh/keys/ssh_host_rsa_key
chmod 600 /etc/ssh/keys/*_key
if [ -f /config/authorized_keys ]; then
  install -o root -g root -m 644 /config/authorized_keys /etc/ssh/authorized_keys/node
else
  echo "sshd: WARNING no authorized_keys mounted; SSH login disabled" >&2
fi

# --- tmux watchdog: the shared session every terminal attaches to ------------
( while true; do
    as_node tmux has-session -t main 2>/dev/null \
      || as_node tmux new-session -d -s main -c /workspace -n claude
    sleep 10
  done ) &

# --- ttyd (browser terminal); password comes from a secrets file, never env/logs ---
# With mediated credentials there is no password, so no browser terminal.
[ "${BERTH_CREDENTIALS:-}" = mediated ] || ( while true; do
    if [ -s /config/secrets/ttyd_credential ]; then
      as_node ttyd -W -d 3 -p 7681 -c "$(cat /config/secrets/ttyd_credential)" -t titleFixed="claude:$ORG" \
        tmux new-session -A -s main -c /workspace >/dev/null 2>&1 || true
    fi
    sleep 3
  done ) &

# --- Remote Control service: new sessions are started from claude.ai/code -------
# Needs a full-scope login (`berth account login`); the inference-only token can't do it. With mediated
# credentials there is no login.
RC_LOG="$CFG/remote-control.log"
if [ "${REMOTE_CONTROL:-1}" = "1" ] && [ "${BERTH_CREDENTIALS:-}" != mediated ]; then
  # Its own script, not a subshell of this one: it must outlive any command that fails (#7).
  CFG="$CFG" RC_LOG="$RC_LOG" /usr/local/bin/rc-supervisor.sh &
fi

echo "claude-env[$ORG]: ready"
exec /usr/sbin/sshd -D -e
