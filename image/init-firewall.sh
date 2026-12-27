#!/bin/bash
# Default-deny egress firewall driven by /config/firewall.txt (live-editable via `berth fw`).
#   init-firewall.sh apply               (re)build the allowlist and rules; safe to run anytime
#   init-firewall.sh narrow <entry>...   replace the allowlist with these, and apply (below)
#   init-firewall.sh unnarrow            clear the narrow list, and apply firewall.txt again
#   init-firewall.sh egress [<entry>...] what is in force, and which of these entries the allowlist
#                                        doesn't hold (below); changes nothing
#   init-firewall.sh presets             list available @presets
#   init-firewall.sh proxy               (entrypoint.sh) start the egress proxy if it isn't running
# File format: one entry per line. `mode on|off`, a domain (or `*.domain`), an IPv4 address or range,
# or `@preset`. An entry that is none of these is skipped with a warning, and the rest still applies
# (#104). For an org in mirror mode (/config/mirror, which the host writes: docs/guides/mirror.md),
# the registries berth's package mirror serves are off berth's own lists, and the mirror is on them;
# what firewall.txt names itself stays. Exit codes: 0 applied; 3 applied, but something was skipped, DNS allowlisting is down, or
# DNS doesn't answer (#98); anything else, not applied.
#
# What the owner answered "once" (`berth fw <org> answer`) is in /config/firewall.once, one
# "<expiry, unix time> <entry>" per line (an entry, or "mode off"): it holds as firewall.txt does
# until it expires, and the next apply after that (the 5-minute refresh at the latest) drops it and
# cuts the connections it let through. What is refused is recorded for the owner to be asked about
# (berth-asks): the refused lookups, and here the addresses refused to a connection made by address.
#
# What a session reaches goes through the egress proxy (berth-egress-proxy, docs/guides/firewall.md):
# node's own connections are refused except to the addresses the owner listed by address and to the
# package mirror. The proxy (its own user, berth-proxy) may reach what the allowlist's names resolve
# to, and root (the git guard's SSH) only GitHub's ranges, on tcp/22 and tcp/443, and a listed
# gitlab.com's or bitbucket.org's addresses on tcp/22. The proxy decides from
# /run/berth-egress.policy, which this writes from the same lists as the rules: the allowlist, what
# was allowed once (with its expiry), the narrow list and what the owner denied. It is started here,
# kept up by `init-firewall.sh proxy` (entrypoint.sh, every few seconds), and when it isn't
# running nothing gets out: the status says `egress proxy down`.
#
# A narrow list (`berth fw <org> narrow`) stands in for firewall.txt until it is cleared: what is
# allowed is the list's entries, nothing else, not even GitHub, npm or the model provider, whatever
# firewall.txt says (`mode off` included). An `@provider` entry allows the model provider's hosts: the
# provider firewall.txt named when the list was set. Connections the container already has to anywhere else stop working at once. The
# list is root's, in the container's own layer: it outlives the 5-minute refresh, a restart of the
# container and whoever set it, and is gone when the container is recreated. A list that can't be
# read, or has a line that can't be used, allows nothing at all.
#
# A narrowing held through berth's API (PUT /v1/orgs/<org>/egress/<holder>) is enforced the same way,
# from /config/firewall.held, which the host writes: it is there again when the container is recreated.
# Unlike the owner's narrow list it can only take away. At every apply its entries are held against
# what is allowed without it (firewall.txt, GitHub, npm and the model provider, or the owner's narrow
# list while there is one; not what was allowed once), and a host that isn't there any more, or that
# the owner denied, is dropped. It holds with `mode off` too. One that can't be read allows nothing.
set -euo pipefail
[ "$EUID" != 0 ] || . /usr/local/lib/claude-env/root-path.sh
set -f   # entries are split on spaces and may hold a `*`: never expand them against the filesystem

CONF=/config/firewall.txt
STATUS=/run/firewall.status
NARROW=/var/lib/berth-firewall/narrow      # not under /run: some engines make that a tmpfs
NARROW_HEADER="# berth fw narrow v1"       # its first line; "provider <name> [region]" is the second
NARROW_BUILT=/run/berth-firewall.built     # the hosts the "allowed-narrow" set was built from
HELD_CONF=/config/firewall.held            # a narrowing held through the API; the host's to write
HELD_HEADER="# berth held narrowing v1"    # its first line; then "holder <name>" and "provider <name> [region]"
HELD_IN_FORCE=/run/berth-firewall.held     # that file as the rules in force have it, then "dropped <host>" lines
HOLDER_RE='^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'
DENY_CONF=/config/firewall.deny            # what the owner said no to
ONCE_CONF=/config/firewall.once            # what the owner allowed for a while
ONCE_ACTIVE=/run/berth-firewall.once       # the once entries in force at the last apply
ONCE_MARKED=/run/berth-firewall.marked     # there once a "mode off" answered once has marked connections
ONCE_MARK=0x62                             # their mark
EFFECTIVE=/run/berth-firewall.effective    # what is in force, for berth-asks
GITHUB_RANGES=/run/berth-github.ranges     # GitHub's published ranges, as last fetched
PROXY_USER=berth-proxy                     # the egress proxy's user (Dockerfile): the rules tell it from node by uid
PROXY_POLICY=/run/berth-egress.policy      # what it allows, written below; root's, so a session can't change it
PROXY_PIDFILE=/run/berth-egress.pid
PROXY_LISTEN=127.0.0.1:3128                # where sessions are told to go (HTTPS_PROXY, the Dockerfile)
STATUS_PARTS=/run/berth-firewall.status.parts   # the status, without the proxy's part of it
DNS_LOG=/var/log/berth                     # root's alone: what dnsmasq refused, and the proxy's own output

# Always allowed: GitHub, npm, and the model provider's endpoints (Anthropic's unless the file has a
# `provider` line, which `berth org create --profile` writes). A name must be listed to resolve, so
# GitHub is here by name as well as by its address ranges, fetched below.
BASE="registry.npmjs.org
github.com githubusercontent.com
api.github.com raw.githubusercontent.com objects.githubusercontent.com codeload.github.com uploads.github.com"
# sentry.io and statsig.com are not here: they take writes from anyone, with no account, and Claude
# Code's error reporting is off in the image instead (managed-settings.json). GitHub and npm still
# take writes from anyone who has an account of their own.
ANTHROPIC="api.anthropic.com console.anthropic.com statsig.anthropic.com mcp-proxy.anthropic.com
claude.ai claude.com platform.claude.com downloads.claude.ai frame.claudeusercontent.com"
# provider_hosts <name> [region]: a provider's endpoints; fails for an unknown name or missing region.
provider_hosts() {
  local r="${2:-}"
  case "$1" in
    anthropic)  echo "$ANTHROPIC" ;;
    bedrock)    [ -n "$r" ] || return 1
                echo "bedrock-runtime.$r.amazonaws.com bedrock.$r.amazonaws.com sts.$r.amazonaws.com sts.amazonaws.com" ;;
    vertex)     [ -n "$r" ] || return 1
                echo "$r-aiplatform.googleapis.com aiplatform.googleapis.com oauth2.googleapis.com www.googleapis.com" ;;
    openrouter) echo "openrouter.ai" ;;
    *) return 1 ;;
  esac
}

declare -A PRESETS=(
  [mise]="mise.jdx.dev mise-versions.jdx.dev tuf-repo-cdn.sigstore.dev rekor.sigstore.dev fulcio.sigstore.dev github.com release-assets.githubusercontent.com objects.githubusercontent.com dl.google.com go.dev static.rust-lang.org sh.rustup.rs nodejs.org cache.ruby-lang.org www.python.org astral.sh"
  [ruby]="rubygems.org index.rubygems.org"
  [python]="pypi.org files.pythonhosted.org"
  [node]="registry.npmjs.org registry.yarnpkg.com nodejs.org"
  [go]="proxy.golang.org sum.golang.org storage.googleapis.com go.dev"
  [rust]="crates.io index.crates.io static.crates.io static.rust-lang.org"
  [docker]="registry-1.docker.io auth.docker.io production.cloudflare.docker.com ghcr.io pkg-containers.githubusercontent.com"
  [gitlab]="gitlab.com registry.gitlab.com"
  [bitbucket]="bitbucket.org api.bitbucket.org"
  [aws]="sts.amazonaws.com s3.amazonaws.com"
  [gcp]="oauth2.googleapis.com www.googleapis.com storage.googleapis.com"
  [azure]="login.microsoftonline.com management.azure.com"
  [debian]="deb.debian.org security.debian.org"
)

