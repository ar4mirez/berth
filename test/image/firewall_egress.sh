#!/usr/bin/env bash
# Inside a container of berth's image (NET_ADMIN, NET_RAW, a writable /config) on a user-defined
# network like an org's: nothing gets out around the allowlist, and what is listed still works.
#   GATEWAY_PORT  a listener on the bridge gateway (the host's side of the network)
#   PEER_IP       another container on the same network, with a listener on port 8000
set -euo pipefail
fail() { echo "FAIL: $*" >&2; exit 1; }
n() { runuser -u node -- "$@"; }
status_of() { sed -n 's/.*status: \([A-Z]*\).*/\1/p' <<<"$1" | head -1; }
apply() { init-firewall.sh apply >/tmp/out 2>/tmp/err || fail "apply: exit $?: $(cat /tmp/err)"; }
reaches() { n curl -s -o /dev/null --max-time 10 "$1"; }
gw=$(ip -4 route | awk '/^default/ {print $3; exit}')

# The listeners answer while there is no firewall: below, a refusal is the firewall's.
reaches "http://$gw:$GATEWAY_PORT/" || fail "precondition: nothing answers on the gateway $gw:$GATEWAY_PORT"
reaches "http://$PEER_IP:8000/" || fail "precondition: nothing answers on the peer $PEER_IP:8000"

printf 'mode on\nexample.com\n' > /config/firewall.txt
apply
grep -qx 'on [0-9]*' /run/firewall.status || fail "status is '$(cat /run/firewall.status)'"

# --- DNS: a name that isn't listed is refused, and the refusal is logged for root only ----------
secret="berth-unlisted-$RANDOM$RANDOM.example.org"
for proto in "" +tcp; do
  out=$(n dig $proto +time=3 +tries=1 "$secret" 2>&1 || true)
  [ "$(status_of "$out")" = REFUSED ] || fail "an unlisted name wasn't refused ($proto): $out"
done
log=/var/log/berth/dns-refused.log
for _ in $(seq 1 20); do grep -q " A $secret\$" "$log" 2>/dev/null && break; sleep 0.1; done
grep -qE "^[0-9T:+-]+ A $secret\$" "$log" || fail "the refusal isn't logged: $(tail -5 "$log" 2>&1)"
if grep -q 'example\.com$' "$log"; then fail "a listed name is logged as refused: $(cat "$log")"; fi
if n cat "$log" >/dev/null 2>&1; then fail "node can read the refused lookups"; fi

# --- DNS: a stalled log reader costs log lines, not lookups --------------------------------------
# The reader is a fork of init-firewall.sh: its command line names the script, whatever the
# interpreter (`#!/bin/bash` makes its comm "init-firewall.s", not "bash").
reader=$(pgrep -P "$(cat /run/dnsmasq.pid)" -f "init-firewall\.sh" | head -1 || true)
[ -n "$reader" ] || fail "no log reader under dnsmasq"
kill -STOP "$reader"
flood=(); for i in $(seq 1 2000); do flood+=("berth-flood-$i.example.org"); done
timeout 60 runuser -u node -- dig +time=1 +tries=1 "${flood[@]}" >/dev/null 2>&1 || true
out=$(n dig +time=3 +tries=1 example.com 2>&1 || true)
kill -CONT "$reader"
[ "$(status_of "$out")" = NOERROR ] || fail "DNS stopped while its log reader was stalled: $out"
for _ in $(seq 1 50); do
  n dig +time=1 +tries=1 example.com >/dev/null 2>&1 || true
  grep -q 'log entries lost' /var/log/berth/dnsmasq.log 2>/dev/null && break; sleep 0.2
done
grep -q 'log entries lost' /var/log/berth/dnsmasq.log || fail "the flood didn't fill the log pipe: $(tail -5 /var/log/berth/dnsmasq.log 2>&1)"

# --- DNS: only dnsmasq may ask Docker's resolver, and no other resolver is asked ----------------
for who in n ""; do   # node, then root: neither is dnsmasq's user
  for proto in "" +tcp; do
    out=$($who dig $proto +time=2 +tries=1 @127.0.0.11 "$secret" 2>&1 || true)
    [ -z "$(status_of "$out")" ] || fail "${who:-root} asked 127.0.0.11 directly ($proto): $out"
  done
done
out=$(n dig +time=2 +tries=1 @1.1.1.1 "$secret" 2>&1 || true)
[ -z "$(status_of "$out")" ] || fail "node asked another resolver: $out"

# --- what is listed works, as node --------------------------------------------------------------
[ -n "$(n dig +short +time=3 +tries=2 example.com)" ] || fail "a listed name doesn't resolve"
reaches https://example.com || fail "a listed name isn't reachable"
ipset list allowed-dns | grep -qE '^[0-9]' || fail "dnsmasq adds nothing to allowed-dns"
# GitHub is always allowed, by name as well as by address: the names that only its ranges carried.
for h in github.com api.github.com codeload.github.com raw.githubusercontent.com release-assets.githubusercontent.com registry.npmjs.org; do
  reaches "https://$h" || fail "$h isn't reachable"
done
# Anthropic's names that only worked by sharing api.anthropic.com's address.
for h in api.anthropic.com claude.com code.claude.com; do
  reaches "https://$h" || fail "$h isn't reachable"
done

