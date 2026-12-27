// Runs on a Bench. Opens a page in the Bench's own browser, gives it time like a person would, and prints what is there.
// Usage: node look.mjs URL [BROWSER]     Prints {"text", "html", "png"}.
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

const [url, browser = '/opt/chrome-headless-shell-linux64/chrome-headless-shell'] = process.argv.slice(2);
const profile = mkdtempSync(join(tmpdir(), 'look-'));
// The Bench's network filter signs all HTTPS again with its own certificate, which the browser doesn't know.
const chrome = spawn(browser, [
  '--headless', '--no-sandbox', '--ignore-certificate-errors', '--mute-audio', '--hide-scrollbars', '--window-size=1280,800',
  '--autoplay-policy=no-user-gesture-required', '--remote-debugging-port=0', `--user-data-dir=${profile}`, 'about:blank',
], { stdio: ['ignore', 'ignore', 'pipe'] });

function finish(code, message) {
  if (message) console.error(message);
  chrome.kill('SIGKILL');
  try { rmSync(profile, { recursive: true, force: true }); } catch {}
  process.exit(code);
}
setTimeout(() => finish(1, 'the browser took too long'), 50_000);
chrome.on('error', (e) => finish(1, e.message));
process.on('uncaughtException', (e) => finish(1, e.message)); // or the browser would stay behind

const address = await new Promise((found) => {
  let log = '';
  chrome.stderr.on('data', (chunk) => {
    const m = (log += chunk).match(/ws:\/\/([^/]+)\/devtools/);
    if (m) found(m[1]);
  });
});
let tab;
while (!tab) { // the browser answers a moment before its first tab is listed
  tab = (await (await fetch(`http://${address}/json/list`)).json()).find((t) => t.type === 'page');
  if (!tab) await sleep(100);
}
const socket = new WebSocket(tab.webSocketDebuggerUrl);
await new Promise((ok) => socket.addEventListener('open', ok, { once: true }));

const pending = new Map();
let last = 0;
function ask(method, params = {}) {
  return new Promise((ok) => {
    pending.set(++last, ok);
    socket.send(JSON.stringify({ id: last, method, params }));
  });
}
socket.addEventListener('message', ({ data }) => {
  const { id, method, result } = JSON.parse(data);
  if (method === 'Page.javascriptDialogOpening') ask('Page.handleJavaScriptDialog', { accept: true }); // an alert() would freeze the page
  pending.get(id)?.(result);
  pending.delete(id);
});
const read = async (expression) => (await ask('Runtime.evaluate', { expression, returnByValue: true }))?.result?.value ?? '';

await ask('Page.enable');
await ask('Page.navigate', { url });
await sleep(8_000);
// innerText leaves out what is hidden, so a "Loading" that has been hidden doesn't count.
for (let i = 0; i < 20; i++) {
  const text = (await read('document.body?.innerText ?? ""')).trim();
  if (text && !/^(loading|please wait)[\s.…]*$/i.test(text)) break;
  await sleep(1_000);
}
const text = await read('document.body?.innerText ?? ""');
const html = await read('document.documentElement?.outerHTML ?? ""');
const { data: png = '' } = (await ask('Page.captureScreenshot', { format: 'png' })) ?? {};
process.stdout.write(JSON.stringify({ text: text.slice(0, 20_000), html: html.slice(0, 200_000), png }), () => finish(0));