# --- Mirror mode ---------------------------------------------------------------------------------
# /config/mirror is there when the container was made in mirror mode. Its name resolves on the org's
# network only, where berth attaches it.
MIRROR_CONF=/config/mirror
MIRROR_NAME=mirror.berth.internal
mirrored=""
if [ -e "$MIRROR_CONF" ]; then
  mirrored=1
  BASE="${BASE/registry.npmjs.org/$MIRROR_NAME}"
  PRESETS[node]="$MIRROR_NAME"
  PRESETS[python]="$MIRROR_NAME"
  PRESETS[go]="go.dev $MIRROR_NAME"
  PRESETS[ruby]="$MIRROR_NAME"
  PRESETS[rust]="$MIRROR_NAME"
  # @mise keeps what is still reached directly: what mise downloads from these comes through the
  # mirror (mirror-env.sh).
  mise=""
  for h in ${PRESETS[mise]}; do
    case "$h" in
      mise-versions.jdx.dev|tuf-repo-cdn.sigstore.dev|dl.google.com|static.rust-lang.org|sh.rustup.rs|nodejs.org) ;;
      *) mise="$mise $h" ;;
    esac
  done
  PRESETS[mise]="${mise# } $MIRROR_NAME"
  unset mise h
fi

if [ "${1:-apply}" = "presets" ]; then
  for k in $(printf '%s\n' "${!PRESETS[@]}" | sort); do printf '@%-10s %s\n' "$k" "${PRESETS[$k]}"; done
  exit 0
fi

# An entry is an IPv4 address or range, or a name dnsmasq can match: a hostname, optionally with a
# leading `*.`. Anything else is skipped: one name dnsmasq refuses would cost the container its
# resolver (#104). `berth fw allow` applies the same rule before it writes the file.
IP_RE='^[0-9]+(\.[0-9]+){3}(/[0-9]+)?$'
LABEL='[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?'
NAME_RE="^(\\*\\.)?$LABEL(\\.$LABEL)*\$"
# narrow_entry <entry>: whether a narrow list may hold it: the same forms, @provider, and only a
# preset this image has.
narrow_entry() {
  case "$1" in
    @provider) ;;
    @?*) [ -n "${PRESETS[${1#@}]:-}" ] ;;
    *) [[ "$1" =~ $IP_RE || "$1" =~ $NAME_RE ]] ;;
  esac
}
# --- The egress proxy -------------------------------------------------------------------------------
# proc_ours: whether /proc is this pid namespace's own. It isn't in a container nested in another
# (rootless Podman in a container): /proc then lists the outer one's processes, under other pids,
# and says nothing about a pid of ours.
proc_ours() { local p; read -r p _ < /proc/self/stat 2>/dev/null && [ "$p" = "$BASHPID" ]; }
# proxy_pid: the running proxy's pid, or nothing. A pid file can outlive its process, and the pid be
# another process's by then: it counts only while that process is the proxy.
proxy_pid() {
  local pid; pid=$(cat "$PROXY_PIDFILE" 2>/dev/null) || return 1
  case "$pid" in ''|*[!0-9]*) return 1 ;; esac
  if proc_ours; then
    { tr '\0' ' ' < "/proc/$pid/cmdline" | grep -q 'berth-egress-proxy' && echo "$pid"; } 2>/dev/null
  else
    kill -0 "$pid" 2>/dev/null && echo "$pid"
  fi
}
# proxy_health: "ok <generation of the policy it has>" from the proxy's own port, and only while
# what listens there is the proxy's user: a session can bind the port while the proxy is down, and
# read the generation from the policy, which is world-readable.
proxy_health() {
  local uid out
  uid=$(id -u "$PROXY_USER") || return 1
  out=$(ss -Hltne "src $PROXY_LISTEN" 2>/dev/null) && [ -n "$out" ] || return 1
  ! grep -qv " uid:$uid " <<<"$out" || return 1
  curl --noproxy '*' -fsS --max-time 2 "http://$PROXY_LISTEN/healthz" 2>/dev/null
}
proxy_stop() {
  local pid; pid=$(proxy_pid) || return 0
  kill "$pid" 2>/dev/null || true
  for _ in $(seq 1 30); do kill -0 "$pid" 2>/dev/null || return 0; sleep 0.1; done
  kill -9 "$pid" 2>/dev/null || true
}
# proxy_start: start the proxy and wait until it answers. It runs as its own user, with nothing of
# this environment (the org's tokens are in it), in its own session and with none of the caller's
# files, so `docker exec … apply` ends and the apply lock (9) isn't kept.
proxy_start() {
  local pid uid
  uid=$(id -u "$PROXY_USER") || return 1
  install -d -m 700 "$DNS_LOG"
  rm -f "$PROXY_PIDFILE"
  ( exec 9>&- </dev/null >/dev/null 2>>"$DNS_LOG/egress-proxy.log"
    exec setsid setpriv --reuid="$uid" --regid="$uid" --clear-groups --no-new-privs \
      env -i PATH=/usr/local/bin:/usr/bin:/bin /usr/local/bin/node /usr/local/bin/berth-egress-proxy ) &
  pid=$!
  echo "$pid" > "$PROXY_PIDFILE"
  for _ in $(seq 1 50); do
    kill -0 "$pid" 2>/dev/null || break
    case "$(proxy_health || true)" in "ok "*) ! kill -0 "$pid" 2>/dev/null || return 0 ;; esac
    sleep 0.1
  done
  return 1
}
# proxy_ensure [quick]: the proxy runs and has the policy in the file (quick: runs and answers); sets
# proxy_down when it can't.
proxy_down=""
proxy_ensure() {
  local pid want
  proxy_down=""
  [ -f "$PROXY_POLICY" ] || { proxy_down="egress proxy has no policy"; proxy_stop; return 0; }
  want=$(head -n 1 "$PROXY_POLICY" | sed -n 's/^# berth egress policy v1 //p')
  if pid=$(proxy_pid); then
    if [ "${1:-}" = quick ]; then
      case "$(proxy_health || true)" in "ok "*) return 0 ;; esac
    else
      # It reloads on SIGHUP, and on its own within a second; the generation says it has.
      kill -HUP "$pid" 2>/dev/null || true
      for _ in $(seq 1 30); do
        [ "$(proxy_health || true)" != "ok $want" ] || return 0
        sleep 0.1
      done
    fi
    echo "firewall: WARNING the egress proxy did not answer or take its policy; restarting it" >&2
    proxy_stop
  fi
  if proxy_start && [ "$(proxy_health || true)" = "ok $want" ]; then return 0; fi
  proxy_down="egress proxy down"
  echo "firewall: WARNING the egress proxy isn't running: nothing can leave this container until it is" >&2
  tail -n 5 "$DNS_LOG/egress-proxy.log" 2>/dev/null | sed 's/^/firewall:   /' >&2 || true
  return 0
}
usage() { echo "usage: init-firewall.sh [apply | narrow <entry>... | unnarrow | egress [<entry>...] | presets | proxy]" >&2; exit 2; }
cmd="${1:-apply}"; [ $# -eq 0 ] || shift
case "$cmd" in
  apply|unnarrow|proxy) [ $# -eq 0 ] || usage ;;
  egress) ;;
  narrow)
    [ $# -gt 0 ] || usage
    # All or nothing: a list with an entry that can't be used changes nothing.
    for e in "$@"; do
      narrow_entry "$e" || { echo "firewall: not narrowed: '$e' isn't a hostname, an IPv4 address or range, @provider, or a preset this image has" >&2; exit 1; }
    done ;;
  *) usage ;;
