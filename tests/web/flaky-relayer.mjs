// A relayer that quotes but never submits, for failover tests: GET requests
// (info) are forwarded to a real relayer, POSTs answer 503.
// Usage: node flaky-relayer.mjs LISTEN_PORT TARGET_URL
import http from 'node:http';

const [port, target] = process.argv.slice(2);
if (!port || !target) { console.error('usage: flaky-relayer.mjs PORT TARGET'); process.exit(2); }
let posts = 0;
http.createServer(async (req, res) => {
  res.setHeader('Access-Control-Allow-Origin', '*');
  res.setHeader('Access-Control-Allow-Headers', 'Content-Type');
  if (req.method === 'OPTIONS') { res.writeHead(204); res.end(); return; }
  if (req.method === 'POST') {
    posts++;
    console.log(`refused POST ${req.url} (#${posts})`);
    res.writeHead(503, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ error: 'overloaded (test relayer)' }));
    return;
  }
  try {
    const r = await fetch(target + req.url);
    res.writeHead(r.status, { 'Content-Type': 'application/json' });
    res.end(await r.text());
  } catch (err) {
    res.writeHead(502); res.end();
  }
}).listen(Number(port), '127.0.0.1', () => console.log(`flaky relayer on :${port} -> ${target}`));
