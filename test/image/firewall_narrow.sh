#!/usr/bin/env bash
# Inside a container of berth's image (NET_ADMIN, NET_RAW, a writable /config) on a user-defined
# network like an org's: a narrow list replaces the allowlist, cuts what is open, stays until it is
# cleared, and allows nothing when it can't be read.
#   PEER_A, PEER_B  two other containers on the network, each running firewall_narrow_peer.js; A's
#                   dials this container
set -euo pipefail
fail() { echo "FAIL: $*" >&2; exit 1; }
n() { runuser -u node -- "$@"; }
dns() { local out; out=$(n dig +time=3 +tries=1 "$1" 2>&1 || true); sed -n 's/.*status: \([A-Z]*\).*/\1/p' <<<"$out" | head -1; }
refused() { local h; for h in "$@"; do [ "$(dns "$h")" = REFUSED ] || fail "$step: $h isn't refused: $(dns "$h")"; done; }
reaches() { n curl -s -o /dev/null --max-time 8 "$@"; }
open() { local u; for u in "$@"; do reaches "$u" || fail "$step: $u isn't reachable"; done; }
shut() { local u; for u in "$@"; do ! reaches "$u" || fail "$step: $u is reachable"; done; }
# by_address <name> <ip>: whether the address itself answers, without asking DNS. As the egress
# proxy's user, the one the rules let reach a name's addresses (a session goes through the proxy,
# which is tested with `proxy_*` below), and not through the proxy.
by_address() { setpriv --reuid=berth-proxy --regid=berth-proxy --clear-groups curl --noproxy '*' -s -o /dev/null --max-time 8 --resolve "$1:443:$2" "https://$1/"; }
fw() { init-firewall.sh "$@" >/tmp/out 2>/tmp/err || fail "$step: init-firewall.sh $*: exit $?: $(cat /tmp/err)"; }
status_is() { grep -qxE "$1" /run/firewall.status || fail "$step: status is '$(cat /run/firewall.status)', not '$1'"; }
list() { printf '%s\n' 'mode on' "$@" > /config/firewall.txt; }   # list <entry>...
grows() {  # grows <file> [word]: whether lines (with the word) are still being added to it
  local a; a=$(grep -c "${2:-.}" "$1" || true); sleep 2; [ "$(grep -c "${2:-.}" "$1" || true)" -gt "$a" ]
}
# keep <name> <host>: a connection node holds open to the host's echo server, logged to /tmp/<name>.
cat > /tmp/keep.js <<'JS'
const fs = require('fs');
const [host, log] = process.argv.slice(2);
const say = s => fs.appendFileSync(log, s + '\n');
const c = require('net').connect(8000, host);
c.on('data', () => say('echo'));
c.on('error', e => say('error ' + e.code));
c.on('close', () => { say('closed'); process.exit(); });
setInterval(() => c.write('ping\n'), 200);
JS
keep() {
  : > "/tmp/$1"; chmod 666 "/tmp/$1"
  runuser -u node -- node /tmp/keep.js "$2" "/tmp/$1" </dev/null >/dev/null 2>&1 &
  for _ in $(seq 1 50); do ! grep -q echo "/tmp/$1" || return 0; sleep 0.2; done
  fail "$step: no connection to $2: $(cat "/tmp/$1")"
}
alive() { grows "/tmp/$1" echo && ! grep -q closed "/tmp/$1" || fail "$step: the open connection '$1' was cut: $(tail -3 "/tmp/$1")"; }
cut_off() {
  for _ in $(seq 1 50); do ! grep -q closed "/tmp/$1" || return 0; sleep 0.2; done
  ! grows "/tmp/$1" echo || fail "$step: the open connection '$1' still carries data"
}
inbound() { grows /tmp/inbound kept && grows /tmp/inbound new || fail "$step: replies to a connection from outside don't get out"; }

cat > /tmp/listen.js <<'JS'
const fs = require('fs');
require('net').createServer(c => {
  c.on('error', () => {});
  c.on('data', d => {
    for (const line of d.toString().split('\n')) {
      if (line === 'hello') c.write('ack me\n');
      if (line.startsWith('acked ')) fs.appendFileSync('/tmp/inbound', line + '\n');
    }
  });
}).listen(9000);
JS
: > /tmp/inbound; chmod 666 /tmp/inbound
runuser -u node -- node /tmp/listen.js </dev/null >/dev/null 2>&1 &