esac

# `proxy`: what entrypoint.sh runs every few seconds. It leaves an apply that is running to it (the
# apply starts the proxy itself), and starts the proxy again when it has stopped, then says so in
# the status, or takes that back.
if [ "$cmd" = proxy ]; then
  exec 9>/run/firewall.lock
  flock -n 9 || exit 0
  [ -f "$PROXY_POLICY" ] && [ -f "$STATUS_PARTS" ] || exit 0
  proxy_ensure quick
  { read -r phead; read -r problems; } < "$STATUS_PARTS" || true
  [ -z "$proxy_down" ] || problems+="${problems:+, }$proxy_down"
  # Not while a narrow or an unnarrow is half done: its own status stays until it finishes.
  grep -q 'not applied yet' "$STATUS" 2>/dev/null || echo "$phead${problems:+ ($problems)}" > "$STATUS"
  # berth-asks says whether the proxy runs from what is in force: the same moment as the status.
  if [ -f "$EFFECTIVE" ]; then
    state=up; [ -z "$proxy_down" ] || state=down
    sed "s/^proxy .*/proxy $state/" "$EFFECTIVE" > "$EFFECTIVE.new" && chmod 644 "$EFFECTIVE.new" \
      && mv -f "$EFFECTIVE.new" "$EFFECTIVE"
  fi
  exit 0
fi

# One apply at a time (#149). A change from the host can arrive while the container's own refresh
# runs (entrypoint.sh), and two runs rebuilding the sets and restarting dnsmasq at once leave
# neither's result: the second one's dnsmasq found the first one's still on port 53.
# `egress` only reads, so it doesn't wait for one.
if [ "$cmd" != egress ]; then
  exec 9>/run/firewall.lock
  if ! flock -w 120 9; then
    echo "firewall: another apply has been running for two minutes; this one was not applied" >&2
    exit 1
  fi
fi

mode=on; entries="$BASE"; provider="$ANTHROPIC"; provider_spec=anthropic
if [ -f "$CONF" ]; then
  while read -r line; do
    line="${line%%#*}"; line="$(echo "$line" | xargs)"; [ -n "$line" ] || continue
    case "$line" in
      "mode off") mode=off ;;
      "mode on")  mode=on ;;
      "provider "*) read -r _ pname pregion _ <<< "$line"
            if h=$(provider_hosts "$pname" "$pregion"); then provider="$h"; provider_spec="$pname${pregion:+ $pregion}"
            else echo "firewall: bad provider line '$line' (anthropic | bedrock <region> | vertex <region> | openrouter)" >&2; fi ;;
      @*) p="${line#@}"; [ -n "${PRESETS[$p]:-}" ] && entries+=" ${PRESETS[$p]}" \
            || echo "firewall: unknown preset @$p" >&2 ;;
      *)  entries+=" $line" ;;
    esac
  done < "$CONF"
fi

# --- The narrow list ---------------------------------------------------------------------------
case "$cmd" in
  narrow)
    install -d -m 755 "${NARROW%/*}"
    printf '%s\n' "$NARROW_HEADER" "provider $provider_spec" "$@" > "$NARROW.new"
    chmod 644 "$NARROW.new"
    echo "on 0 narrowed (not applied yet)" > "$STATUS"   # what stays if this run dies half way
    [ ! -d "$NARROW" ] || rm -rf "$NARROW"
    mv -f "$NARROW.new" "$NARROW" ;;
  unnarrow)
    if [ -e "$NARROW" ] || [ -L "$NARROW" ]; then
      echo "on 0 narrowed (not applied yet)" > "$STATUS"
      rm -rf "$NARROW"
    fi ;;
esac
# read_narrow: sets entries from the narrow list, @provider as the provider its second line names;
# fails if it can't use all of it.
read_narrow() {
  local line n=0 word pname pregion rest hosts="" list=""
  [ -f "$NARROW" ] && [ -r "$NARROW" ] || return 1
  while IFS= read -r line || [ -n "$line" ]; do
    n=$((n + 1))
    case $n in
      1) [ "$line" = "$NARROW_HEADER" ] || return 1 ;;
      2) read -r word pname pregion rest <<< "$line"
         [ "$word" = provider ] && [ -z "$rest" ] && hosts=$(provider_hosts "$pname" "$pregion") || return 1 ;;
      *) narrow_entry "$line" || return 1
         case "$line" in
           @provider) list+=" $hosts" ;;
           @*) list+=" ${PRESETS[${line#@}]}" ;;
           *) list+=" $line" ;;
         esac ;;
    esac
  done < "$NARROW"
  [ $n -ge 3 ] || return 1
  entries="$list"
}
# Whatever is at that path counts as a list: one that can't be read must not mean "no list".
narrowed=""; narrow_bad=""
if [ -e "$NARROW" ] || [ -L "$NARROW" ]; then
  narrowed=1; mode=on
  if ! read_narrow; then
    narrow_bad=1; entries=""
    echo "firewall: WARNING the narrow list $NARROW can't be used: nothing is allowed. Set it again with berth fw narrow, or clear it: berth fw unnarrow ${ORG:-<org>}" >&2
  fi
fi
[ -n "$narrowed" ] || entries+=" $provider"

# --- A held narrowing ----------------------------------------------------------------------------
# ip_range <address or range>: sets range_from and range_to; fails for one the firewall can't use
# (ipset takes no /0), which allows nothing and so holds nothing.
ip_range() {
  local bits=32 a b c d o n size
  [[ "$1" != */* ]] || bits=${1#*/}
  [[ "$bits" =~ ^[1-9][0-9]?$ ]] && [ "$bits" -le 32 ] || return 1
  IFS=. read -r a b c d <<<"${1%/*}"
  for o in "$a" "$b" "$c" "$d"; do [[ "$o" =~ ^(0|[1-9][0-9]{0,2})$ ]] && [ "$o" -le 255 ] || return 1; done
  n=$(( (a << 24) + (b << 16) + (c << 8) + d )); size=$(( 1 << (32 - bits) ))
  range_from=$(( n - n % size )); range_to=$(( range_from + size - 1 ))
}
# The ceiling: what is allowed without the held narrowing, which can't hold anything else. What was
# allowed once isn't in it: a run isn't given for as long as it lasts what the owner gave for an hour.
declare -A ceil_name=() ceil_denied=()
ceil_from=(); ceil_to=()
ceiling() {
  local e l
  for e in $entries; do
    if [[ "$e" =~ $IP_RE ]]; then
      ! ip_range "$e" || { ceil_from+=("$range_from"); ceil_to+=("$range_to"); }
    elif [[ "$e" =~ $NAME_RE ]]; then e="${e#\*.}"; ceil_name[${e,,}]=1
    fi
  done
  [ -f "$DENY_CONF" ] || return 0
  while read -r l || [ -n "$l" ]; do
    l="${l%%#*}"; l="${l//[[:space:]]/}"; l="${l#\*.}"
    [ -z "$l" ] || ceil_denied[${l,,}]=1
  done < "$DENY_CONF"
}
# covered <host>: whether the ceiling has it: a name by itself or by a name it is under, an address
# or a range by one that has all of it.
covered() {
  local h="${1#\*.}" i
  h="${h,,}"
  [ -z "${ceil_denied[$h]:-}" ] || return 1
  if [[ "$h" =~ $IP_RE ]]; then
    ip_range "$h" || return 1
    for i in "${!ceil_from[@]}"; do
      [ "$range_from" -lt "${ceil_from[$i]}" ] || [ "$range_to" -gt "${ceil_to[$i]}" ] || return 0
    done
    return 1
  fi
  while [ -z "${ceil_name[$h]:-}" ]; do
    case "$h" in *.*) h="${h#*.}" ;; *) return 1 ;; esac
  done
}
# hosts_of <entry> <provider's hosts>: sets hosts to what an entry of a held narrowing stands for.
hosts_of() {
  narrow_entry "$1" || return 1
  case "$1" in
    @provider) hosts="$2" ;;
    @*) hosts="${PRESETS[${1#@}]}" ;;
    *) hosts="$1" ;;
  esac
}
ceiling

