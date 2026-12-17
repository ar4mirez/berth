'use strict';
// The egress proxy (image/berth-egress-proxy) on real sockets: run by TestEgressProxy (go test),
// with `node --test`. The upstream is a TLS server on loopback, a policy file stands in for
// init-firewall.sh's, and the proxy's name lookup is replaced, so nothing here leaves the machine.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('fs');
const os = require('os');
const net = require('net');
const path = require('path');
const tls = require('tls');
const { execFileSync } = require('child_process');

const proxyMod = require(path.join(__dirname, '../../image/berth-egress-proxy'));
const { parsePolicy, decide, parseClientHello, makeProxy, reserved, HELLO_NEEDS_MORE } = proxyMod;

const HEADER = '# berth egress policy v1 test-1\n';
const now = 1_800_000_000;

test('the policy: a name covers what is under it, and nothing else does', () => {
  const p = parsePolicy(`${HEADER}mode on\nname example.com\nname *.wild.example\nname once.example ${now + 60}\nname gone.example ${now - 1}\nip 203.0.113.0/24\ndeny bad.example.com\n`);
  const allow = (h) => decide(p, h, now).allow;
  assert.ok(allow('example.com') && allow('api.example.com') && allow('a.b.example.com'));
  assert.ok(allow('wild.example') && allow('x.wild.example'));
  assert.ok(!allow('badexample.com') && !allow('example.com.evil.test') && !allow('com'));
  assert.ok(allow('once.example') && !allow('gone.example'), 'a name allowed once, until it ends');
  assert.ok(!decide(parsePolicy(`${HEADER}name once.example ${now + 60}\n`), 'once.example', now + 61).allow);
  assert.equal(decide(p, 'bad.example.com', now).reason, 'denied');
  assert.ok(allow('x.bad.example.com'), 'a denial is of that host only, as firewall.deny is everywhere else');
  assert.ok(allow('203.0.113.7') && !allow('203.0.114.1'), 'an address entry covers its range');
  assert.equal(decide(p, 'other.example', now).reason, 'not-listed');
});

test('the policy: off, narrowed, and one that cannot be read', () => {
  assert.ok(decide(parsePolicy(`${HEADER}mode off\n`), 'anything.example', now).allow);
  assert.ok(!decide(parsePolicy(`${HEADER}mode off ${now - 5}\nname a.example\n`), 'b.example', now).allow, 'off until a time that has passed');
  assert.ok(decide(parsePolicy(`${HEADER}mode off ${now + 5}\n`), 'b.example', now).allow);
  assert.ok(!decide(parsePolicy(`${HEADER}mode narrowed\nname a.example\n`), 'b.example', now).allow);
  for (const text of ['', 'name example.com\n', '# berth egress policy v2 x\nname example.com\n', 'mode off\n']) {
    const p = parsePolicy(text);
    assert.ok(!decide(p, 'example.com', now).allow && !decide(p, '1.2.3.4', now).allow, `no header: ${JSON.stringify(text)}`);
    assert.equal(decide(p, 'example.com', now).reason, 'no-policy');
  }
  // A line that can't be used allows nothing.
  const p = parsePolicy(`${HEADER}name bad name.example\nname -x.example\nip 1.2.3.4/33\nip 999.1.1.1\nname ok.example 1x\nbogus line\nname fine.example\n`);
  assert.deepEqual(p.names.map((n) => n.name), ['fine.example']);
  assert.equal(p.ips.length, 0);
});

test('private and reserved addresses are not the internet', () => {
  for (const ip of ['10.1.2.3', '172.17.0.1', '172.31.255.255', '192.168.0.1', '127.0.0.1', '169.254.169.254', '100.64.0.1', '0.0.0.0', '224.0.0.1', '255.255.255.255']) {
    assert.ok(reserved(ip), ip);
  }
  for (const ip of ['1.1.1.1', '172.32.0.1', '140.82.112.3', '104.16.3.34']) assert.ok(!reserved(ip), ip);
});

// --- ClientHellos ------------------------------------------------------------------------------------

// helloOf is the first flight a real TLS client sends, for a server name.
function helloOf(servername) {
  return new Promise((resolve, reject) => {
    const srv = net.createServer((s) => {
      s.once('data', (d) => { resolve(d); s.destroy(); srv.close(); });
    }).listen(0, '127.0.0.1', () => {
      const c = tls.connect({ port: srv.address().port, host: '127.0.0.1', ...(servername ? { servername } : {}) });
      c.on('error', () => {});
    });
    srv.on('error', reject);
  });
}

