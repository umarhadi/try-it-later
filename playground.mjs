// Runs on a Bench, in the folder with the example. One page: the code of the example, a Run button, and what it really gives.
// Usage: node playground.mjs ABOUT.json     ABOUT is {"name", "repo", "say", "file", "command", "port"}.
import { spawn } from 'node:child_process';
import { copyFileSync, existsSync, readFileSync, readdirSync, statSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { extname } from 'node:path';

const about = JSON.parse(readFileSync(process.argv[2]));
const original = process.argv[2] + '.original'; // an edit is only for one run, even if the power goes during it
if (existsSync(original)) copyFileSync(original, about.file);
else copyFileSync(about.file, original);
const code = readFileSync(original, 'utf8');

const pictures = { '.png': 'image/png', '.jpg': 'image/jpeg', '.jpeg': 'image/jpeg', '.gif': 'image/gif', '.webp': 'image/webp', '.svg': 'image/svg+xml', '.html': 'text/html' };
const seen = () => new Map(readdirSync('.', { withFileTypes: true }).filter((f) => f.isFile() && pictures[extname(f.name).toLowerCase()] && f.name !== about.file)
  .map((f) => [f.name, statSync(f.name).mtimeMs]));

function run(text) {
  return new Promise((done) => {
    const before = seen();
    writeFileSync(about.file, text);
    const start = Date.now();
    const child = spawn('bash', ['-lc', about.command], { detached: true, stdio: ['ignore', 'pipe', 'pipe'] });
    let out = '', late = false;
    const add = (chunk) => { if (out.length < 100_000) out += chunk; };
    child.stdout.setEncoding('utf8').on('data', add);
    child.stderr.setEncoding('utf8').on('data', add);
    const kill = () => { try { process.kill(-child.pid, 'SIGKILL'); } catch {} };
    const timer = setTimeout(() => { late = true; kill(); }, 60_000);
    let over = false;
    const end = (exit) => {
      if (over) return;
      over = true;
      clearTimeout(timer);
      kill(); // whatever it left running
      copyFileSync(original, about.file);
      const files = [...seen()].filter(([name, when]) => before.get(name) !== when && statSync(name).size < 3_000_000).slice(0, 4)
        .map(([name]) => ({ name, type: pictures[extname(name).toLowerCase()], data: readFileSync(name, 'base64') }));
      done({ out, files, exit: late ? 'stopped after a minute' : exit, seconds: (Date.now() - start) / 1000 });
    };
    child.on('error', (e) => { out += e.message; end(1); });
    child.on('exit', (exit) => setTimeout(end, 200, exit)); // the last of its output may still be on its way
  });
}
let last = run(code); // one at a time, because they share the file
const first = last;

const page = `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title></title><style>
:root { color-scheme: light dark; --line: light-dark(#e4e1da, #35332f); --faint: light-dark(#6d6960, #9d988e); --box: light-dark(#fff, #1d1c1a); }
* { box-sizing: border-box; } body { margin: 0; min-height: 100vh; display: flex; flex-direction: column; gap: 14px; padding: 22px; background: light-dark(#fbfaf8, #151412); font: 15px/1.5 ui-sans-serif, system-ui, sans-serif; }
h1 { margin: 0; font-size: 24px; letter-spacing: -.02em; } p { margin: 0; } .faint { color: var(--faint); } a { color: inherit; }
main { flex: 1; display: grid; grid-template-columns: 1fr 1fr; gap: 14px; } section { display: flex; flex-direction: column; gap: 8px; min-width: 0; }
header, .bar { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 12px; } .bar { min-height: 36px; } .bar b { flex: 1; }
textarea, #out { flex: 1; min-height: 340px; width: 100%; margin: 0; padding: 14px; border: 1px solid var(--line); border-radius: 10px; background: var(--box); color: inherit; font: 13px/1.55 ui-monospace, Menlo, monospace; resize: none; overflow: auto; tab-size: 2; }
pre { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; font: inherit; } #out img { max-width: 100%; background: #fff; } #out iframe { width: 100%; height: 420px; border: 0; background: #fff; }
button { font: inherit; padding: 6px 14px; border: 1px solid var(--line); border-radius: 8px; background: none; color: inherit; cursor: pointer; } #run { background: #4a5bd4; border-color: #4a5bd4; color: #fff; } button:disabled { opacity: .5; }
@media (max-width: 760px) { main { grid-template-columns: 1fr; } }
</style><header><h1></h1><span id="say"></span></header>
<p class="faint">An example of <a id="repo" target="_blank" rel="noopener noreferrer"></a>, set up by an AI agent. Its authors didn't make this page.</p>
<main><section><div class="bar"><b id="file"></b><button id="reset">Reset</button><button id="run">Run</button></div><textarea id="code" spellcheck="false" aria-label="Code"></textarea></section>
<section><div class="bar"><b>What it gives</b><span class="faint" id="state" role="status"></span></div><div id="out"></div></section></main>
<script type="module">
const about = ABOUT, $ = (id) => document.getElementById(id);
document.title = document.querySelector('h1').textContent = about.name;
$('say').textContent = about.say; $('file').textContent = about.file; $('code').value = about.code;
$('repo').textContent = about.repo; $('repo').href = 'https://github.com/' + about.repo;
async function show(asked) {
  $('run').disabled = true; $('state').textContent = 'Running';
  try {
    const r = await (await asked).json(), out = document.createElement('pre');
    out.textContent = r.out || (r.files.length ? '' : 'It printed nothing.');
    $('out').replaceChildren(out, ...r.files.map((f) => {
      if (f.type === 'text/html') return Object.assign(document.createElement('iframe'), { title: f.name, sandbox: 'allow-scripts', srcdoc: new TextDecoder().decode(Uint8Array.from(atob(f.data), (c) => c.charCodeAt(0))) });
      return Object.assign(new Image(), { alt: f.name, src: 'data:' + f.type + ';base64,' + f.data });
    }));
    $('state').textContent = (r.exit === 0 ? 'Done' : typeof r.exit === 'number' ? 'Error ' + r.exit : r.exit ?? 'It crashed') + ', ' + r.seconds.toFixed(1) + ' s';
  } catch { $('state').textContent = "It didn't answer. Try again."; }
  $('run').disabled = false;
}
const run = () => show(fetch('run', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify($('code').value) }));
$('run').onclick = run;
$('reset').onclick = () => { $('code').value = about.code; run(); };
$('code').onkeydown = (e) => {
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !$('run').disabled) run();
};
show(fetch('first'));
</script></html>`.replace('ABOUT', () => JSON.stringify({ ...about, code }).replaceAll('<', '\\u003c'));

createServer(async (req, res) => {
  const json = (v) => res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(v));
  if (req.method === 'GET' && req.url === '/') return res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' }).end(page);
  if (req.method === 'GET' && req.url === '/first') return json(await first);
  // Another website can't send JSON here without asking first, and it is never told yes.
  if (req.method !== 'POST' || req.url !== '/run' || req.headers['content-type'] !== 'application/json') return res.writeHead(404).end();
  let body = '';
  for await (const chunk of req.setEncoding('utf8')) if ((body += chunk).length > 1_000_000) return res.writeHead(413).end();
  let text;
  try { text = JSON.parse(body); } catch {}
  if (typeof text !== 'string') return res.writeHead(400).end();
  last = last.then(() => run(text));
  json(await last);
}).listen(about.port, '0.0.0.0');
