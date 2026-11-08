#!/usr/bin/env node
// Installs, updates or removes claude-bridge.
//   node scripts/setup.js                  show what would change
//   node scripts/setup.js --apply          install, or update to this folder's code
//   node scripts/setup.js remove           show what removing would change
//   node scripts/setup.js remove --apply   take it out of Claude's settings
// Install or update:
//   1. copies src/ and package.json to ~/.claude-bridge/app/<version> and makes it current;
//   2. writes the small launchers in ~/.claude-bridge/bin;
//   3. only when Claude's settings do not point at the launchers yet: backs up
//      ~/.claude.json and ~/.claude/settings.json, then adds the MCP server
//      (user scope, shared by every account on this computer) and the hooks.
// Sessions keep the server version they started with; hooks use the new one at once.
import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { LAUNCHERS, NAME, PERMISSION, launcherSource, mcpEntry, paths, withBridge, withoutBridge } from '../src/install.js';

const argv = process.argv.slice(2);
const apply = argv.includes('--apply');
const action = argv.includes('remove') ? 'remove' : 'install';

const repoDir = path.resolve(fileURLToPath(new URL('..', import.meta.url)));
const home = process.env.CLAUDE_BRIDGE_HOME || path.join(os.homedir(), '.claude-bridge'); // as bridgeHome() in src/store.js
const p = paths(home);
const configDir = process.env.CLAUDE_CONFIG_DIR || path.join(os.homedir(), '.claude');
const globalConfig = process.env.CLAUDE_CONFIG_DIR ? path.join(process.env.CLAUDE_CONFIG_DIR, '.claude.json') : path.join(os.homedir(), '.claude.json');
const settingsFile = path.join(configDir, 'settings.json');

const sha = (buf) => crypto.createHash('sha256').update(buf).digest('hex');
const readJson = (file) => (fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : {});
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

function writeAtomic(file, text) {
  const tmp = `${file}.claude-bridge.tmp`;
  fs.writeFileSync(tmp, text);
  fs.renameSync(tmp, file);
}

function writeJsonLike(file, data) {
  const old = fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : '{\n  "x": 1\n}\n';
  const indent = /\n( +|\t)"/.exec(old)?.[1] ?? '  ';
  const eol = old.includes('\r\n') ? '\r\n' : '\n';
  writeAtomic(file, JSON.stringify(data, null, indent).replace(/\n/g, eol) + eol);
}

// ---- the released copy ----

function sourceFiles() {
  const src = path.join(repoDir, 'src');
  return [...fs.readdirSync(src).filter((f) => f.endsWith('.js')).sort().map((f) => path.join('src', f)), 'package.json'];
}

function releaseName() {
  const hash = crypto.createHash('sha256');
  for (const f of sourceFiles()) hash.update(f).update(fs.readFileSync(path.join(repoDir, f)));
  const { version } = readJson(path.join(repoDir, 'package.json'));
  return `${version}-${hash.digest('hex').slice(0, 8)}`;
}

function currentRelease() {
  try {
    return fs.readFileSync(path.join(home, 'current'), 'utf8').trim();
  } catch {
    return null;
  }
}

function release(name) {
  const dir = path.join(home, 'app', name);
  if (!fs.existsSync(dir)) {
    const tmp = `${dir}.tmp-${process.pid}`;
    fs.rmSync(tmp, { recursive: true, force: true });
    for (const f of sourceFiles()) {
      fs.mkdirSync(path.dirname(path.join(tmp, f)), { recursive: true });
      fs.copyFileSync(path.join(repoDir, f), path.join(tmp, f));
    }
    fs.renameSync(tmp, dir);
  }
  fs.mkdirSync(path.join(home, 'bin'), { recursive: true });
  for (const [file, target] of Object.entries(LAUNCHERS)) {
    const at = path.join(home, 'bin', file);
    const text = launcherSource(target);
    if (!fs.existsSync(at) || fs.readFileSync(at, 'utf8') !== text) writeAtomic(at, text);
  }
  writeAtomic(path.join(home, 'current'), `${name}\n`);
  // Keep the current copy and the four newest others: running sessions may still use them.
  const all = fs
    .readdirSync(path.join(home, 'app'))
    .filter((n) => !n.includes('.tmp-'))
    .map((n) => ({ n, t: fs.statSync(path.join(home, 'app', n)).mtimeMs }))
    .sort((a, b) => b.t - a.t);
  for (const { n } of all.filter((x) => x.n !== name).slice(4)) {
    try {
      fs.rmSync(path.join(home, 'app', n), { recursive: true });
    } catch {}
  }
}