// withExtension adds an extension to a ClientHello record, and fixes the lengths.
function withExtension(rec, type, data) {
  const ext = Buffer.alloc(4 + data.length);
  ext.writeUInt16BE(type, 0); ext.writeUInt16BE(data.length, 2); data.copy(ext, 4);
  const hs = Buffer.concat([rec.subarray(5), ext]);
  // the extensions' own length: find it by walking the hello
  let o = 4 + 2 + 32; o += 1 + hs[o]; o += 2 + hs.readUInt16BE(o); o += 1 + hs[o];
  hs.writeUInt16BE(hs.readUInt16BE(o) + ext.length, o);
  hs.writeUIntBE(hs.length - 4, 1, 3);
  const out = Buffer.concat([Buffer.alloc(5), hs]);
  out[0] = 0x16; out[1] = 3; out[2] = 1; out.writeUInt16BE(hs.length, 3);
  return out;
}

test('ClientHello: the server name, and what hides it', async () => {
  const hello = await helloOf('files.example.com');
  assert.deepEqual(parseClientHello(hello), { sni: 'files.example.com', hiding: '' });
  assert.equal(parseClientHello(await helloOf('Files.Example.COM.')).sni, 'files.example.com');
  assert.equal(parseClientHello(await helloOf()).sni, '', 'an address has no server name');
  // ECH, its outer extensions, and the Encrypted SNI before it.
  assert.equal(parseClientHello(withExtension(hello, 0xfe0d, Buffer.from([0, 1, 2, 3]))).hiding, 'ech');
  assert.equal(parseClientHello(withExtension(hello, 0xfd00, Buffer.from([0]))).hiding, 'ech');
  assert.equal(parseClientHello(withExtension(hello, 0xffce, Buffer.from([0, 1]))).hiding, 'esni');
  // Two server_name extensions are read differently by different servers.
  const twice = withExtension(hello, 0, Buffer.from([0, 5, 0, 0, 2, 0x61, 0x62]));
  assert.equal(parseClientHello(twice).error, 'two-server-names');
  // A server_name with two host names.
  const two = Buffer.from([0, 10, 0, 0, 1, 0x61, 0, 0, 1, 0x62]);
  assert.equal(parseClientHello(withExtension(await helloOf(), 0, Buffer.concat([Buffer.from([0, 8]), two.subarray(2)]))).error, 'two-server-names');
});

test('ClientHello: short, fragmented, and not one', async () => {
  const hello = await helloOf('files.example.com');
  for (const n of [0, 3, 5, 20, hello.length - 1]) assert.equal(parseClientHello(hello.subarray(0, n)), HELLO_NEEDS_MORE, `${n} bytes`);
  // The handshake message split over two records.
  const cut = 60;
  const rec = (body) => Buffer.concat([Buffer.from([0x16, 3, 1, body.length >> 8, body.length & 255]), body]);
  const split = Buffer.concat([rec(hello.subarray(5, 5 + cut)), rec(hello.subarray(5 + cut))]);
  assert.equal(parseClientHello(split).sni, 'files.example.com');
  assert.equal(parseClientHello(split.subarray(0, split.length - 1)), HELLO_NEEDS_MORE);
  assert.equal(parseClientHello(Buffer.from('GET / HTTP/1.1\r\nHost: x\r\n\r\n')).error, 'not-tls');
  const notHello = Buffer.from(hello); notHello[5] = 2;
  assert.equal(parseClientHello(notHello).error, 'not-client-hello');
  const lies = Buffer.from(hello); lies.writeUInt16BE(lies.readUInt16BE(3) + 0, 3);
  const short = Buffer.from(hello.subarray(0, 60)); short.writeUInt16BE(55, 3); short.writeUIntBE(70000, 6, 3);
  assert.equal(parseClientHello(short).error, 'too-big');
  const junk = Buffer.from(hello.subarray(0, 60)); junk.writeUInt16BE(55, 3); junk.writeUIntBE(51, 6, 3);
  assert.equal(parseClientHello(junk).error, 'malformed');
});

// --- the proxy on sockets ---------------------------------------------------------------------------------

function certificate(dir, name) {
  const key = path.join(dir, 'key.pem'), crt = path.join(dir, 'crt.pem');
  execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', key, '-out', crt, '-days', '2',
    '-subj', `/CN=${name}`, '-addext', `subjectAltName=DNS:${name}`], { stdio: 'ignore' });
  return { key: fs.readFileSync(key), cert: fs.readFileSync(crt) };
}

