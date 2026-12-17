#!/usr/bin/env bash
# Inside a container of berth's image (NET_ADMIN, NET_RAW, a writable /config) on a user-defined
# network like an org's: what the firewall refuses is recorded and stays blocked; "once" allows it
# until it expires, then cuts what it let through; a narrowed org records nothing.
#   PEER  another container on the network, running firewall_narrow_peer.js
set -euo pipefail
fail() { echo "FAIL ($step): $*" >&2; exit 1; }
n() { runuser -u node -- "$@"; }
dns() { local out; out=$(n dig +time=3 +tries=1 "$1" 2>&1 || true); sed -n 's/.*status: \([A-Z]*\).*/\1/p' <<<"$out" | head -1; }
reaches() { n curl -s -o /dev/null --max-time 8 "$@"; }
open() { local u; for u in "$@"; do reaches "$u" || fail "$u isn't reachable"; done; }
shut() { local u; for u in "$@"; do ! reaches "$u" || fail "$u is reachable"; done; }
fw() { init-firewall.sh "$@" >/tmp/out 2>/tmp/err || fail "init-firewall.sh $*: exit $?: $(cat /tmp/err)"; }
asks=/run/berth-asks/asks.jsonl
recorded() {  # recorded <entry>: within a few seconds
  for _ in $(seq 1 40); do ! grep -qF "\"entry\":\"$1\"" "$asks" 2>/dev/null || return 0; sleep 0.25; done
  fail "$1 isn't recorded: $(cat "$asks" 2>&1)"
}
unrecorded() { sleep 3; ! grep -qF "\"entry\":\"$1\"" "$asks" || fail "$1 is recorded: $(cat "$asks")"; }
forgotten() {
  for _ in $(seq 1 40); do grep -qF "\"entry\":\"$1\"" "$asks" 2>/dev/null || return 0; sleep 0.25; done
  fail "$1 is still recorded"
}
once() {  # once <seconds> <entry>...
  local until=$(($(date +%s) + $1)) e; shift
  : > /config/firewall.once
  for e in "$@"; do echo "$until $e" >> /config/firewall.once; done
  chmod 644 /config/firewall.once
}
grows() { local a; a=$(grep -c echo "$1" || true); sleep 2; [ "$(grep -c echo "$1" || true)" -gt "$a" ]; }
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
  runuser -u node -- node /tmp/keep.js "$PEER" "/tmp/$1" </dev/null >/dev/null 2>&1 &
  for _ in $(seq 1 50); do ! grep -q echo "/tmp/$1" || return 0; sleep 0.2; done
  fail "no connection to the peer: $(cat "/tmp/$1")"
}
cut_off() {
  for _ in $(seq 1 50); do ! grep -q closed "/tmp/$1" || return 0; sleep 0.2; done
  ! grows "/tmp/$1" || fail "the open connection '$1' still carries data"
}

step="refused"
echo acme > /etc/claude-env/org
printf 'mode on\nexample.com\n' > /config/firewall.txt
fw apply
grep -qx 'addresses recorded' /run/berth-firewall.effective || fail "addresses aren't recorded here: $(cat /tmp/err)"
node /usr/local/bin/berth-asks record >/tmp/recorder 2>&1 &
recorder=$!
[ "$(dns iana.org)" = REFUSED ] || fail "iana.org isn't refused"
shut https://iana.org "http://$PEER:8001"
recorded iana.org
recorded "$PEER"
grep -F "\"entry\":\"$PEER\"" "$asks" | grep -q '"ports":\[8001\]' || fail "the port: $(cat "$asks")"
[ "$(stat -c '%U %a' "$asks")" = "root 644" ] || fail "the file is $(stat -c '%U %a' "$asks")"
! n sh -c "echo x >> $asks" 2>/dev/null && ! n rm -f "$asks" 2>/dev/null || fail "node can change the file"
out=$(n berth-asks)
grep -q "iana.org .*the owner is asked" <<<"$out" && grep -q "$PEER:8001" <<<"$out" || fail "berth-asks: $out"
said=$(echo '{"hook_event_name":"PostToolUseFailure","session_id":"t","error":"Could not resolve host"}' | n node /usr/local/bin/berth-asks hook)
grep -q 'iana.org refused, owner asked' <<<"$said" || fail "the hook: $said"

step="denied"
echo iana.org > /config/firewall.deny; chmod 644 /config/firewall.deny
fw apply
shut https://iana.org
grep -q "iana.org .*the owner said no" <<<"$(n berth-asks)" || fail "berth-asks: $(n berth-asks)"
rm /config/firewall.deny

step="allowed once"
once 3600 iana.org "$PEER"
fw apply
open https://iana.org "http://$PEER:8001" https://example.com
forgotten iana.org
forgotten "$PEER"
ipset list allowed-once-dns | grep -qE '^[0-9]' || fail "the once name's addresses aren't kept apart"
keep held
grows /tmp/held || fail "no data"
fw apply   # the 5-minute refresh, before it expires
grows /tmp/held || fail "a refresh cut a connection allowed once"

step="once, expired"
once 3 iana.org "$PEER"
fw apply
sleep 4
fw apply
cut_off held
shut https://iana.org "http://$PEER:8001"
[ "$(dns iana.org)" = REFUSED ] || fail "iana.org still resolves"
open https://example.com https://github.com
recorded iana.org
recorded "$PEER"

step="off once"
ipset flush berth-once-gone   # so that only the connection mark can cut what "off" let through
once 3600 "mode off"
fw apply
grep -qx off /run/firewall.status || fail "status: $(cat /run/firewall.status)"
keep free
open https://iana.org
step="off once, expired"
once 3 "mode off"
fw apply
sleep 4
fw apply
grep -qE '^on [0-9]+$' /run/firewall.status || fail "status: $(cat /run/firewall.status)"
cut_off free
shut "http://$PEER:8001" https://iana.org
open https://example.com

step="a line that can't be used"
printf '9999999999 web-*.example.com\nsoon iana.org\n9999999999 a b\n' > /config/firewall.once
fw apply
shut https://iana.org

step="narrowed"
: > /config/firewall.once
once 3600 iana.org
fw narrow example.com
shut https://iana.org   # a narrow list stands in for what was allowed once too
[ "$(dns unlisted.example.org)" = REFUSED ] || fail "unlisted.example.org isn't refused"
unrecorded unlisted.example.org
fw unnarrow

step="the recorder stopped"
kill "$recorder"
rm /config/firewall.once
fw apply
shut https://iana.org "http://$PEER:8001"

echo "ok: refusals are recorded and stay blocked, once is allowed until it expires, a narrowed org records nothing"
