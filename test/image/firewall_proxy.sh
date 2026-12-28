#!/usr/bin/env bash
# Inside a container of berth's image (NET_ADMIN, NET_RAW, a writable /config) on a user-defined
# network like an org's: what a session reaches by name goes through the egress proxy, and only
# through it, and root reaches only GitHub's SSH and HTTPS. The proxy's other checks (reserved
# addresses, expiry) are test/image/egress_proxy.test.js.
#   PEER_IP  another container on the same network, with a listener on port 8000
#   /github.ranges  GitHub's ranges as the runner fetched them, if it did: what a fetch that GitHub
#                   refuses here keeps
set -euo pipefail
fail() { echo "FAIL ($step): $*" >&2; exit 1; }
n() { runuser -u node -- "$@"; }
fw() { init-firewall.sh "$@" >/tmp/out 2>/tmp/err || fail "init-firewall.sh $*: exit $?: $(cat /tmp/err)"; }
status_is() { grep -qxE "$1" /run/firewall.status || fail "status is '$(cat /run/firewall.status)', not '$1'"; }
proxy=http://127.0.0.1:3128
ranges=/run/berth-github.ranges
# What curl -f says when GitHub answers 403 or 429, as it does by address. A blocked connection reads
# differently, but a CONNECT that the proxy refuses reads the same: the proxy's log tells them apart.
gh_refused='curl: \(22\) The requested URL returned error: (403|429)'
ranges_id() { stat -c %i "$ranges" 2>/dev/null || true; }
# After an apply, its output still in /tmp/out and /tmp/err: it saved a new set, fetched through the
# proxy (a new file, moved into place), unless GitHub refused it and there are saved ranges.
ranges_after() {  # ranges_after <ranges_id before the apply>
  local why seen
  if [ "$(ranges_id)" != "$1" ]; then
    echo "ok: GitHub's ranges were fetched through the proxy"
  else
    why=$(grep -B1 -x 'firewall: WARNING could not fetch GitHub ranges' /tmp/err | head -n 1) || true
    grep -qxE "$gh_refused" <<<"$why" || fail "GitHub's ranges weren't fetched (through the proxy): $(cat /tmp/out /tmp/err)"
    # The proxy's last decision on it. (The stand-in curl below doesn't ask the proxy: it is the one before.)
    seen=$(grep -F '"host":"api.github.com"' /var/log/berth-egress/requests.log | tail -n 1) || true
    grep -qF '"decision":"allowed"' <<<"$seen" \
      || fail "the egress proxy, not GitHub, refused the fetch of GitHub's ranges (its log: ${seen:-nothing}): $(cat /tmp/out /tmp/err)"
    echo "NOTE: GitHub refused the fetch of its ranges ($why); neither the proxy nor the firewall did"
  fi
  [ -s "$ranges" ] || fail "no GitHub ranges: GitHub refused the fetch and none were saved: $(cat /tmp/out /tmp/err)"
}
# Root's own request to GitHub, past the proxy. A refusal from GitHub is an answer: it was reached.
root_https() {
  local out
  out=$(curl --noproxy '*' -fsS -o /dev/null --max-time 10 https://api.github.com/meta 2>&1) && return 0
  grep -qxE "$gh_refused" <<<"$out" || fail "root can't reach GitHub over HTTPS: $out"
  echo "NOTE: GitHub answered root and refused the request ($out)"
}
# An SSH host that is never listed below, resolved while nothing is applied yet: root must not reach it.
bb_ip=$(dig +short +time=3 +tries=2 A bitbucket.org | grep -m1 -E '^[0-9.]+$' || true)
step="the shell's environment"
[ "${HTTPS_PROXY:-}" = "$proxy" ] && [ "${NODE_USE_ENV_PROXY:-}" = 1 ] || fail "HTTPS_PROXY=${HTTPS_PROXY:-} NODE_USE_ENV_PROXY=${NODE_USE_ENV_PROXY:-}"
grep -q 'mirror.berth.internal' <<<"${NO_PROXY:-}" || fail "NO_PROXY=${NO_PROXY:-}"

printf 'mode on\nexample.com\n@node\n' > /config/firewall.txt
[ ! -s /github.ranges ] || cp /github.ranges "$ranges"
before=$(ranges_id)
fw apply
status_is 'on [0-9]+'
step="GitHub's ranges"
ranges_after "$before"

step="the proxy runs as its own user, and no session can get at it"
pid=$(cat /run/berth-egress.pid)
[ "$(ps -o user= -p "$pid")" = berth-proxy ] || fail "the proxy runs as $(ps -o user= -p "$pid")"
[ "$(curl --noproxy '*' -fsS --max-time 3 "$proxy/healthz" | cut -d' ' -f1)" = ok ] || fail "healthz"
! n cat /var/log/berth-egress/requests.log >/dev/null 2>&1 || fail "node reads the proxy's log"
! n ls /var/log/berth-egress >/dev/null 2>&1 || fail "node lists the proxy's log folder"
! n sh -c 'echo "name evil.example.org" >> /run/berth-egress.policy' 2>/dev/null || fail "node writes the policy"
n rm -f /run/berth-egress.policy 2>/dev/null || true
[ -f /run/berth-egress.policy ] || fail "node removed the policy"
! n kill "$pid" 2>/dev/null || fail "node signals the proxy"
! n kill -HUP "$pid" 2>/dev/null || fail "node signals the proxy (HUP)"
[ "$(stat -c '%U %a' /run/berth-egress.policy)" = "root 644" ] || fail "the policy is $(stat -c '%U %a' /run/berth-egress.policy)"
! n sh -c 'echo 1 > /proc/'"$pid"'/oom_score_adj' 2>/dev/null || fail "node changes the proxy's process"
kill -0 "$pid" || fail "the proxy is gone"

step="a listed name, through the proxy"
n curl -fsS -o /dev/null --max-time 15 https://example.com || fail "example.com"
n curl -fsS -o /dev/null --max-time 15 https://registry.npmjs.org/ms || fail "registry.npmjs.org"
n node -e 'fetch("https://example.com").then(r => process.exit(r.ok ? 0 : 1), e => { console.error(e); process.exit(1); })' || fail "node's own fetch doesn't use the proxy"

step="no way around it"
ip=$(n dig +short +time=3 +tries=2 A example.com | grep -m1 -E '^[0-9.]+$')
[ -n "$ip" ] || fail "example.com doesn't resolve"
! n curl -s -o /dev/null --max-time 6 --noproxy '*' --resolve "example.com:443:$ip" https://example.com || fail "node reaches $ip directly"
! n curl -s -o /dev/null --max-time 6 --noproxy '*' "https://$ip/" || fail "node reaches $ip by address"
! n curl -s -o /dev/null --max-time 6 --noproxy '*' "http://$ip/" || fail "node reaches $ip by plain http"
! n env -u HTTPS_PROXY -u https_proxy curl -s -o /dev/null --max-time 6 https://example.com || fail "a program that ignores HTTPS_PROXY gets out"
! n env NODE_USE_ENV_PROXY=0 node -e 'fetch("https://example.com", {signal: AbortSignal.timeout(6000)}).then(() => process.exit(0), () => process.exit(1))' || fail "node without the proxy gets out"
! n curl -s -o /dev/null --max-time 6 --noproxy '*' --resolve "example.com:80:$ip" http://example.com || fail "plain http by name"
# Nor does the proxy take a host that isn't listed, by name or by address.
out=$(n curl -sS -o /dev/null --max-time 8 https://www.iana.org 2>&1 || true)
grep -q 'CONNECT tunnel failed, response 403' <<<"$out" || fail "an unlisted name: $out"
out=$(n curl -sS -o /dev/null --max-time 8 https://198.51.100.7/ 2>&1 || true)
grep -q 'CONNECT tunnel failed, response 403' <<<"$out" || fail "an unlisted address: $out"
! n curl -s -o /dev/null --max-time 5 "http://$PEER_IP:8000/" || fail "the peer answers"
out=$(n curl -sS -o /dev/null --max-time 8 "https://$PEER_IP:8000/" 2>&1 || true)
grep -q 'CONNECT tunnel failed, response 403' <<<"$out" || fail "a neighbour by CONNECT: $out"

step="the server name must be the host asked for"
cat > /tmp/sni.js <<'JS'
const net = require('net'), tls = require('tls');
const [host, servername] = process.argv.slice(2);
const s = net.connect(3128, '127.0.0.1', () => s.write(`CONNECT ${host}:443 HTTP/1.1\r\nHost: ${host}:443\r\n\r\n`));
let head = '';
s.once('data', d => {
  head = d.toString();
  if (!head.startsWith('HTTP/1.1 200')) { console.log('refused: ' + head.split('\r\n')[0]); process.exit(2); }
  const t = tls.connect({ socket: s, servername, rejectUnauthorized: false });
  t.on('secureConnect', () => { console.log('connected'); process.exit(0); });
  t.on('error', e => { console.log('error: ' + e.code); process.exit(1); });
});
setTimeout(() => { console.log('timeout'); process.exit(3); }, 10000);
JS
n node /tmp/sni.js example.com example.com | grep -qx connected || fail "the right name doesn't connect"
out=$(n node /tmp/sni.js example.com www.iana.org || true)
! grep -qx connected <<<"$out" || fail "a different server name got through: $out"

step="Encrypted Client Hello is refused, even with the server name asked for"
# A real ClientHello for the name (Node's own), with an encrypted_client_hello extension (0xfe0d,
# RFC 9849) added: the proxy has to end it with an alert, before the upstream hears anything.
cat > /tmp/ech.js <<'JS'
const net = require('net'), tls = require('tls');
const [host, ech] = process.argv.slice(2);
function helloOf(servername) {
  return new Promise((resolve) => {
    const srv = net.createServer((s) => { s.once('data', (d) => { resolve(d); s.destroy(); srv.close(); }); })
      .listen(0, '127.0.0.1', () => tls.connect({ port: srv.address().port, host: '127.0.0.1', servername }).on('error', () => {}));
  });
}
function withExtension(rec, type, data) {
  const ext = Buffer.alloc(4 + data.length);
  ext.writeUInt16BE(type, 0); ext.writeUInt16BE(data.length, 2); data.copy(ext, 4);
  const hs = Buffer.concat([rec.subarray(5), ext]);
  let o = 4 + 2 + 32; o += 1 + hs[o]; o += 2 + hs.readUInt16BE(o); o += 1 + hs[o];
  hs.writeUInt16BE(hs.readUInt16BE(o) + ext.length, o);
  hs.writeUIntBE(hs.length - 4, 1, 3);
  const out = Buffer.concat([Buffer.from([0x16, 3, 1, 0, 0]), hs]);
  out.writeUInt16BE(hs.length, 3);
  return out;
}
helloOf(host).then((hello) => {
  if (ech === 'ech') hello = withExtension(hello, 0xfe0d, Buffer.from([0, 0, 1, 0, 1, 0x42, 0, 0, 0, 0]));
  const s = net.connect(3128, '127.0.0.1', () => s.write(`CONNECT ${host}:443 HTTP/1.1\r\nHost: ${host}:443\r\n\r\n`));
  let buf = Buffer.alloc(0), sent = false;
  s.on('data', (d) => {
    buf = Buffer.concat([buf, d]);
    if (!sent) {
      const end = buf.indexOf('\r\n\r\n');
      if (end < 0) return;
      if (!buf.toString('latin1', 0, 12).startsWith('HTTP/1.1 200')) { console.log('refused'); process.exit(2); }
      buf = buf.subarray(end + 4); sent = true; s.write(hello);
    }
    if (buf.length) { console.log(buf[0] === 0x15 ? 'alert' : buf[0] === 0x16 ? 'server-hello' : 'other'); process.exit(0); }
  });
  s.on('close', () => { console.log(buf.length ? 'other' : 'closed'); process.exit(0); });
});
setTimeout(() => { console.log('timeout'); process.exit(3); }, 10000);
JS
[ "$(n node /tmp/ech.js example.com plain)" = server-hello ] || fail "the same ClientHello without ECH doesn't get an answer from example.com"
out=$(n node /tmp/ech.js example.com ech || true)
[ "$out" = alert ] || fail "a ClientHello with ECH: $out"
tail -n 20 /var/log/berth-egress/requests.log | grep -F '"host":"example.com"' | tail -n 1 | grep -qF '"reason":"ech"' \
  || fail "the requests log doesn't say ech: $(tail -n 3 /var/log/berth-egress/requests.log)"

step="root reaches GitHub over SSH and HTTPS, a listed GitLab over SSH, and nothing else"
gh_ip=$(dig +short +time=3 +tries=2 A github.com | grep -m1 -E '^[0-9.]+$')
ex_ip=$(dig +short +time=3 +tries=2 A example.com | grep -m1 -E '^[0-9.]+$')
[ -n "$gh_ip" ] && [ -n "$ex_ip" ] || fail "github.com ($gh_ip) or example.com ($ex_ip) doesn't resolve"
timeout 8 bash -c "exec 3<>/dev/tcp/$gh_ip/22" || fail "root can't reach GitHub's SSH ($gh_ip:22)"
root_https
! timeout 6 bash -c "exec 3<>/dev/tcp/$ex_ip/443" 2>/dev/null || fail "root reaches a listed name that isn't GitHub's ($ex_ip:443)"
! timeout 6 bash -c "exec 3<>/dev/tcp/$gh_ip/80" 2>/dev/null || fail "root reaches another port of GitHub's ($gh_ip:80)"
# A refused fetch, stood in for so that it doesn't take GitHub to refuse one: the saved ranges stay.
mkdir /tmp/refusing
cat > /tmp/refusing/curl <<'SH'
#!/bin/sh
case " $* " in *" https://api.github.com/meta "*) echo 'curl: (22) The requested URL returned error: 403' >&2; exit 22 ;; esac
exec /usr/bin/curl "$@"
SH
chmod +x /tmp/refusing/curl
saved=$(ranges_id)
PATH=/tmp/refusing:$PATH fw apply
[ "$(ranges_id)" = "$saved" ] || fail "a refused fetch replaced the saved ranges"
ranges_after "$saved"
root_https
# A listed gitlab.com: its SSH, and only that. An SSH host that isn't listed: nothing.
printf 'mode on\nexample.com\n@node\n@gitlab\n' > /config/firewall.txt
fw apply
gl_ip=$(dig +short +time=3 +tries=2 A gitlab.com | grep -m1 -E '^[0-9.]+$')
[ -n "$gl_ip" ] && [ -n "$bb_ip" ] || fail "gitlab.com ($gl_ip) or bitbucket.org ($bb_ip) doesn't resolve"
timeout 8 bash -c "exec 3<>/dev/tcp/$gl_ip/22" || fail "root can't reach a listed gitlab.com's SSH ($gl_ip:22)"
! timeout 6 bash -c "exec 3<>/dev/tcp/$gl_ip/443" 2>/dev/null || fail "root reaches another port of gitlab.com's ($gl_ip:443)"
! timeout 6 bash -c "exec 3<>/dev/tcp/$bb_ip/22" 2>/dev/null || fail "root reaches an unlisted SSH host ($bb_ip:22)"
! n timeout 6 bash -c "exec 3<>/dev/tcp/$gl_ip/22" 2>/dev/null || fail "a session reaches gitlab.com's SSH directly"

step="git, npm, Claude Code, pip and go through the proxy"
# git over HTTPS to a registered repo goes through the proxy. Not GitHub's (or GitLab's, Bitbucket's):
# without a gh sign-in the image rewrites those to SSH through the git guard, checked above.
mkdir -p /etc/claude-env; echo t-ci > /etc/claude-env/org
printf 'hello https://codeberg.org/forgejo/forgejo.git\n' > /config/repos.txt; chmod 644 /config/repos.txt
printf 'mode on\nexample.com\n@node\ncodeberg.org\n' > /config/firewall.txt
fw apply
n git ls-remote https://codeberg.org/forgejo/forgejo.git HEAD | grep -q . || fail "git over https"
grep -F '"host":"codeberg.org"' /var/log/berth-egress/requests.log | grep -qF '"decision":"allowed"' \
  || fail "git didn't go through the proxy: $(tail -n 5 /var/log/berth-egress/requests.log)"
n npm view ms version --fetch-retries=0 >/dev/null || fail "npm"
# The model provider: with a key that isn't one, the API itself answers that it isn't, through the
# proxy (the request log has the tunnel allowed), not the firewall or the proxy.
n mkdir -p /tmp/chome/.claude
out=$(n env -u CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY=sk-ant-api03-berth-ci-not-a-key HOME=/tmp/chome CLAUDE_CONFIG_DIR=/tmp/chome/.claude \
  timeout 90 claude -p 'say ok' 2>&1 || true)
grep -qiE 'invalid (x-)?api.key|authentication_error|401' <<<"$out" || fail "Claude Code: $out"
grep -F '"host":"api.anthropic.com"' /var/log/berth-egress/requests.log | grep -qF '"decision":"allowed"' \
  || fail "Claude Code didn't reach api.anthropic.com through the proxy: $(tail -n 5 /var/log/berth-egress/requests.log)"
if [ -z "${BERTH_SKIP_TOOLCHAINS:-}" ]; then
  printf 'mode on\nexample.com\n@python\n@mise\n' > /config/firewall.txt
  fw apply
  n bash -c 'set -e; export HOME=/tmp/home; mkdir -p $HOME
    mise exec uv@latest -- uv venv -q --python 3.12 /tmp/pyv
    mise exec uv@latest -- uv pip install -q --python /tmp/pyv/bin/python six==1.17.0
    /tmp/pyv/bin/python -c "import six; assert six.__version__ == \"1.17.0\""' || fail "pip (uv) from PyPI"
fi
printf 'mode on\nexample.com\n@go\n@mise\n' > /config/firewall.txt
fw apply
if [ -z "${BERTH_SKIP_TOOLCHAINS:-}" ]; then
  n bash -c 'set -e; export HOME=/tmp/home; mkdir -p $HOME /tmp/gop && cd /tmp/gop
    # The toolchain from dl.google.com (mise lists Go versions with git, which the repo guard refuses).
    curl -fsSL "https://dl.google.com/go/go1.27.5.linux-$(dpkg --print-architecture).tar.gz" | tar -xz -C /tmp
    export PATH=/tmp/go/bin:$PATH
    go mod init probe >/dev/null 2>&1; GOMODCACHE=/tmp/gomod GOFLAGS=-modcacherw go get golang.org/x/text@v0.21.0' \
    || fail "go"
fi

step="the proxy fails closed"
printf 'mode on\nexample.com\n' > /config/firewall.txt
fw apply
status_is 'on [0-9]+'
kill -STOP "$(cat /run/berth-egress.pid)"
! n curl -s -o /dev/null --max-time 5 https://example.com || fail "a stopped proxy let a request through"
! n curl -s -o /dev/null --max-time 5 --noproxy '*' https://example.com || fail "a stopped proxy opened a way around it"
kill -CONT "$(cat /run/berth-egress.pid)"
kill -KILL "$(cat /run/berth-egress.pid)"
sleep 0.5
! n curl -s -o /dev/null --max-time 5 https://example.com || fail "a dead proxy let a request through"
! n curl -s -o /dev/null --max-time 5 --noproxy '*' https://example.com || fail "a dead proxy opened a way around it"
# Something else holding the port isn't the proxy: it can't pass for it, even answering with the
# policy's own generation (the policy is world-readable), and the status and berth-asks say so.
n node -e 'const g = require("fs").readFileSync("/run/berth-egress.policy", "utf8").split("\n")[0].split(" ").pop();
  require("http").createServer((q, s) => s.end("ok " + g)).listen(3128, "127.0.0.1")' </dev/null >/dev/null 2>&1 &
squatter=$!
sleep 1
[ "$(curl --noproxy '*' -fsS --max-time 3 "$proxy/healthz")" = "ok $(head -n 1 /run/berth-egress.policy | awk '{print $NF}')" ] \
  || fail "the squatter doesn't answer as the proxy would"
init-firewall.sh proxy >/dev/null 2>&1 || true
status_is '.*egress proxy down.*'
grep -qx 'proxy down' /run/berth-firewall.effective || fail "berth-asks isn't told: $(cat /run/berth-firewall.effective)"
# $squatter is the shell running n(), not node: end the listener itself.
pkill -u node -f "listen\(3128" || true; wait "$squatter" 2>/dev/null || true
sleep 1
fw proxy
status_is 'on [0-9]+'
grep -qx 'proxy up' /run/berth-firewall.effective || fail "berth-asks isn't told it is back: $(cat /run/berth-firewall.effective)"
n curl -fsS -o /dev/null --max-time 15 https://example.com || fail "after the proxy came back"
# The watchdog: killed, it is started again, and what ran is root's to start, not the session's.
kill -KILL "$(cat /run/berth-egress.pid)"
fw proxy
n curl -fsS -o /dev/null --max-time 15 https://example.com || fail "after a restart by the watchdog"

step="the proxy's decisions come from the same lists"
printf 'mode on\nexample.com\n' > /config/firewall.txt
printf '%s iana.org\n' "$(($(date +%s) + 3600))" > /config/firewall.once; chmod 644 /config/firewall.once
fw apply
n curl -fsS -o /dev/null --max-time 15 https://iana.org || fail "allowed once"
echo iana.org > /config/firewall.deny; chmod 644 /config/firewall.deny
fw apply
out=$(n curl -sS -o /dev/null --max-time 8 https://iana.org 2>&1 || true)
grep -q 'CONNECT tunnel failed, response 403' <<<"$out" || fail "denied: $out"
rm -f /config/firewall.deny /config/firewall.once
fw apply
printf 'mode on\nexample.com\n' > /config/firewall.txt
fw narrow iana.org
n curl -fsS -o /dev/null --max-time 15 https://iana.org || fail "a narrow list's name"
out=$(n curl -sS -o /dev/null --max-time 8 https://example.com 2>&1 || true)
grep -q 'CONNECT tunnel failed, response 403' <<<"$out" || fail "narrowed, example.com: $out"
fw unnarrow

step="the refusal is recorded for the owner"
echo acme > /etc/claude-env/org
node /usr/local/bin/berth-asks record >/tmp/recorder 2>&1 &
recorder=$!
n curl -s -o /dev/null --max-time 8 https://www.iana.org || true
for _ in $(seq 1 40); do ! grep -qF '"entry":"www.iana.org"' /run/berth-asks/asks.jsonl 2>/dev/null || break; sleep 0.25; done
grep -qF '"entry":"www.iana.org"' /run/berth-asks/asks.jsonl || fail "not recorded: $(cat /run/berth-asks/asks.jsonl 2>&1)"
kill "$recorder"

echo "ok: names go through the egress proxy and only through it; it refuses what isn't listed, fails closed, says so, and no session can reach it"