step="before"
list example.com iana.org "$PEER_A" "$PEER_B"
fw apply
status_is 'on [0-9]+'
for _ in $(seq 1 30); do [ ! -s /tmp/inbound ] || break; sleep 1; done
open https://example.com https://iana.org https://github.com https://registry.npmjs.org "http://$PEER_A:8001" "http://$PEER_B:8001"
iana=$(n dig +short +time=3 +tries=2 A iana.org | grep -m1 -E '^[0-9.]+$')
github=$(n dig +short +time=3 +tries=2 A github.com | grep -m1 -E '^[0-9.]+$')
anthropic=$(n dig +short +time=3 +tries=2 A api.anthropic.com | grep -m1 -E '^[0-9.]+$')
by_address iana.org "$iana" && by_address github.com "$github" && by_address api.anthropic.com "$anthropic" \
  || fail "$step: addresses don't answer"
keep a "$PEER_A"
keep b "$PEER_B"
alive a; alive b

step="narrowed"
fw narrow example.com "$PEER_B"
status_is 'on [0-9]+ narrowed'
grep -q 'NARROWED' /tmp/out || fail "$step: $(cat /tmp/out)"
cut_off a
alive b
shut "http://$PEER_A:8001"
open "http://$PEER_B:8001" https://example.com
refused iana.org github.com registry.npmjs.org api.github.com api.anthropic.com "berth-unlisted-$RANDOM.example.org"
shut https://api.anthropic.com
! by_address iana.org "$iana" || fail "$step: an allowlisted address outside the list answers"
! by_address github.com "$github" || fail "$step: GitHub answers by address"
! by_address api.anthropic.com "$anthropic" || fail "$step: the model provider answers by address without @provider"
inbound
# The list is root's: node can read it, and nothing more.
[ "$(stat -c '%U %a' /var/lib/berth-firewall/narrow)" = "root 644" ] || fail "$step: the list is $(stat -c '%U %a' /var/lib/berth-firewall/narrow)"
! n rm -f /var/lib/berth-firewall/narrow 2>/dev/null && ! n sh -c 'echo github.com >> /var/lib/berth-firewall/narrow' 2>/dev/null || fail "$step: node can change the list"

step="the 5-minute refresh, with a wider firewall.txt"
printf 'mode off\niana.org\ngithub.com\n%s\n' "$PEER_A" > /config/firewall.txt
pid=$(cat /run/dnsmasq.pid)
fw apply
status_is 'on [0-9]+ narrowed'
[ "$(cat /run/dnsmasq.pid)" = "$pid" ] || fail "$step: dnsmasq restarted on an unchanged list"
alive b
shut "http://$PEER_A:8001"
refused iana.org github.com
open https://example.com

step="after a restart of the container"
iptables -F CLAUDE-EGRESS; ipset destroy; kill "$(cat /run/dnsmasq.pid)"; sleep 0.5
fw apply
status_is 'on [0-9]+ narrowed'
shut "http://$PEER_A:8001"
refused iana.org github.com
open https://example.com "http://$PEER_B:8001"

step="a list with an entry that can't be used"
before=$(cat /var/lib/berth-firewall/narrow)
for bad in @nope 'web-*.example.com' 'iana.org github.com'; do
  ! init-firewall.sh narrow iana.org "$bad" >/dev/null 2>&1 || fail "$step: '$bad' was taken"
done
[ "$(cat /var/lib/berth-firewall/narrow)" = "$before" ] || fail "$step: the list changed"
refused iana.org

step="another list"
list example.com iana.org "$PEER_A" "$PEER_B"
keep b2 "$PEER_B"
fw narrow @debian
status_is 'on [0-9]+ narrowed'
cut_off b2
shut "http://$PEER_B:8001" "http://$PEER_A:8001"
refused example.com iana.org
open https://deb.debian.org