// ---- Claude's settings ----

function backup() {
  const d = new Date();
  const pad = (n) => String(n).padStart(2, '0');
  const stampText = `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}-${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
  const dir = path.join(home, 'backups', `${stampText}-before-${action}`);
  fs.mkdirSync(dir, { recursive: true });
  for (const file of [globalConfig, settingsFile]) {
    if (!fs.existsSync(file)) continue;
    const buf = fs.readFileSync(file);
    const to = path.join(dir, path.basename(file));
    fs.writeFileSync(to, buf);
    if (sha(fs.readFileSync(to)) !== sha(buf)) throw new Error(`The backup of ${file} does not match; nothing was changed.`);
  }
  return dir;
}

function claude(args) {
  return execFileSync('claude', args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
}

function hasClaudeCli() {
  try {
    claude(['--version']);
    return true;
  } catch {
    return false;
  }
}

const currentMcp = () => readJson(globalConfig).mcpServers?.[NAME] ?? null;
const mcpMatches = (entry, want) => !!entry && entry.command === want.command && same(entry.args, want.args);

// Writes the MCP entry through `claude mcp` when the CLI is there (it locks the
// file other sessions write too), else directly.
function setMcp(want) {
  const viaCli = hasClaudeCli();
  if (currentMcp()) {
    if (viaCli) claude(['mcp', 'remove', '--scope', 'user', NAME]);
    else {
      const j = readJson(globalConfig);
      delete j.mcpServers[NAME];
      writeJsonLike(globalConfig, j);
    }
  }
  if (!want) return;
  if (viaCli) claude(['mcp', 'add', '--scope', 'user', NAME, '--', want.command, ...want.args]);
  else {
    const j = readJson(globalConfig);
    j.mcpServers = { ...(j.mcpServers || {}), [NAME]: want };
    writeJsonLike(globalConfig, j);
  }
}

// ---- run ----

const settings = readJson(settingsFile);
const wantMcp = action === 'install' ? mcpEntry(p) : null;
const wantSettings = action === 'install' ? withBridge(settings, p) : withoutBridge(settings);
const mcpChange = action === 'install' ? !mcpMatches(currentMcp(), wantMcp) : !!currentMcp();
const settingsChange = !same(settings, wantSettings);
const name = releaseName();

if (action === 'install') {
  console.log(`claude-bridge ${name} for every Claude account on this computer:`);
  console.log(`- code: ${currentRelease() === name ? 'already current' : `copy to ${path.join(home, 'app', name)} and make it current (was ${currentRelease() || 'none'})`}`);
} else console.log('Remove claude-bridge from Claude\'s settings (its messages and notes stay in its folder):');
console.log(`- ${globalConfig}: ${mcpChange ? (wantMcp ? `MCP server "${NAME}" (user scope) -> ${wantMcp.command} ${wantMcp.args.join(' ')}` : `MCP server "${NAME}" taken out`) : 'no change'}`);
console.log(`- ${settingsFile}: ${settingsChange ? (action === 'install' ? `hooks SessionStart, UserPromptSubmit, PreToolUse (edits), Stop (wake-up) and permission "${PERMISSION}"` : 'its hooks and permission taken out') : 'no change'}`);
if (!apply) {
  console.log('\nNothing changed. Run again with --apply to do it.');
  process.exit(0);
}

if (action === 'install') release(name);
if (mcpChange || settingsChange) {
  console.log(`Backup of Claude's settings: ${backup()}`);
  if (mcpChange) setMcp(wantMcp);
  if (settingsChange) writeJsonLike(settingsFile, wantSettings);
}

const ok =
  (action === 'install' ? mcpMatches(currentMcp(), wantMcp) && currentRelease() === name : !currentMcp()) && same(readJson(settingsFile), wantSettings);
console.log(ok ? 'Done. New sessions get the bridge tools; hooks use the new code at once.' : 'Something did not stick: check the two files; the backup is above.');
process.exit(ok ? 0 : 1);
