#!/usr/bin/env node
// The bridge from a terminal.
//   node src/cli.js who | claims | notes | note <name> | messages [count] | handoffs
//       Look only: these never send or change anything.
//   node src/cli.js doctor
//       Check that everything is in place and healthy.
//   node src/cli.js tool <tool> [key=value ... | '{"json":"args"}']
//       Run one bridge tool as the Claude Code session this command runs in
//       (from its Bash or PowerShell tool). For sessions that started before
//       the bridge was installed and so have no bridge tools of their own.
//       Example: node src/cli.js tool send_message to=abc123 "text=Hello"
// Once installed, ~/.claude-bridge/bin/bridge.mjs runs this file.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { LIVE_MS, SCHEMA_VERSION, bridgeHome, dbPath, openStore } from './store.js';
import { NAME, PERMISSION, bridgeHooks, mcpEntry, paths } from './install.js';
import { claudeConfigDir } from './identity.js';
import { claimsText, handoffsText, isListening, messageText, noteText, notesText, whoText } from './views.js';

const [cmd = 'who', arg, ...rest] = process.argv.slice(2);

const NUMBERS = new Set(['limit', 'minutes', 'reply_to', 'if_version', 'id']);
const LISTS = new Set(['files', 'tasks']);

function parseArgs(parts) {
  if (parts.length === 1 && parts[0].trim().startsWith('{')) return JSON.parse(parts[0]);
  const out = {};
  for (const part of parts) {
    const i = part.indexOf('=');
    if (i < 1) throw new Error(`"${part}" is not key=value`);
    const key = part.slice(0, i);
    const raw = part.slice(i + 1);
    let value = raw;
    if (raw === 'true' || raw === 'false') value = raw === 'true';
    else if (NUMBERS.has(key)) value = Number(raw);
    if (LISTS.has(key)) out[key] = [...(out[key] || []), raw];
    else out[key] = value;
  }
  return out;
}

function doctor() {
  const lines = [];
  const check = (ok, text) => lines.push(`${ok ? 'OK  ' : 'FIX '} ${text}`);
  const [major, minor] = process.versions.node.split('.').map(Number);
  check(major > 22 || (major === 22 && minor >= 13), `Node.js ${process.versions.node} (needs 22.13 or newer)`);

  const home = bridgeHome();
  let current = null;
  try {
    current = fs.readFileSync(path.join(home, 'current'), 'utf8').trim();
  } catch {}
  check(!!current && fs.existsSync(path.join(home, 'app', current, 'src', 'server.js')), `installed code: ${current || 'none'} (${path.join(home, 'app')})`);
  const p = paths(home);
  const launchers = ['server.mjs', 'hook.mjs', 'bridge.mjs'].filter((f) => fs.existsSync(path.join(home, 'bin', f)));
  check(launchers.length === 3, `launchers in ${path.join(home, 'bin')}: ${launchers.length} of 3`);

  const globalConfig = process.env.CLAUDE_CONFIG_DIR ? path.join(process.env.CLAUDE_CONFIG_DIR, '.claude.json') : path.join(os.homedir(), '.claude.json');
  let mcp = null;
  let settings = {};
  try {
    mcp = JSON.parse(fs.readFileSync(globalConfig, 'utf8')).mcpServers?.[NAME] ?? null;
  } catch {}
  try {
    settings = JSON.parse(fs.readFileSync(path.join(claudeConfigDir(), 'settings.json'), 'utf8'));
  } catch {}
  const want = mcpEntry(p);
  check(!!mcp && mcp.command === want.command && JSON.stringify(mcp.args) === JSON.stringify(want.args), `MCP server "${NAME}" in ${globalConfig} (user scope, every account)`);
  for (const [event, entry] of Object.entries(bridgeHooks(p))) {
    const have = (settings.hooks?.[event] || []).some((e) => (e.hooks || []).some((h) => h.command === entry.hooks[0].command));
    check(have, `hook ${event}`);
  }
  check((settings.permissions?.allow || []).includes(PERMISSION), `permission ${PERMISSION}`);

  if (!fs.existsSync(dbPath())) {
    check(false, 'storage: not created yet (it appears when the first session starts)');
  } else {
    const store = openStore();
    const integrity = store.db.prepare('PRAGMA quick_check').get();
    check(Object.values(integrity)[0] === 'ok', `storage ${dbPath()}: ${Object.values(integrity)[0]}`);
    const version = store.db.prepare('PRAGMA user_version').get().user_version;
    check(version === SCHEMA_VERSION, `storage version ${version} (this code: ${SCHEMA_VERSION})`);
    const now = Date.now();
    const live = store.liveSessions(now);
    const count = (sql) => store.db.prepare(sql).get().n;
    const size = ['', '-wal'].reduce((n, s) => n + (fs.existsSync(dbPath() + s) ? fs.statSync(dbPath() + s).size : 0), 0);
    lines.push(
      `     ${live.length} active session(s) (${live.filter((r) => r.via === 'mcp').length} with bridge tools, ${live.filter(isListening).length} listening for wake-ups), ` +
        `${count('SELECT COUNT(*) AS n FROM messages')} message(s), ${count('SELECT COUNT(*) AS n FROM notes')} note(s), ` +
        `${store.listClaims(now).length} claim(s), ${store.listHandoffs().length} open handoff(s), ${(size / 1024).toFixed(0)} KB`,
    );
    const stale = store.listSessions({ since: now - 24 * 3600_000 }).filter((r) => !store.isLive(r, now) && r.closed_at == null && now - r.last_seen > LIVE_MS);
    if (stale.length) lines.push(`     ${stale.length} session(s) stopped checking in without closing (closed windows or a crash); they drop out by themselves.`);
  }
  return lines.join('\n');
}