// rig starts an upstream and a proxy, and answers what each saw.
async function rig(t, policyText, opts = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'berth-egress-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const logDir = path.join(dir, 'log');
  const policy = path.join(dir, 'policy');
  fs.writeFileSync(policy, policyText);
  const cert = certificate(dir, 'allowed.test');
  const seen = { upstream: 0, bytes: [] };
  const upstream = tls.createServer(cert, (s) => {
    seen.upstream++;
    s.on('error', () => {});
    s.on('data', (d) => { seen.bytes.push(d.toString()); s.write(`answer from the upstream: ${d}`); });
  });
  await new Promise((r) => upstream.listen(0, '127.0.0.1', r));
  const raw = net.createServer((s) => { s.on('error', () => {}); s.on('data', (d) => s.write(`echo ${d}`)); });
  await new Promise((r) => raw.listen(0, '127.0.0.1', r));
  const hosts = { 'allowed.test': ['127.0.0.1'], 'sub.allowed.test': ['127.0.0.1'], 'private.test': ['10.1.1.1'], 'allowed.example': ['127.0.0.1'], ...(opts.hosts || {}) };
  const proxy = makeProxy({
    policy, logDir, listen: '127.0.0.1:0', signals: false,
    lookup: async (h) => { if (!hosts[h]) throw Object.assign(new Error('nx'), { code: 'ENOTFOUND' }); return hosts[h]; },
    now: () => now,
  });
  const addr = await proxy.start();
  t.after(() => { upstream.close(); raw.close(); proxy.server.close(); for (const x of proxy.tunnels) { x.client.destroy(); x.upstream.destroy(); } });
  const lines = (f) => { try { return fs.readFileSync(path.join(logDir, f), 'utf8').trim().split('\n').filter(Boolean); } catch { return []; } };
  return {
    proxy, seen, policy, upstreamPort: upstream.address().port, rawPort: raw.address().port, proxyPort: addr.port,
    requests: () => lines('requests.log').map((l) => JSON.parse(l)),
    refused: () => lines('refused.log'),
  };
}

// connectVia sends a CONNECT and answers the status line, the rest of the response, and the socket.
function connectVia(r, target, extra = '') {
  return new Promise((resolve, reject) => {
    const s = net.connect(r.proxyPort, '127.0.0.1');
    let buf = '';
    s.on('error', reject);
    const onData = (d) => {
      buf += d.toString('latin1');
      const end = buf.indexOf('\r\n\r\n');
      if (end < 0) return;
      s.removeListener('data', onData);
      s.pause();
      resolve({ status: Number(buf.split(' ')[1]), head: buf.slice(0, end), body: buf.slice(end + 4), socket: s });
    };
    s.on('data', onData);
    s.write(`CONNECT ${target} HTTP/1.1\r\nHost: ${target}\r\n${extra}\r\n`);
  });
}

// handshake makes a TLS connection over an established tunnel: its result, or the error.
function handshake(socket, servername, send = 'hello') {
  return new Promise((resolve) => {
    const c = tls.connect({ socket, servername, rejectUnauthorized: false });
    c.on('error', (e) => resolve({ error: e.message }));
    c.on('secureConnect', () => { c.write(send); });
    c.on('data', (d) => { resolve({ data: d.toString() }); c.destroy(); });
    socket.resume();
  });
}

const POLICY = `${HEADER}mode on\nname allowed.test\nname allowed.example\nip 127.0.0.1\nip 192.0.2.0/24\n`;

test('a listed name, with TLS to that name, goes through and is logged', async (t) => {
  const r = await rig(t, POLICY);
  const c = await connectVia(r, `allowed.test:${r.upstreamPort}`);
  assert.equal(c.status, 200);
  assert.deepEqual(await handshake(c.socket, 'allowed.test'), { data: 'answer from the upstream: hello' });
  // A name under it, and the same through a second tunnel.
  const c2 = await connectVia(r, `sub.allowed.test:${r.upstreamPort}`);
  assert.equal(c2.status, 200);
  assert.ok((await handshake(c2.socket, 'sub.allowed.test')).data);
  const log = r.requests();
  assert.ok(log.some((l) => l.host === 'allowed.test' && l.decision === 'allowed' && l.reason === 'name'), JSON.stringify(log));
  assert.deepEqual(r.refused(), []);
  // The log holds the host and port, and no byte of what went through.
  assert.ok(!JSON.stringify(log).includes('hello'));
});