# `egress [<entry>...]`: for berth, before it holds a narrowing and to say what is in force. The first
# line tells it that this image can. Then "owner-narrow" (the owner's own narrow list is in force),
# "provider <spec>" (what @provider would stand for), "refused <entry>" for each entry given that the
# ceiling doesn't hold whole, and what the last apply left: "live <status>", "held <line>", "reach <line>".
if [ "$cmd" = egress ]; then
  echo "berth-egress v1"
  [ -z "$narrowed" ] || echo owner-narrow
  echo "provider $provider_spec"
  for e in "$@"; do
    ok=1
    if hosts_of "$e" "$provider"; then
      for h in $hosts; do covered "$h" || ok=""; done
    else ok=""
    fi
    [ -n "$ok" ] || echo "refused $e"
  done
  [ ! -f "$STATUS" ] || sed 's/^/live /' "$STATUS"
  [ ! -f "$HELD_IN_FORCE" ] || sed 's/^/held /' "$HELD_IN_FORCE"
  [ ! -f "$PROXY_POLICY" ] || sed -n -E 's/^(name|ip|deny) /reach &/p' "$PROXY_POLICY"
  exit 0
fi

# read_held: sets entries to what of the held narrowing the ceiling still has, and dropped to the rest;
# fails if it can't use all of it.
held=""; holder=""; held_text=""; dropped=()
read_held() {
  local line n=0 word pname pregion rest provided="" list="" hosts h
  [ -f "$HELD_CONF" ] && held_text=$(cat "$HELD_CONF") || return 1
  while IFS= read -r line; do
    n=$((n + 1))
    case $n in
      1) [ "$line" = "$HELD_HEADER" ] || return 1 ;;
      2) holder="${line#holder }"
         [ "$line" = "holder $holder" ] && [[ "$holder" =~ $HOLDER_RE ]] || { holder=""; return 1; } ;;
      3) read -r word pname pregion rest <<< "$line"
         [ "$word" = provider ] && [ -z "$rest" ] && provided=$(provider_hosts "$pname" "$pregion") || return 1 ;;
      *) hosts_of "$line" "$provided" || return 1
         for h in $hosts; do
           if covered "$h"; then list+=" $h"; else dropped+=("$h"); fi
         done ;;
    esac
  done <<< "$held_text"
  [ $n -ge 3 ] || return 1   # no entries at all is a narrowing to nothing
  entries="$list"
}
# As with the narrow list, whatever is at that path counts as one.
if [ -e "$HELD_CONF" ] || [ -L "$HELD_CONF" ]; then
  held=1; narrowed=1; mode=on
  if ! read_held; then
    narrow_bad=1; entries=""; dropped=()
    echo "firewall: WARNING the held narrowing $HELD_CONF can't be used: nothing is allowed. Lift it: berth fw unnarrow ${ORG:-<org>}" >&2
  fi
  [ ${#dropped[@]} -eq 0 ] || echo "firewall: WARNING ${holder:-the held narrowing} holds what isn't allowed any more, dropped: ${dropped[*]}" >&2
fi
# What the owner allowed for a while, and hasn't expired. A narrow list stands in for it too. A
# line that can't be used allows nothing.
once=""; once_hosts=""; once_off=""; once_off_until=0
declare -A once_until=()    # each host a once entry allows: until when (the latest, if two do)
until_of() {                 # until_of <expiry> <host>...
  local u=$1 h; shift
  for h in "$@"; do [ "${once_until[$h]:-0}" -ge "$u" ] || once_until[$h]=$u; done
}
if [ -z "$narrowed" ] && [ -f "$ONCE_CONF" ]; then
  now=$(date +%s)
  while read -r expiry entry || [ -n "$expiry" ]; do
    [[ "$expiry" =~ ^[0-9]{1,11}$ ]] && [ "$expiry" -gt "$now" ] || continue
    case "$entry" in
      "mode off") [ "$mode" = off ] || once_off=1; mode=off
                  [ "$once_off_until" -ge "$expiry" ] || once_off_until=$expiry ;;
      @*) p="${entry#@}"; [[ "$p" =~ ^[a-z0-9_-]+$ ]] && [ -n "${PRESETS[$p]:-}" ] || continue
          once_hosts+=" ${PRESETS[$p]}"; until_of "$expiry" ${PRESETS[$p]} ;;
      *) [[ "$entry" =~ $IP_RE || "$entry" =~ $NAME_RE ]] || continue
         once_hosts+=" $entry"; until_of "$expiry" "$entry" ;;
    esac
    once+="$entry"$'\n'
  done < "$ONCE_CONF"
fi
# The sets the rules match. A narrow list has its own, so nothing allowed before it carries over.
SET=allowed; DNS_SET=allowed-dns
[ -z "$narrowed" ] || { SET=allowed-narrow; DNS_SET=allowed-narrow-dns; }
skipped=(); dns_down=""
skip() {  # skip <entry> <why>
  skipped+=("$1"); echo "firewall: skipping '$1': $2" >&2
}
ips=(); domains=()
for e in $entries; do
  if [[ "$e" =~ $IP_RE ]]; then ips+=("$e")
  elif [[ "$e" =~ $NAME_RE ]]; then domains+=("$e")
  elif [[ "$e" == *"*"* ]]; then skip "$e" "a wildcard only works as a leading '*.' (list each host, or allow the whole domain, like '*.example.com')"
  elif [[ "$e" == *:* ]]; then skip "$e" "IPv6 addresses and ports aren't supported"
  else skip "$e" "not a hostname, an IPv4 address or range, or an @preset"
  fi
