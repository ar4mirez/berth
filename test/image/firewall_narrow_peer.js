// A neighbour of the org's container on its network, for firewall_narrow.sh: an echo server on
// 8000, a web server on 8001, and, as a client of the container's own listener on 9000 (TARGET),
// one connection it keeps open and a new one every half second. Those come in from outside, like a
// terminal's: the replies to them pass a narrow list.
const net = require('net');
const http = require('http');

net.createServer(c => { c.on('error', () => {}); c.pipe(c); }).listen(8000);
http.createServer((q, s) => s.end('peer')).listen(8001);

function dial(kind) {
  const c = net.connect(9000, process.env.TARGET);
  c.on('error', () => {});
  c.on('connect', () => c.write('hello\n'));
  c.on('data', () => {
    c.write(`acked ${kind}\n`);
    if (kind === 'new') c.end();
    else setTimeout(() => c.write('hello\n'), 200);
  });
  if (kind === 'kept') c.on('close', () => setTimeout(() => dial('kept'), 200));
}
if (process.env.TARGET) {
  dial('kept');
  setInterval(() => dial('new'), 500);
}