# --- git over SSH to github.com, through git-ssh-guard and the org's key ------------------------
mkdir -p /etc/claude-env /opt/claude-secrets/ssh
echo t-ci > /etc/claude-env/org
printf 'hello git@github.com:octocat/Hello-World.git\n' > /config/repos.txt
chmod 644 /config/repos.txt
[ -f /opt/claude-secrets/ssh/id_ed25519 ] || ssh-keygen -q -t ed25519 -N '' -f /opt/claude-secrets/ssh/id_ed25519
# A key GitHub doesn't know: its refusal is the proof that the name resolved and SSH got there.
out=$(n git ls-remote git@github.com:octocat/Hello-World HEAD 2>&1 || true)
grep -q 'Permission denied (publickey)' <<<"$out" || fail "git over SSH didn't reach github.com: $out"

# --- the hosts that took anyone's writes are gone ------------------------------------------------
for h in sentry.io o1.ingest.sentry.io statsig.com api.statsig.com; do
  out=$(n dig +time=3 +tries=1 "$h" 2>&1 || true)
  [ "$(status_of "$out")" = REFUSED ] || fail "$h still resolves: $out"
done

# --- the bridge: not the gateway, not a neighbour, unless the list says so -----------------------
! reaches "http://$gw:$GATEWAY_PORT/" || fail "the bridge gateway $gw is reachable"
! reaches "http://$PEER_IP:8000/" || fail "another container on the org's network is reachable"
printf 'mode on\nexample.com\n%s\n' "$gw" > /config/firewall.txt
apply
reaches "http://$gw:$GATEWAY_PORT/" || fail "the gateway isn't reachable though it is listed"
! reaches "http://$PEER_IP:8000/" || fail "listing the gateway opened the whole subnet"

# --- Claude Code starts and answers --------------------------------------------------------------
# A stand-in for the API, on loopback: the answer proves the CLI runs end to end under the firewall.
cat > /tmp/api.js <<'JS'
const http = require('http');
const reply = 'BERTH-STUB-ANSWER';
const msg = { id: 'msg_stub', type: 'message', role: 'assistant', model: 'claude-stub', stop_sequence: null,
  usage: { input_tokens: 1, output_tokens: 1 } };
http.createServer((req, res) => {
  let body = '';
  req.on('data', d => { body += d; });
  req.on('end', () => {
    const path = req.url.split('?')[0];
    const json = (code, o) => { res.writeHead(code, { 'content-type': 'application/json' }); res.end(JSON.stringify(o)); };
    if (path === '/v1/messages/count_tokens') return json(200, { input_tokens: 1 });
    if (path !== '/v1/messages') return json(404, { type: 'error', error: { type: 'not_found_error', message: 'stub' } });
    if (!JSON.parse(body).stream) return json(200, { ...msg, content: [{ type: 'text', text: reply }], stop_reason: 'end_turn' });
    res.writeHead(200, { 'content-type': 'text/event-stream' });
    const send = (type, o) => res.write(`event: ${type}\ndata: ${JSON.stringify({ type, ...o })}\n\n`);
    send('message_start', { message: { ...msg, content: [], stop_reason: null } });
    send('content_block_start', { index: 0, content_block: { type: 'text', text: '' } });
    send('content_block_delta', { index: 0, delta: { type: 'text_delta', text: reply } });
    send('content_block_stop', { index: 0 });
    send('message_delta', { delta: { stop_reason: 'end_turn', stop_sequence: null }, usage: { output_tokens: 1 } });
    send('message_stop', {});
    res.end();
  });
}).listen(8787, '127.0.0.1');
JS
mark=$(wc -l < "$log")
node /tmp/api.js & stub=$!
sleep 1
out=$(cd /tmp && n env ANTHROPIC_BASE_URL=http://127.0.0.1:8787 ANTHROPIC_API_KEY=sk-ant-api03-stub \
  timeout 120 claude -p 'say something' </dev/null 2>&1) || fail "claude didn't answer: $out"
grep -q BERTH-STUB-ANSWER <<<"$out" || fail "claude's answer isn't the API's: $out"
kill "$stub"
# And against the real API, with a key it doesn't know: the refusal is the API's own.
out=$(cd /tmp && n env ANTHROPIC_API_KEY=sk-ant-api03-not-a-key timeout 120 claude -p 'say ok' </dev/null 2>&1 || true)
grep -qiE 'invalid (x-)?api[ -]key|authentication_error|401' <<<"$out" || fail "claude didn't reach the API: $out"
# Its error reporting is off: neither run looked up the hosts that took anyone's writes.
sleep 1
if tail -n +$((mark + 1)) "$log" | grep -E ' ([^ ]+\.)?(sentry\.io|statsig\.com)$'; then
  fail "Claude Code looked up a removed telemetry host"
fi

# --- off means off, and on closes it again -------------------------------------------------------
printf 'mode off\nexample.com\n' > /config/firewall.txt
apply
[ -n "$(n dig +short +time=3 +tries=2 www.iana.org)" ] || fail "off: an unlisted name doesn't resolve"
reaches "http://$PEER_IP:8000/" || fail "off: the peer isn't reachable"
printf 'mode on\nexample.com\n' > /config/firewall.txt
apply
out=$(n dig +time=3 +tries=1 www.iana.org 2>&1 || true)
[ "$(status_of "$out")" = REFUSED ] || fail "on again: an unlisted name still resolves: $out"
! reaches "http://$PEER_IP:8000/" || fail "on again: the peer is reachable"

echo "ok: unlisted names and direct DNS are refused; GitHub over SSH and HTTPS, listed names and Claude Code work; the gateway and subnet are closed"