test('an unlisted name is refused at the CONNECT, and recorded for the owner', async (t) => {
  const r = await rig(t, POLICY);
  const c = await connectVia(r, 'unlisted.example:443');
  assert.equal(c.status, 403);
  assert.match(c.body, /berth: egress refused: unlisted\.example is not allowed/);
  assert.equal(r.seen.upstream, 0);
  assert.equal(r.refused().length, 1);
  assert.match(r.refused()[0], /^[0-9T:+-]+ CONNECT unlisted\.example 443$/);
  // A parent of a listed name isn't listed.
  assert.equal((await connectVia(r, 'test:443')).status, 403);
  assert.equal((await connectVia(r, 'notallowed.test:443')).status, 403);
  // An address that no entry covers, like a name.
  assert.equal((await connectVia(r, '198.51.100.9:443')).status, 403);
  assert.match(r.refused().at(-1), / CONNECT 198\.51\.100\.9 443$/);
});

test('a denied name is refused, and recorded as denied', async (t) => {
  const r = await rig(t, `${POLICY}deny sub.allowed.test\n`);
  assert.equal((await connectVia(r, `allowed.test:${r.upstreamPort}`)).status, 200);
  const c = await connectVia(r, `sub.allowed.test:${r.upstreamPort}`);
  assert.equal(c.status, 403);
  assert.match(c.body, /the owner has said no/);
  assert.match(r.refused().at(-1), / DENIED sub\.allowed\.test /);
});

test('a server name other than the one asked for is refused, with a TLS alert', async (t) => {
  const r = await rig(t, POLICY);
  const c = await connectVia(r, `allowed.test:${r.upstreamPort}`);
  assert.equal(c.status, 200);
  const res = await handshake(c.socket, 'allowed.example');   // allowed, but not what was asked for
  assert.match(res.error, /alert|ECONNRESET|socket/i, JSON.stringify(res));
  assert.equal(r.seen.upstream, 0, 'the upstream was never spoken to');
  const l = r.requests().at(-1);
  assert.deepEqual([l.decision, l.reason, l.sni], ['refused', 'sni-mismatch', 'allowed.example']);
  // Not an ask: allowing a name can't make this right.
  assert.deepEqual(r.refused(), []);
});

test('no server name, and Encrypted Client Hello, are refused', async (t) => {
  const r = await rig(t, POLICY);
  let c = await connectVia(r, `allowed.test:${r.upstreamPort}`);
  assert.match((await handshake(c.socket, undefined)).error, /alert|ECONNRESET|socket|Setting the TLS ServerName/i);
  const hello = await helloOf('allowed.test');
  c = await connectVia(r, `allowed.test:${r.upstreamPort}`);
  c.socket.write(withExtension(hello, 0xfe0d, Buffer.from([0, 1, 2, 3])));
  await new Promise((res) => { c.socket.on('close', res); c.socket.on('error', res); c.socket.resume(); });
  assert.equal(r.seen.upstream, 0);
  const reasons = r.requests().filter((l) => l.decision === 'refused').map((l) => l.reason);
  assert.ok(reasons.includes('ech'), reasons.join());
});

test('plain HTTP in a tunnel to a name is refused, and so is anything that is not TLS', async (t) => {
  const r = await rig(t, POLICY);
  let c = await connectVia(r, `allowed.test:${r.upstreamPort}`);
  let got = '';
  c.socket.on('data', (d) => { got += d; });
  c.socket.resume();
  c.socket.write('GET / HTTP/1.1\r\nHost: allowed.test\r\n\r\n');
  await new Promise((res) => c.socket.on('close', res));
  assert.match(got, /^HTTP\/1\.1 403 Forbidden/);
  assert.match(got, /plain HTTP/);
  c = await connectVia(r, `allowed.test:${r.upstreamPort}`);
  c.socket.resume();
  c.socket.write(Buffer.from([0, 0, 0, 8, 4, 210, 22, 47]));
  await new Promise((res) => { c.socket.on('close', res); c.socket.on('error', res); });
  assert.deepEqual(r.requests().filter((l) => l.decision === 'refused').map((l) => l.reason), ['not-tls', 'not-tls']);
  assert.equal(r.seen.upstream, 0);
});

test('a name that resolves to a private address is refused, unless an address entry covers it', async (t) => {
  const r = await rig(t, `${HEADER}name private.test\nname allowed.test\n`);
  const c = await connectVia(r, 'private.test:443');
  assert.equal(c.status, 403);
  assert.match(c.body, /private address/);
  // The owner is asked about the address, with the listed name it was refused for.
  assert.match(r.refused().at(-1), /^\S+ PRIVATE 10\.1\.1\.1 443 private\.test$/);
  assert.equal(r.requests().at(-1).reason, 'private-address');
  // 127.0.0.1 is reserved too, and there is no address entry for it here.
  assert.equal((await connectVia(r, 'allowed.test:443')).status, 403);
  const r2 = await rig(t, `${HEADER}name allowed.test\nip 127.0.0.1\n`);
  assert.equal((await connectVia(r2, 'allowed.test:1')).status, 502, 'allowed to dial, and nothing listens');
});