done
# The once entries that the allowlist doesn't have already, kept apart: their addresses go into
# sets of their own, which are emptied when they expire.
declare -A once_name=()
once_ips=(); once_domains=()
for e in $once_hosts; do
  case " $entries " in *" $e "*) continue ;; esac
  case " ${domains[*]} " in *" ${e#\*.} "*|*" *.${e#\*.} "*) continue ;; esac
  if [[ "$e" =~ $IP_RE ]]; then once_ips+=("$e")
  elif [ -z "${once_name[${e#\*.}]:-}" ]; then once_domains+=("$e"); once_name[${e#\*.}]=1
  fi
done
# The name the DNS check asks under has to be one dnsmasq forwards: GitHub's (in BASE), or, with a
# narrow list, its first domain ("" when it has none, and there is nothing to ask).
PROBE=github.com
[ -z "$narrowed" ] || { PROBE="${domains[0]:-}"; PROBE="${PROBE#\*.}"; }

# --- DNS (#1) ---------------------------------------------------------------------------------
# dnsmasq, on 127.0.0.1, is the container's only resolver, and the only process that may ask the one
# Docker gave the container (the rules below; 127.0.0.11 on a compose network), which is saved once
# per container. It forwards the allowlisted names and what is under them, and nothing else: any
# other name is REFUSED and never leaves the container, so it can't carry data out. A name under a
# listed one is still forwarded, to that domain's nameservers. Refused lookups
# are logged for root only. For a forwarded name it adds each answer's IPs to the "allowed-dns" set
# before returning the answer, so a connection that follows a lookup is never blocked by an IP the
# one-shot resolution below didn't see (rotating pools, CDNs). `mode off` forwards every name.
UPSTREAM=/run/resolv.conf.upstream
[ -f "$UPSTREAM" ] || cp /etc/resolv.conf "$UPSTREAM"
DNS_USER=berth-dns                  # dnsmasq's user (Dockerfile): the rules tell it from node by uid
REFUSED=$DNS_LOG/dns-refused.log    # one "<time> <type> <name>" per refused lookup
# dns_upstreams: the resolvers this container's DNS traffic goes to, one per line: the upstream
# file's nameservers, then Docker's ExtServers, which it writes as "[1.2.3.4 host(5.6.7.8) fd00::1]".
# A host(...) one is asked from the host's network namespace, not from here, so it needs no rule
# and gets none.
dns_extservers() {
  sed -n 's/^# ExtServers: \[\(.*\)\].*$/\1/p' "$UPSTREAM" | tr ',' ' ' | tr -s ' ' '\n' \
    | grep -E '^[0-9a-fA-F:.]+$' || true
}
dns_upstreams() {
  awk '/^nameserver/ {print $2}' "$UPSTREAM"
  dns_extservers
}
# dns_answers: whether a lookup gets an answer from upstream. The name is new each time, so no cache
# can answer for it, and "no such name" is an answer. It is under a listed one (GitHub's, in BASE):
# dnsmasq refuses any other itself. One lost packet isn't "no DNS": a resolver
# that drops some UDP queries (seen at a cloud provider, #159) is asked again, then over TCP. With
# no DNS at all this takes about 15 s.
dns_asked() {
  dig +noall +comments "$@" "berth-dns-check-$RANDOM$RANDOM.$PROBE" 2>/dev/null \
    | grep -qE 'status: (NOERROR|NXDOMAIN)'
}
dns_answers() {
  [ -n "$PROBE" ] || return 0
  local i
  for i in 1 2 3; do
    ! dns_asked +time=2 +tries=2 || return 0
  done
  dns_asked +tcp +time=3 +tries=1
}
dns_conf() {  # dns_conf <file> <domain>...: dnsmasq's config, with one ipset line per name
  local f="$1" ns e ssh; shift
  {
    echo "listen-address=127.0.0.1"; echo "bind-interfaces"; echo "no-resolv"; echo "cache-size=1000"
    echo "log-queries=extra"   # what dns_log reads the refused lookups from
    # The mirror is attached a moment after the container starts, and gets a new address when berth
    # replaces it: neither "no such name" nor an old address may be kept long.
    [ -z "$mirrored" ] || { echo "no-negcache"; echo "max-cache-ttl=30"; }
    # No upstream for the rest: a name is forwarded only when a `server=/name/` line has it. dnsmasq
    # matches a name and everything under it, and has no wildcard: `*.example.com` goes in as
    # `example.com`.
    for ns in $(awk '/^nameserver/ {print $2}' "$UPSTREAM"); do
      if [ "$mode" = off ]; then echo "server=$ns"
      else for e in "$@"; do echo "server=/${e#\*.}/$ns"; done
      fi
    done
    for e in "$@"; do
      # The SSH hosts registered repos use: root may reach what they resolve to on tcp/22, for the
      # git guard (berth-ssh, below). GitHub's too, not only its fetched ranges: GitHub refuses that
      # fetch from many addresses, and the guard's SSH must not depend on it.
      ssh=""; case "${e#\*.}" in github.com|gitlab.com|bitbucket.org) ssh=,berth-ssh ;; esac
      if [ "${e#\*.}" = "$MIRROR_NAME" ]; then echo "ipset=/$MIRROR_NAME/allowed-mirror"   # node reaches it directly
      elif [ -n "${once_name[${e#\*.}]:-}" ]; then echo "ipset=/${e#\*.}/allowed-once-dns$ssh"
      else echo "ipset=/${e#\*.}/$DNS_SET$ssh"
      fi
    done
  } > "$f"
}
dns_ok() { dnsmasq --test --conf-file="$1" >/dev/null 2>&1; }
# dns_pid: the running dnsmasq's pid, or nothing. A pid file can outlive its process, and the pid
# be another process's by then: it counts only while that process is dnsmasq.
dns_pid() {
  local pid; pid=$(cat /run/dnsmasq.pid 2>/dev/null) || return 1
  case "$pid" in ''|*[!0-9]*) return 1 ;; esac
  if proc_ours; then
    [ "$(cat "/proc/$pid/comm" 2>/dev/null)" = dnsmasq ] && echo "$pid"
  else
    # No /proc to ask: the pid is alive, and something listens where dnsmasq does. Without this,
    # a running dnsmasq counted as gone, was never stopped, and the next one found port 53 taken.
    kill -0 "$pid" 2>/dev/null && ss -Hlun 2>/dev/null | grep -q '127\.0\.0\.1:53 ' && echo "$pid"
  fi
}
dns_running() { dns_pid >/dev/null; }
# dns_stop: stop dnsmasq and wait until it is gone, so the next one finds port 53 free (#149: a
# fixed 0.2 s wasn't always enough).
dns_stop() {
  local pid; pid=$(dns_pid) || return 0
  kill "$pid" 2>/dev/null || true
  for _ in $(seq 1 30); do kill -0 "$pid" 2>/dev/null || return 0; sleep 0.1; done
  kill -9 "$pid" 2>/dev/null || true
  for _ in $(seq 1 10); do kill -0 "$pid" 2>/dev/null || return 0; sleep 0.1; done
}
# dns_log: from dnsmasq's log on stdin, keep the refused lookups, and apart from them what dnsmasq
# says about itself. Its query lines are "<serial> <client> query[A] <name> from <client>", then
# "<serial> <client> config error is REFUSED" when no `server=` line has the name.
dns_log() {
  trap '' HUP INT
  umask 077
  local line entry file asked=()
  while IFS= read -r line; do
    file=""
    if [[ "$line" =~ \ ([0-9]+)\ [0-9a-fA-F.:]+/[0-9]+\ (.*)$ ]]; then
      local n=$((BASH_REMATCH[1] % 512)) what="${BASH_REMATCH[2]}"
      if [[ "$what" =~ ^query\[([A-Za-z0-9=-]+)\]\ (.*)\ from\  ]]; then
        asked[n]="${BASH_REMATCH[1]} ${BASH_REMATCH[2]}"
      elif [[ "$what" == "config error is REFUSED"* ]]; then
        printf -v entry '%(%Y-%m-%dT%H:%M:%S%z)T %s' -1 "${asked[n]:-? ?}"; file=$REFUSED
      fi
    else
      entry="$line"; file=$DNS_LOG/dnsmasq.log
    fi
    [ -n "$file" ] || continue
    # One older file is kept: a process that asks in a loop can't fill the disk.
    [ "$(stat -c %s "$file" 2>/dev/null || echo 0)" -lt 1048576 ] || mv -f "$file" "$file.1"
    printf '%s\n' "$entry" >> "$file"
  done
}
# dns_start: start dnsmasq on the config in place, and wait until it answers. It runs in the
# foreground (-k), so that its log can be a pipe to dns_log; in its own session, with none of the
# caller's files, so `docker exec … apply` ends and the apply lock (9) isn't kept. The log pipe is
# non-blocking, so when dns_log falls behind dnsmasq drops log lines, not lookups (log-async doesn't
# apply to a log facility).
dns_start() {
  local pid
  install -d -m 700 "$DNS_LOG"
  ( exec 9>&- </dev/null >/dev/null 2>&1
    exec setsid perl -MFcntl -e 'fcntl(STDERR, F_SETFL, fcntl(STDERR, F_GETFL, 0) | O_NONBLOCK) or die "$!"; exec @ARGV or die "$!"' \
      dnsmasq --conf-file="$1" --pid-file=/run/dnsmasq.pid --user="$DNS_USER" --group="$DNS_USER" \
      --keep-in-foreground --log-facility=- 2> >(dns_log) ) &
  pid=$!
  for _ in $(seq 1 30); do
    kill -0 "$pid" 2>/dev/null || break
    ! { [ -s /run/dnsmasq.pid ] && dig +time=1 +tries=1 @127.0.0.1 localhost >/dev/null 2>&1; } || return 0
    sleep 0.1
  done
  return 1
}
dns_setup() {  # dns_setup <domain>...: (re)start dnsmasq for these names, point resolv.conf at it
  local conf=/run/berth-dnsmasq.conf new=/run/berth-dnsmasq.conf.new e ok=()
  ipset create -exist "$DNS_SET" hash:ip timeout 3600
  ipset create -exist allowed-once-dns hash:ip timeout 3600
  ipset create -exist allowed-mirror hash:ip timeout 3600
  ipset create -exist berth-ssh hash:ip timeout 3600
  # dnsmasq checks the config before it replaces the running one: a config it refuses must never
  # leave the container without a resolver (#104).
  dns_conf "$new" "$@"
  if ! dns_ok "$new"; then
    dns_conf "$new"
    if dns_ok "$new"; then
      # A name the check above let through, and dnsmasq refuses: find it, so it costs only itself.
      for e in "$@"; do
        dns_conf "$new" "$e"
        if dns_ok "$new"; then ok+=("$e"); else skip "$e" "dnsmasq can't match this name"; fi
      done
      dns_conf "$new" "${ok[@]}"
    fi
  fi
  # Restart only when the names changed or it isn't running: the 5-minute refresh keeps its cache.
  if cmp -s "$new" "$conf" && dns_running; then
    rm -f "$new"
  elif dns_ok "$new"; then
    mv "$new" "$conf"
    dns_stop
    rm -f /run/dnsmasq.pid
    # Once more if it couldn't start: the port can take a moment to be free after a kill -9.
    dns_start "$conf" || { sleep 0.5; dns_start "$conf" || true; }
  else
    dns_down="DNS allowlist not updated"
    echo "firewall: dnsmasq refuses its config, kept as $new:" >&2
    dnsmasq --test --conf-file="$new" 2>&1 | sed 's/^/firewall:   /' >&2 || true
    # The one running may still forward every name, from before `mode on`.
    [ "$mode" = off ] || ! grep -q '^server=[^/]' "$conf" 2>/dev/null || dns_stop
  fi
  if ! dns_running; then
    dns_down="dnsmasq isn't running"
    echo "firewall: WARNING dnsmasq isn't running: names can't be resolved in this container" >&2
    tail -n 5 "$DNS_LOG/dnsmasq.log" 2>/dev/null | sed 's/^/firewall:   /' >&2 || true
  fi
  # With `mode off` and no dnsmasq, the resolver Docker gave the container is used directly. With
  # the firewall on there is no way around it: names don't resolve until it runs again.
  if [ "$mode" = off ] && ! dns_running; then
    cat "$UPSTREAM" > /etc/resolv.conf
  else
    { echo "nameserver 127.0.0.1"; grep -E '^(search|options)' "$UPSTREAM" || true; } > /etc/resolv.conf
  fi
}
# A narrow list that isn't the one the sets were built from starts from nothing: no address learned
# for another list stays, and dnsmasq restarts so that its cache can't hold one back from the set.
# It is told by its hosts, not by its file: a host dropped from a held narrowing makes it another list.
fresh=""
narrow_hosts=$(printf '%s\n' "# narrowed to" $entries)
if [ -n "$narrowed" ] && [ "$narrow_hosts" != "$(cat "$NARROW_BUILT" 2>/dev/null)" ]; then
  fresh=1
  # What a run that dies half way leaves must not reach more than before it: without a policy the
  # egress proxy, the only way to a name, allows nothing. The next apply writes it again.
  trap 'case $? in 0|3) ;; *) rm -f "$PROXY_POLICY" ;; esac' EXIT
  rm -f "$NARROW_BUILT" "$HELD_IN_FORCE"
  echo "on 0 narrowed (not applied yet)" > "$STATUS"   # what stays if this run dies half way
  dns_stop
  rm -f /run/berth-dnsmasq.conf
  ipset flush allowed-narrow-dns 2>/dev/null || true
  ipset flush allowed-mirror 2>/dev/null || true
  ipset flush berth-ssh 2>/dev/null || true