step="narrowed while DNS is down"
upstream=$(awk '/^nameserver/ {print $2; exit}' /run/resolv.conf.upstream)
iptables -I OUTPUT 1 -d "$upstream" -j DROP   # ahead of the script's chain, and left there by it
rc=0; init-firewall.sh narrow "$PEER_B" example.com >/tmp/out 2>/tmp/err || rc=$?
[ "$rc" = 3 ] || fail "$step: exit $rc: $(cat /tmp/err)"
status_is 'on 1 narrowed \(DNS not answering\)'
open "http://$PEER_B:8001"
! by_address iana.org "$iana" || fail "$step: an address from before is still allowed"
iptables -D OUTPUT -d "$upstream" -j DROP
fw apply
status_is 'on [0-9]+ narrowed'
open https://example.com
refused api.anthropic.com

step="the model provider, named"
list example.com
fw narrow example.com @provider
status_is 'on [0-9]+ narrowed'
open https://example.com https://api.anthropic.com
by_address api.anthropic.com "$anthropic" || fail "$step: the model provider doesn't answer by address"
refused iana.org github.com

step="the provider the list was set with"
printf 'mode on\nprovider openrouter\n' > /config/firewall.txt
fw narrow example.com @provider
open https://openrouter.ai
refused api.anthropic.com
list example.com
fw apply
open https://openrouter.ai
refused api.anthropic.com

step="a list that can't be read"
for damage in 'echo "not a host!" >> "$f"' 'sed -i 1d "$f"' ': > "$f"' 'rm "$f"; mkdir "$f"' 'rm -rf "$f"; ln -s /nowhere "$f"'; do
  step="a list that can't be read ($damage)"
  rm -rf /var/lib/berth-firewall/narrow
  fw narrow example.com "$PEER_B"
  f=/var/lib/berth-firewall/narrow; eval "$damage"
  rc=0; init-firewall.sh apply >/tmp/out 2>/tmp/err || rc=$?
  [ "$rc" = 3 ] || fail "$step: exit $rc: $(cat /tmp/err)"
  status_is 'on 0 narrowed \(bad narrow list: nothing is allowed\)'
  refused example.com api.anthropic.com openrouter.ai
  shut "http://$PEER_B:8001" "http://$PEER_A:8001"
  ! by_address iana.org "$iana" || fail "$step: an address from before is still allowed"
  inbound
done

step="a change that dies half way"
rm -rf /var/lib/berth-firewall/narrow
fw narrow example.com
mkdir -p /tmp/broken; printf '#!/bin/sh\nexit 1\n' > /tmp/broken/ipset; chmod 755 /tmp/broken/ipset
! PATH=/tmp/broken:$PATH init-firewall.sh narrow iana.org >/dev/null 2>&1 || fail "$step: narrow succeeded without ipset"
status_is 'on 0 narrowed \(not applied yet\)'
fw apply
status_is 'on [0-9]+ narrowed'
! PATH=/tmp/broken:$PATH init-firewall.sh unnarrow >/dev/null 2>&1 || fail "$step: unnarrow succeeded without ipset"
status_is 'on 0 narrowed \(not applied yet\)'
[ ! -e /var/lib/berth-firewall/narrow ] || fail "$step: the list is still there"
fw narrow example.com "$PEER_B"
status_is 'on [0-9]+ narrowed'

step="cleared"
list example.com iana.org "$PEER_A" "$PEER_B"
fw unnarrow
status_is 'on [0-9]+'
[ ! -e /var/lib/berth-firewall/narrow ] || fail "$step: the list is still there"
! ipset list allowed-narrow >/dev/null 2>&1 || fail "$step: the narrow set is still there"
open https://example.com https://iana.org https://github.com "http://$PEER_A:8001" "http://$PEER_B:8001" https://api.anthropic.com
refused "berth-unlisted-$RANDOM.example.org"
inbound

step="narrowed from mode off"
printf 'mode off\n' > /config/firewall.txt
fw apply
keep c "$PEER_A"
fw narrow "$PEER_B"
status_is 'on [0-9]+ narrowed'   # addresses alone: no name to ask DNS under, and no DNS failure
cut_off c
shut "http://$PEER_A:8001" https://example.com
open "http://$PEER_B:8001"
fw unnarrow
status_is 'off'
open "http://$PEER_A:8001"

echo "ok: a narrow list replaces the allowlist, cuts open connections, outlives refreshes, denies when damaged, and clears"
