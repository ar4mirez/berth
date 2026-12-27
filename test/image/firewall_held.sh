#!/usr/bin/env bash
# Inside a container of berth's image (NET_ADMIN, NET_RAW, a writable /config) on a user-defined
# network like an org's: a narrowing held through the API (/config/firewall.held, which berth writes
# on the host) allows only what the allowlist has too, cuts what is open, resolves nothing else, never
# passes through anything wider on its way to another one, and stays until it is lifted.
#   firewall_held.sh            the whole of it, ending with one held
#   firewall_held.sh recreated  in a new container with the same /config: still held, from the first apply
#   PEER_A, PEER_B  two other containers on the network, each running firewall_narrow_peer.js
set -euo pipefail
fail() { echo "FAIL: $*" >&2; exit 1; }
n() { runuser -u node -- "$@"; }
dns() { local out; out=$(n dig +time=3 +tries=1 "$1" 2>&1 || true); sed -n 's/.*status: \([A-Z]*\).*/\1/p' <<<"$out" | head -1; }
refused() { local h; for h in "$@"; do [ "$(dns "$h")" = REFUSED ] || fail "$step: $h isn't refused: $(dns "$h")"; done; }
resolves() { local h; for h in "$@"; do [ "$(dns "$h")" = NOERROR ] || fail "$step: $h doesn't resolve: $(dns "$h")"; done; }
reaches() { n curl -s -o /dev/null --max-time 6 "$@"; }
open() { local u; for u in "$@"; do reaches "$u" || reaches "$u" || fail "$step: $u isn't reachable"; done; }
shut() { local u; for u in "$@"; do ! reaches "$u" || fail "$step: $u is reachable"; done; }
fw() { init-firewall.sh "$@" >/tmp/out 2>/tmp/err || fail "$step: init-firewall.sh $*: exit $?: $(cat /tmp/err)"; }
status_is() { grep -qxE "$1" /run/firewall.status || fail "$step: status is '$(cat /run/firewall.status)', not '$1'"; }
list() { printf '%s\n' 'mode on' "$@" > /config/firewall.txt; }   # list <entry>...
# hold <holder> [entry...]: what berth does for a PUT, once it has checked the entries.
hold() {
  local holder=$1; shift
  { printf '%s\n' '# berth held narrowing v1' "holder $holder" 'provider anthropic'; [ $# -eq 0 ] || printf '%s\n' "$@"; } > /config/.held
  chmod 644 /config/.held; mv -f /config/.held /config/firewall.held
}
egress() { init-firewall.sh egress "$@" 2>/dev/null; }
says() { grep -qxF -- "$1" <<<"$(egress)" || fail "$step: egress doesn't say '$1': $(egress)"; }
silent() { ! grep -qE -- "$1" <<<"$(egress)" || fail "$step: egress says '$1': $(egress)"; }
A="http://$PEER_A:8001"; B="http://$PEER_B:8001"

if [ "${1:-}" = recreated ]; then
  step="recreated"
  [ ! -e /run/firewall.status ] && [ ! -e /var/lib/berth-firewall/narrow ] || fail "$step: this container isn't a new one"
  fw apply
  status_is 'on [0-9]+ narrowed'
  says 'held holder run-2'
  open https://example.com "$B"
  shut "$A" https://iana.org
  refused iana.org github.com api.anthropic.com

  step="lifted by its holder"
  rm /config/firewall.held
  fw apply
  status_is 'on [0-9]+'
  silent '^held '
  ! ipset list allowed-narrow >/dev/null 2>&1 || fail "$step: the narrow set is still there"
  open https://example.com https://iana.org https://github.com "$A" "$B"
  echo "ok: a held narrowing is there in a recreated container, and lifting it gives the allowlist back"
  exit 0
fi

# keep <name> <host>: a connection node holds open to the host's echo server, logged to /tmp/<name>.
cat > /tmp/keep.js <<'JS'
const fs = require('fs');
const [host, log] = process.argv.slice(2);
const say = s => fs.appendFileSync(log, s + '\n');
const c = require('net').connect(8000, host);
c.on('data', () => say('echo'));
c.on('error', e => say('error ' + e.code));
c.on('close', () => { say('closed'); process.exit(); });
setInterval(() => c.write('ping\n'), 100);
JS
# try.js <host> <log>: a new connection every 20 ms, and a line for each one that is taken.
cat > /tmp/try.js <<'JS'
const fs = require('fs');
const [host, log] = process.argv.slice(2);
setInterval(() => {
  const c = require('net').connect(8001, host);
  c.on('connect', () => { fs.appendFileSync(log, 'reached\n'); c.destroy(); });
  c.on('error', () => fs.appendFileSync(log, 'refused\n'));
  setTimeout(() => c.destroy(), 1000);
}, 20);
JS
keep() {
  : > "/tmp/$1"; chmod 666 "/tmp/$1"
  runuser -u node -- node /tmp/keep.js "$2" "/tmp/$1" </dev/null >/dev/null 2>&1 &
  for _ in $(seq 1 50); do ! grep -q echo "/tmp/$1" || return 0; sleep 0.2; done
  fail "$step: no connection to $2: $(cat "/tmp/$1")"
}
grows() { local a; a=$(grep -c echo "$1" || true); sleep 1; [ "$(grep -c echo "$1" || true)" -gt "$a" ]; }
alive() { grows "/tmp/$1" && ! grep -q closed "/tmp/$1" || fail "$step: the open connection '$1' was cut: $(tail -3 "/tmp/$1")"; }
cut_off() {
  for _ in $(seq 1 50); do ! grep -q closed "/tmp/$1" || return 0; sleep 0.2; done
  ! grows "/tmp/$1" || fail "$step: the open connection '$1' still carries data"
}

step="before"
rm -f /config/firewall.held /config/firewall.deny /config/firewall.once
list example.com iana.org @python "$PEER_A" "$PEER_B" 10.99.0.0/16
fw apply
status_is 'on [0-9]+'
open https://example.com https://iana.org "$A" "$B"
keep a "$PEER_A"; keep b "$PEER_B"

step="what the allowlist holds"
[ "$(egress | head -1)" = "berth-egress v1" ] || fail "$step: $(egress)"
says 'provider anthropic'
# Itself, a name under a listed one, an address in a listed range, a listed preset, one of its hosts,
# and what is always allowed.
out=$(egress example.com www.example.com '*.example.com' EXAMPLE.com 10.99.3.4 10.99.4.0/24 "$PEER_A" @python pypi.org github.com @provider | grep '^refused' || true)
[ -z "$out" ] || fail "$step: $out"
for bad in example.org com notexample.com 10.98.0.1 10.0.0.0/8 @debian @nope 'web-*.example.com' 'example.com iana.org' ''; do
  grep -qxF -- "refused $bad" <<<"$(egress "$bad")" || fail "$step: '$bad' wasn't refused"
done
status_is 'on [0-9]+'   # asking changes nothing

step="held"
hold run-1 example.com "$PEER_B"
fw apply
status_is 'on [0-9]+ narrowed'
grep -q 'held by run-1' /tmp/out || fail "$step: $(cat /tmp/out)"
says 'held holder run-1'; says 'reach name example.com'; says "reach ip $PEER_B"
silent '^reach .*(iana|github|pypi)'
cut_off a; alive b
open https://example.com "$B"
shut "$A" https://iana.org https://github.com https://api.anthropic.com
resolves example.com
refused iana.org github.com registry.npmjs.org api.anthropic.com "berth-unlisted-$RANDOM.example.org"

step="the 5-minute refresh"
pid=$(cat /run/dnsmasq.pid)
fw apply
[ "$(cat /run/dnsmasq.pid)" = "$pid" ] || fail "$step: dnsmasq restarted on an unchanged list"
status_is 'on [0-9]+ narrowed'; alive b

step="after a restart of the container"
iptables -F CLAUDE-EGRESS; ipset destroy; kill "$(cat /run/dnsmasq.pid)"; sleep 0.5
fw apply
status_is 'on [0-9]+ narrowed'
says 'held holder run-1'
open https://example.com "$B"
shut "$A"; refused iana.org github.com

step="a wider allowlist, and an allow once"
list example.com iana.org @python @debian "$PEER_A" "$PEER_B"
printf '%s iana.org\n' "$(($(date +%s) + 3600))" > /config/firewall.once; chmod 644 /config/firewall.once
fw apply
refused iana.org deb.debian.org; shut "$A"
rm /config/firewall.once

step="mode off"
printf 'mode off\nexample.com\n%s\n' "$PEER_B" > /config/firewall.txt
fw apply
status_is 'on [0-9]+ narrowed'
refused iana.org; shut "$A"; open "$B" https://example.com

step="replaced"
list example.com iana.org "$PEER_A" "$PEER_B"
keep b2 "$PEER_B"
: > /tmp/tries; chmod 666 /tmp/tries
runuser -u node -- node /tmp/try.js "$PEER_A" /tmp/tries </dev/null >/dev/null 2>&1 & try=$!
hold run-2 example.com
fw apply
hold run-2 iana.org
fw apply
kill $try
[ "$(grep -c refused /tmp/tries)" -gt 20 ] || fail "$step: the tries didn't run: $(sort /tmp/tries | uniq -c)"
! grep -q reached /tmp/tries || fail "$step: an address in neither narrowing was reachable on the way"
cut_off b2
says 'held holder run-2'
open https://iana.org
shut "$A" "$B"; refused example.com

step="a deny shrinks it"
hold run-2 example.com iana.org "$PEER_A" "$PEER_B"
fw apply
open https://iana.org https://example.com "$A" "$B"
keep a2 "$PEER_A"; keep b3 "$PEER_B"
list example.com "$PEER_B"
fw apply
status_is 'on [0-9]+ narrowed'
says 'held dropped iana.org'; says "held dropped $PEER_A"
cut_off a2; alive b3
refused iana.org; shut "$A"
open https://example.com "$B"

step="an owner's no"
printf 'example.com\n' > /config/firewall.deny; chmod 644 /config/firewall.deny
fw apply
refused example.com; shut https://example.com; open "$B"
rm /config/firewall.deny
fw apply
open https://example.com

step="with the owner's narrow list"
list example.com iana.org "$PEER_A" "$PEER_B"
fw apply
fw narrow "$PEER_B" iana.org
says owner-narrow
grep -qx 'refused example.com' <<<"$(egress example.com)" || fail "$step: a host outside the owner's list wasn't refused"
open "$B" https://iana.org; refused example.com; shut "$A"
hold run-3 "$PEER_B"
fw apply
open "$B"; refused iana.org example.com
rm /config/firewall.held   # lifting it leaves the owner's
fw apply
status_is 'on [0-9]+ narrowed'
silent '^held '
open "$B" https://iana.org; shut "$A" https://example.com
fw unnarrow
open "$A" https://example.com

step="held to nothing"
keep b4 "$PEER_B"
hold run-4
fw apply
status_is 'on 0 narrowed'
cut_off b4
shut "$A" "$B" https://example.com; refused example.com github.com
says 'held holder run-4'

step="one that can't be read"
good=$(printf '%s\n' '# berth held narrowing v1' 'holder run-5' 'provider anthropic' example.com)
for bad in '' "${good#*$'\n'}" "${good/run-5/..\/run}" "${good/run-5/-x}" "${good/run-5/a b}" "${good/anthropic/nope}" "$good"$'\nnot a host!' "$good"$'\n@nope' "$good"$'\n\niana.org'; do
  printf '%s' "$bad" > /config/firewall.held
  rc=0; init-firewall.sh apply >/tmp/out 2>/tmp/err || rc=$?
  [ "$rc" = 3 ] || fail "$step: exit $rc: $(cat /tmp/err)"
  status_is 'on 0 narrowed \(bad narrow list: nothing is allowed\)'
  silent '^held '
done
refused example.com iana.org; shut "$B"

step="an apply that dies half way"
hold run-6 "$PEER_B"
fw apply
open "$B"
mkdir -p /tmp/broken; printf '#!/bin/sh\nexit 1\n' > /tmp/broken/ipset; chmod 755 /tmp/broken/ipset
hold run-6 example.com
! PATH=/tmp/broken:$PATH bash -c 'sed "/root-path.sh/d" /usr/local/bin/init-firewall.sh > /tmp/fw.sh; bash /tmp/fw.sh apply' >/dev/null 2>&1 || fail "$step: it succeeded without ipset"
status_is 'on 0 narrowed \(not applied yet\)'
silent '^held '
shut "$A" https://iana.org https://example.com

step="held for the next container"
hold run-2 example.com "$PEER_B"
fw apply
status_is 'on [0-9]+ narrowed'
open https://example.com "$B"; shut "$A"
echo "ok: a held narrowing keeps to the allowlist, cuts open connections, outlives restarts, and is replaced and shrunk without widening"