fi
# A once entry that was in force and no longer is, and isn't in the allowlist either: its addresses
# are remembered, so that the connections it let through are cut below, and its sets emptied.
expired=""
if [ -z "$narrowed" ] && [ -f "$ONCE_ACTIVE" ]; then
  while IFS= read -r e; do
    [ -n "$e" ] && [ "$e" != "mode off" ] || continue
    grep -qxF -- "$e" <<<"$once" && continue
    case " $entries " in *" $e "*) continue ;; esac
    expired=1
  done < "$ONCE_ACTIVE"
fi
if [ -n "$expired" ]; then
  ipset create -exist berth-once-gone hash:net timeout 86400
  for s in allowed-once allowed-once-dns; do
    for ip in $(ipset save "$s" 2>/dev/null | awk '$1 == "add" {print $3}'); do
      ipset add -exist berth-once-gone "$ip"
    done
  done
  ipset flush allowed-once-dns 2>/dev/null || true
fi
[ -n "$narrowed" ] || printf '%s' "$once" > "$ONCE_ACTIVE"

dns_setup "${domains[@]}" "${once_domains[@]}"

# --- The egress proxy's policy ----------------------------------------------------------------------
# What the proxy decides by, from the same lists as the rules below: the allowlist (or the narrow
# list), what was allowed once and until when, and what the owner denied. Written whole and moved
# into place. Without it the proxy allows nothing.
write_policy() {
  local e l
  {
    echo "# berth egress policy v1 $(date +%s%N)"
    if [ -n "$narrowed" ]; then echo "mode narrowed"
    elif [ "$mode" = off ]; then
      if [ -n "$once_off" ]; then echo "mode off $once_off_until"; else echo "mode off"; fi
    else echo "mode on"
    fi
    for e in "${domains[@]}"; do
      case " ${skipped[*]} " in *" $e "*) continue ;; esac
      echo "name ${e#\*.}"
    done
    for e in "${once_domains[@]}"; do echo "name ${e#\*.} ${once_until[$e]:-1}"; done
    for e in "${ips[@]}"; do
      case " ${skipped[*]} " in *" $e "*) continue ;; esac
      echo "ip $e"
    done
    for e in "${once_ips[@]}"; do echo "ip $e ${once_until[$e]:-1}"; done
    # A denial holds whatever else allows the name, but a narrow list is the owner's own list. A held
    # narrowing isn't.
    if { [ -z "$narrowed" ] || [ -n "$held" ]; } && [ -f "$DENY_CONF" ]; then
      while read -r l || [ -n "$l" ]; do
        l="${l%%#*}"; l="$(echo "$l" | xargs)"
        [[ "$l" =~ $NAME_RE ]] && ! [[ "$l" =~ $IP_RE ]] && echo "deny $l" || true
      done < "$DENY_CONF"
    fi
  } > "$PROXY_POLICY.new" && chmod 644 "$PROXY_POLICY.new" && mv -f "$PROXY_POLICY.new" "$PROXY_POLICY"
}
if ! write_policy; then rm -f "$PROXY_POLICY" "$PROXY_POLICY.new"; echo "firewall: WARNING could not write the egress proxy's policy: nothing is allowed through it" >&2; fi
proxy_ensure

# in_force: what is in force, for berth-asks, which forgets a refusal once its host is allowed and
# records none while the firewall is narrowed.
record=""
in_force() {
  local state=$mode e
  [ -z "$narrowed" ] || state=narrowed
  {
    echo "mode $state"
    [ -z "$proxy_down" ] && echo "proxy up" || echo "proxy down"
    [ -z "$record" ] || echo "addresses recorded"
    for e in "${domains[@]}" "${once_domains[@]}"; do echo "name $e"; done
  } > "$EFFECTIVE.new"
  chmod 644 "$EFFECTIVE.new"
  mv -f "$EFFECTIVE.new" "$EFFECTIVE"
}

