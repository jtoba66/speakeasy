// A node RPC that accepts requests and never answers, for failover tests.
// CORS preflights succeed, so the browser really waits on the POST.
// Usage: node hanging-node.mjs LISTEN_PORT
import http from 'node:http';

const [port] = process.argv.slice(2);
if (!port) { console.error('usage: hanging-node.mjs PORT'); process.exit(2); }
let held = 0;
http.createServer((req, res) => {
  res.setHeader('Access-Control-Allow-Origin', '*');
  res.setHeader('Access-Control-Allow-Headers', 'Content-Type');
  if (req.method === 'OPTIONS') { res.writeHead(204); res.end(); return; }
  held++;
  console.log(`held ${req.method} ${req.url} (#${held})`);
}).listen(Number(port), '127.0.0.1', () => console.log(`hanging node on :${port}`));