test('an address entry is passed through as it is, and a name that does not resolve is a 502', async (t) => {
  const r = await rig(t, POLICY);
  const c = await connectVia(r, `127.0.0.1:${r.rawPort}`);
  assert.equal(c.status, 200);
  const echoed = await new Promise((res) => { c.socket.on('data', (d) => res(d.toString())); c.socket.resume(); c.socket.write('ping'); });
  assert.equal(echoed, 'echo ping');
  const missing = await connectVia(r, 'allowed.test.invalid:443');
  assert.equal(missing.status, 403);
  const r2 = await rig(t, `${HEADER}name nx.test\n`);
  assert.equal((await connectVia(r2, 'nx.test:443')).status, 502);
});

test('anything that is not a CONNECT, or is a bad one, is refused', async (t) => {
  const r = await rig(t, POLICY);
  const get = (line) => new Promise((res) => {
    const s = net.connect(r.proxyPort, '127.0.0.1'); let b = '';
    s.on('data', (d) => { b += d; }); s.on('close', () => res(b)); s.on('error', () => res(b));
    s.write(`${line}\r\nHost: x\r\n\r\n`);
  });
  assert.match(await get('GET http://allowed.test/ HTTP/1.1'), /^HTTP\/1\.1 405 .*https/s);
  assert.match(await get('CONNECT [::1]:443 HTTP/1.1'), /^HTTP\/1\.1 400/);
  assert.match(await get('CONNECT allowed.test:0 HTTP/1.1'), /^HTTP\/1\.1 400/);
  assert.match(await get('CONNECT allowed.test:99999 HTTP/1.1'), /^HTTP\/1\.1 400/);
  assert.match(await get('CONNECT 2130706433:443 HTTP/1.1'), /^HTTP\/1\.1 400/);
  assert.match(await get('CONNECT 1.2.3:443 HTTP/1.1'), /^HTTP\/1\.1 400/);
  assert.match(await get('CONNECT allowed.test HTTP/1.1'), /^HTTP\/1\.1 400/);
  assert.match(await get('GET /healthz HTTP/1.1'), /^HTTP\/1\.1 200 .*ok test-1/s);
  assert.equal(r.seen.upstream, 0);
  assert.deepEqual(r.refused(), [], 'what is not a request for a host is not an ask');
});

test('no policy allows nothing, and a policy that changes cuts the tunnels it no longer allows', async (t) => {
  const r = await rig(t, '');
  assert.equal((await connectVia(r, `allowed.test:${r.upstreamPort}`)).status, 403);
  assert.equal(r.requests().at(-1).reason, 'no-policy');

  const r2 = await rig(t, POLICY);
  const c = await connectVia(r2, `allowed.test:${r2.upstreamPort}`);
  const tunnel = tls.connect({ socket: c.socket, servername: 'allowed.test', rejectUnauthorized: false });
  tunnel.on('error', () => {});
  c.socket.resume();
  await new Promise((res) => tunnel.once('secureConnect', res));
  assert.equal(r2.proxy.tunnels.size, 1);
  // Narrowed to something else: the tunnel is cut.
  fs.writeFileSync(r2.policy, `${HEADER}mode narrowed\nname other.test\n`);
  r2.proxy.reload();
  await new Promise((res) => (c.socket.destroyed ? res() : c.socket.once('close', res)));
  assert.equal(r2.proxy.tunnels.size, 0);
  assert.ok(r2.requests().some((l) => l.decision === 'cut'));
  assert.equal((await connectVia(r2, `allowed.test:${r2.upstreamPort}`)).status, 403);
  // Off lets anything through, with no check of the name.
  fs.writeFileSync(r2.policy, `${HEADER}mode off\n`);
  r2.proxy.reload();
  const off = await connectVia(r2, `allowed.test:${r2.upstreamPort}`);
  assert.equal(off.status, 200);
  assert.ok((await handshake(off.socket, 'something.else.test')).data, 'off: no server name check');
});

test('the log is kept to a size', async (t) => {
  const r = await rig(t, POLICY);
  const f = path.join(path.dirname(r.policy), 'log', 'requests.log');
  fs.writeFileSync(f, 'x'.repeat(proxyMod.LIMITS.logBytes));
  assert.equal((await connectVia(r, 'unlisted.example:443')).status, 403);
  assert.ok(fs.existsSync(`${f}.1`) && fs.statSync(f).size < 1000);
});