# finish <status> <message>: record the status, and end with 3 if something was skipped.
finish() {
  local problems=""
  [ ${#skipped[@]} -eq 0 ] || problems="${#skipped[@]} skipped"
  [ -z "$dns_down" ] || problems+="${problems:+, }$dns_down"
  [ -z "$narrow_bad" ] || problems+="${problems:+, }bad narrow list: nothing is allowed"
  # The rules are in place: a lookup must still get through. A firewall that looks fine while
  # nothing resolves is the worst outcome (#98).
  if [ -z "${dns_ok-unchecked}" ] || ! dns_answers; then
    problems+="${problems:+, }DNS not answering"
    echo "firewall: WARNING DNS isn't answering: names can't be resolved in this container (resolvers: $(dns_upstreams | tr '\n' ' '))" >&2
  fi
  if [ -n "$held" ] && [ -z "$narrow_bad" ]; then
    { printf '%s\n' "$held_text"; [ ${#dropped[@]} -eq 0 ] || printf 'dropped %s\n' "${dropped[@]}"; } > "$HELD_IN_FORCE.new"
    chmod 644 "$HELD_IN_FORCE.new"; mv -f "$HELD_IN_FORCE.new" "$HELD_IN_FORCE"
  else
    rm -f "$HELD_IN_FORCE"
  fi
  printf '%s\n%s\n' "$1" "$problems" > "$STATUS_PARTS"
  [ -z "$proxy_down" ] || problems+="${problems:+, }$proxy_down"
  echo "$1${problems:+ ($problems)}" > "$STATUS"
  in_force
  echo "firewall: $2"
  [ -n "$problems" ] || exit 0
  local remove=". Remove each with: berth fw deny ${ORG:-<org>} '<entry>'"
  [ -z "$narrowed" ] || remove=""
  [ ${#skipped[@]} -eq 0 ] || echo "firewall: WARNING skipped (see above): ${skipped[*]}$remove" >&2
  exit 3
}

# drop_narrow_sets: once no rule matches them.
drop_narrow_sets() {
  rm -f "$NARROW_BUILT"
  ipset destroy allowed-narrow 2>/dev/null || true
  ipset destroy allowed-narrow-dns 2>/dev/null || true
}

iptables -N CLAUDE-EGRESS 2>/dev/null || true
iptables -C OUTPUT -j CLAUDE-EGRESS 2>/dev/null || iptables -I OUTPUT 1 -j CLAUDE-EGRESS

if [ "$mode" = "off" ]; then
  iptables -F CLAUDE-EGRESS
  # Off for a while: what is opened meanwhile is marked, so that it can be cut when that ends.
  if [ -n "$once_off" ]; then
    if iptables -A CLAUDE-EGRESS -m conntrack --ctstate NEW -j CONNMARK --set-mark "$ONCE_MARK" 2>/dev/null; then
      touch "$ONCE_MARKED"
    else
      echo "firewall: WARNING connections can't be marked here (no CONNMARK): those opened while it is off outlast it" >&2
    fi
  fi
  ip6tables -P OUTPUT ACCEPT 2>/dev/null || true
  drop_narrow_sets
  finish off "OFF (all egress allowed)"
fi

# Build the new set while the old rules still allow DNS/GitHub, then swap atomically.
ipset create -exist "$SET" hash:net
ipset create -exist "$SET-new" hash:net; ipset flush "$SET-new"
# With no DNS at all (the upstream is down, or can't be reached), nothing below would resolve, at
# four seconds a name, and the swap would replace the allowlist with an empty one. The addresses
# already allowed are kept instead, until a rebuild that can resolve (#98), though never those of
# another narrow list. A refresh of the same narrow list only adds to its set, so that a name
# moving to another address doesn't cut a connection that is open.
dns_ok=1; dns_answers || dns_ok=""
into="$SET-new"
if [ -n "$narrowed" ]; then [ -n "$fresh" ] || into="$SET"
elif [ -z "$dns_ok" ]; then into="$SET"
fi
if [ -n "$dns_ok" ]; then
  if [ -z "$narrowed" ]; then
    # A fetch that fails (GitHub limits it by address) keeps the ranges fetched last, as no DNS
    # keeps the addresses already allowed: a refresh doesn't shrink the allowlist over it. It goes
    # through the egress proxy, like a session's: root reaches nothing of GitHub's but SSH and HTTPS.
    if meta=$(curl --proxy "http://$PROXY_LISTEN" --noproxy '' -fsS --max-time 10 https://api.github.com/meta) \
      && ranges=$(jq -r '(.web + .api + .git)[]' <<<"$meta" | grep -v ':') && [ -n "$ranges" ]; then
      printf '%s\n' "$ranges" > "$GITHUB_RANGES.new" && mv -f "$GITHUB_RANGES.new" "$GITHUB_RANGES"
    else
      echo "firewall: WARNING could not fetch GitHub ranges" >&2
    fi
    if [ -s "$GITHUB_RANGES" ]; then
      while read -r c; do ipset add -exist "$into" "$c"; done < "$GITHUB_RANGES"
    fi
  fi
  for e in "${ips[@]}"; do
    ipset add -exist "$into" "$e" 2>/dev/null || skip "$e" "not an IPv4 address or range"
  done
  for e in "${domains[@]}"; do
    case " ${skipped[*]} " in *" $e "*) continue ;; esac   # dnsmasq refused it above
    e="${e#\*.}"
    for ip in $(dig +short +time=2 +tries=2 A "$e" | grep -E '^[0-9]+(\.[0-9]+){3}$' || true); do
      ipset add -exist "$into" "$ip"
    done
  done
else
  echo "firewall: WARNING no DNS: names weren't resolved again, and the addresses already allowed are kept" >&2
  for e in "${ips[@]}"; do
    ipset add -exist "$into" "$e" 2>/dev/null || skip "$e" "not an IPv4 address or range"
  done
fi
[ "$into" = "$SET" ] || ipset swap "$SET-new" "$SET"
ipset destroy "$SET-new"
# GitHub's ranges as last fetched, apart: what root may reach, and only where the allowlist does too.
ipset create -exist berth-github hash:net
ipset create -exist berth-github-new hash:net; ipset flush berth-github-new
if [ -s "$GITHUB_RANGES" ]; then
  while read -r c; do ipset add -exist berth-github-new "$c" 2>/dev/null || true; done < "$GITHUB_RANGES"
fi
ipset swap berth-github-new berth-github
ipset destroy berth-github-new

# The once entries' own addresses, built the same way. One that has expired is never kept, even
# with no DNS to resolve the others again.
if [ -z "$narrowed" ]; then
  ipset create -exist allowed-once hash:net
  ipset create -exist allowed-once-new hash:net; ipset flush allowed-once-new
  once_into=allowed-once-new
  [ -n "$dns_ok" ] || [ -n "$expired" ] || once_into=allowed-once
  for e in "${once_ips[@]}"; do
    ipset add -exist "$once_into" "$e" 2>/dev/null || skip "$e" "not an IPv4 address or range"
  done
  [ -z "$dns_ok" ] || for e in "${once_domains[@]}"; do
    case " ${skipped[*]} " in *" $e "*) continue ;; esac
    for ip in $(dig +short +time=2 +tries=2 A "${e#\*.}" | grep -E '^[0-9]+(\.[0-9]+){3}$' || true); do
      ipset add -exist "$once_into" "$ip"
    done
  done
  [ "$once_into" = allowed-once ] || ipset swap allowed-once-new allowed-once
  ipset destroy allowed-once-new
  # What a connection by address was refused to, for the owner to be asked about. Without the set
  # type (an older kernel), addresses aren't recorded; names still are.
  if ipset create -exist berth-refused hash:ip,port timeout 3600 maxelem 256 2>/dev/null; then record=1; fi
fi

# The addresses the owner listed (and listed once) as addresses: they are open to whoever asks,
# unlike what a name resolves to. Rebuilt whole each time, so a narrow list starts from its own.
ipset create -exist allowed-direct hash:net
ipset create -exist allowed-direct-new hash:net; ipset flush allowed-direct-new
for e in "${ips[@]}"; do ipset add -exist allowed-direct-new "$e" 2>/dev/null || true; done
if [ -z "$narrowed" ]; then
  for e in "${once_ips[@]}"; do ipset add -exist allowed-direct-new "$e" 2>/dev/null || true; done
fi
ipset swap allowed-direct-new allowed-direct
ipset destroy allowed-direct-new
# Whether the mirror is on the list: its address is the one an org's sessions may also reach direct.
mirror_on=""
for e in "${domains[@]}" "${once_domains[@]}"; do
  [ "${e#\*.}" != "$MIRROR_NAME" ] || mirror_on=1
done

# The chain is replaced in one step: there is no moment with half of it, or none.
rules=()
rule() { rules+=("-A CLAUDE-EGRESS $*"); }
# DNS first, ahead of everything that accepts: node asks dnsmasq (loopback), and only dnsmasq asks
# the resolver Docker gave the container. Docker's own, 127.0.0.11, is on loopback too, and Docker
# rewrites the port on the way to it, so every packet to that address counts. Docker's resolver in
# turn asks the ones it lists as "# ExtServers: [...]" from this network namespace, through this
# chain, as root, whenever the host's resolver isn't a loopback stub (a `dns` setting in
# daemon.json, a LAN or VPN resolver). Without a rule for that, every lookup fails (#98).
dns_uid=$(id -u "$DNS_USER")
rule -d 127.0.0.11 -m owner --uid-owner "$dns_uid" -j ACCEPT
rule -d 127.0.0.11 -j REJECT --reject-with icmp-port-unreachable
ext=" $(dns_extservers | tr '\n' ' ')"
for ns in $(dns_upstreams | sort -u); do
  uids="$dns_uid"; [[ "$ext" != *" $ns "* ]] || uids+=" 0"
  case "$ns" in
    127.*) ;;
    *:*) for uid in $uids; do
           for p in udp tcp; do
             rule6=(OUTPUT -d "$ns" -p "$p" --dport 53 -m owner --uid-owner "$uid" -j ACCEPT)
             ip6tables -C "${rule6[@]}" 2>/dev/null || ip6tables -A "${rule6[@]}" 2>/dev/null || true
           done
         done ;;
    *[!0-9.]*) ;;
    *) for p in udp tcp; do
         for uid in $uids; do
           rule -d "$ns" -p "$p" --dport 53 -m owner --uid-owner "$uid" -j ACCEPT
         done
         rule -d "$ns" -p "$p" --dport 53 -j REJECT --reject-with icmp-port-unreachable
       done ;;
  esac
done
# Nothing else on the org's network: not the bridge gateway (the host's side), not a neighbour.
# Replies to what comes in (SSH, the browser terminal) are ESTABLISHED; anything else there needs
# its address in the allowlist.
rule -o lo -j ACCEPT
# What was allowed for a while ends with it: its open connections, ahead of ESTABLISHED, unless their
# address is allowed now. Only what the container opened: replies on connections that came in are left
# alone, and a new connection falls through to be noted and refused like any other.
cuts=()
if [ -z "$narrowed" ]; then
  ! ipset list -n berth-once-gone >/dev/null 2>&1 || cuts+=("-m set --match-set berth-once-gone dst")
  [ ! -e "$ONCE_MARKED" ] || cuts+=("-m connmark --mark $ONCE_MARK")
fi
for cut in "${cuts[@]}"; do
  for s in "$SET" "$DNS_SET" allowed-once allowed-once-dns allowed-direct allowed-mirror; do cut+=" -m set ! --match-set $s dst"; done
  cut+=" -m conntrack --ctstate ESTABLISHED,RELATED --ctdir ORIGINAL"
  rule "$cut -p tcp -j REJECT --reject-with tcp-reset"
  rule "$cut -j REJECT --reject-with icmp-admin-prohibited"
done
if [ -z "$narrowed" ]; then
  rule -m state --state ESTABLISHED,RELATED -j ACCEPT
else
  # Only replies on connections that came in pass by their state. One the container opened needs its
  # destination in the narrow list on every packet, however long ago it was opened.
  rule -m conntrack --ctstate ESTABLISHED,RELATED --ctdir REPLY -j ACCEPT
fi
# What a session may reach on its own: the addresses the owner listed, and the mirror. Anything a
# name allows is reached through the egress proxy: only its user may connect to the addresses a name
# resolves to, so a program that ignores HTTPS_PROXY has no route, and a name that shares an address
# with another can't reach it. Root (the git guard's SSH) may reach GitHub's ranges on tcp/22 and
# tcp/443, and what github.com or a listed gitlab.com or bitbucket.org resolves to on tcp/22, and only while the
# allowlist (or the narrow list) has those addresses too.
rule -m set --match-set allowed-direct dst -j ACCEPT
[ -z "$mirror_on" ] || rule -m set --match-set allowed-mirror dst -j ACCEPT
proxy_uid=$(id -u "$PROXY_USER")
allow_sets=("$SET" "$DNS_SET")
[ -n "$narrowed" ] || allow_sets+=(allowed-once allowed-once-dns)
for s in "${allow_sets[@]}"; do
  rule -m owner --uid-owner "$proxy_uid" -m set --match-set "$s" dst -j ACCEPT
done
for s in "${allow_sets[@]}"; do
  rule -p tcp -m multiport --dports 22,443 -m owner --uid-owner 0 -m set --match-set berth-github dst -m set --match-set "$s" dst -j ACCEPT
  rule -p tcp --dport 22 -m owner --uid-owner 0 -m set --match-set berth-ssh dst -m set --match-set "$s" dst -j ACCEPT
done
# A reset ends a connection that was open at once; the ICMP error alone would leave it retrying.
[ -z "$narrowed" ] || rule -p tcp -j REJECT --reject-with tcp-reset
# The addresses about to be refused are noted first, except other resolvers' (port 53 and 853):
# asking to open one would be asking to open DNS.
notes=()
if [ -n "$record" ]; then
  for p in tcp udp; do
    notes+=("-A CLAUDE-EGRESS -p $p -m conntrack --ctstate NEW -m multiport ! --dports 53,853 -j SET --add-set berth-refused dst,dst --exist")
  done
fi
last="-A CLAUDE-EGRESS -j REJECT --reject-with icmp-admin-prohibited"
restore() { printf '%s\n' '*filter' '-F CLAUDE-EGRESS' "${rules[@]}" "$@" "$last" COMMIT | iptables-restore --noflush; }
# The firewall never depends on the note: where the rule can't be made, it goes without.
if ! restore "${notes[@]}" 2>/dev/null; then
  restore
  record=""
  echo "firewall: WARNING refused addresses aren't recorded here (no SET target); refused names still are" >&2
fi
ip6tables -P OUTPUT DROP 2>/dev/null || true
ip6tables -C OUTPUT -o lo -j ACCEPT 2>/dev/null || ip6tables -A OUTPUT -o lo -j ACCEPT 2>/dev/null || true

n=$(ipset list "$SET" | grep -cE '^[0-9]' || true)   # 0 networks is a count, not a failure (no DNS at all)
if [ -z "$narrowed" ]; then
  drop_narrow_sets
  finish "on $n" "ON ($n allowlisted networks)"
fi
if [ -n "$fresh" ] && [ -n "$dns_ok" ]; then printf '%s\n' "$narrow_hosts" > "$NARROW_BUILT"; fi
only=""
if [ -n "$held" ]; then
  [ -n "$narrow_bad" ] || only="$(tail -n +4 <<<"$held_text" | paste -sd ' ')"
  finish "on $n narrowed" "NARROWED ($n allowlisted networks), held by ${holder:-an unreadable file}: only ${only:-nothing}, as far as the allowlist has it, until its holder lifts it, or: berth fw unnarrow ${ORG:-<org>}"
fi
[ -n "$narrow_bad" ] || only="$(tail -n +3 "$NARROW" | paste -sd ' ')"
finish "on $n narrowed" "NARROWED ($n allowlisted networks): only ${only:-nothing}; firewall.txt is ignored until: berth fw unnarrow ${ORG:-<org>}"