if (cmd === 'tool') {
  if (!process.env.CLAUDE_CODE_SESSION_ID && !process.env.CLAUDE_BRIDGE_SESSION) {
    console.log('Run "tool" from inside a Claude Code session (its Bash or PowerShell tool).');
    process.exit(1);
  }
  let args;
  try {
    args = parseArgs(rest);
  } catch (e) {
    console.log(`Arguments: ${e.message}. Use key=value pairs or one JSON object.`);
    process.exit(1);
  }
  const { createBridge } = await import('./bridge.js');
  const r = await createBridge({ via: 'terminal' }).call(arg, args);
  // Screenshots from read_session go to files a session can open with its Read tool.
  const shots = path.join(bridgeHome(), 'images');
  let n = 0;
  for (const c of r.content) {
    if (c.type === 'text') console.log(c.text);
    else if (c.type === 'image') {
      fs.mkdirSync(shots, { recursive: true });
      for (const old of fs.readdirSync(shots)) {
        const f = path.join(shots, old);
        if (Date.now() - fs.statSync(f).mtimeMs > 24 * 3600_000) fs.rmSync(f, { force: true });
      }
      const ext = c.mimeType === 'image/jpeg' ? 'jpg' : c.mimeType === 'image/webp' ? 'webp' : 'png';
      const file = path.join(shots, `${Date.now()}-${++n}.${ext}`);
      fs.writeFileSync(file, Buffer.from(c.data, 'base64'));
      console.log(`(saved as ${file.replace(/\\/g, '/')}; open it with your Read tool to see it)`);
    }
  }
  process.exit(r.isError ? 1 : 0);
}

if (cmd === 'doctor') {
  console.log(doctor());
  process.exit(0);
}

if (!fs.existsSync(dbPath())) {
  console.log('The bridge has not run on this computer yet.');
  process.exit(0);
}
const store = openStore();
let out;
if (cmd === 'who') out = whoText(store);
else if (cmd === 'claims') out = claimsText(store);
else if (cmd === 'notes') out = notesText(store);
else if (cmd === 'handoffs') out = handoffsText(store.listHandoffs({ all: true }));
else if (cmd === 'note') {
  const note = arg && store.readNote(arg);
  out = note ? noteText(note) : `No note "${arg ?? ''}".`;
} else if (cmd === 'messages') {
  const rows = store.st('SELECT * FROM messages ORDER BY id DESC LIMIT ?').all(Number(arg) || 20).reverse();
  out = rows.length ? rows.map((m) => messageText(m, null)).join('\n\n') : 'No messages yet.';
} else out = 'Usage: node src/cli.js who | claims | notes | note <name> | messages [count] | handoffs | doctor | tool <tool> [key=value ...]';
console.log(out);
