#!/usr/bin/env node
// Adds claude-bridge to Claude Code's user settings, or takes it out again.
//   node scripts/setup.js                  show what "install" would change
//   node scripts/setup.js --apply          back up both files, then install
//   node scripts/setup.js remove           show what "remove" would change
//   node scripts/setup.js remove --apply   back up both files, then remove
// It changes two files shared by every Claude account on this computer:
//   ~/.claude.json           the MCP server, user scope (through `claude mcp`)
//   ~/.claude/settings.json  three hooks and one permission
// Sessions that are already running keep their old tools; new sessions get the bridge.
import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { NAME, PERMISSION, mcpCommand, paths, withBridge, withoutBridge } from '../src/install.js';
import { bridgeHome } from '../src/store.js';

const argv = process.argv.slice(2);
const apply = argv.includes('--apply');
const action = argv.includes('remove') ? 'remove' : 'install';

const repoDir = path.resolve(fileURLToPath(new URL('..', import.meta.url)));
const p = paths(repoDir);
const configDir = process.env.CLAUDE_CONFIG_DIR || path.join(os.homedir(), '.claude');
const globalConfig = process.env.CLAUDE_CONFIG_DIR ? path.join(process.env.CLAUDE_CONFIG_DIR, '.claude.json') : path.join(os.homedir(), '.claude.json');
const settingsFile = path.join(configDir, 'settings.json');

const sha = (buf) => crypto.createHash('sha256').update(buf).digest('hex');
const readJson = (file) => (fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : {});

function writeJsonLike(file, data) {
  const old = fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : '{\n  "x": 1\n}\n';
  const indent = /\n( +|\t)"/.exec(old)?.[1] ?? '  ';
  const eol = old.includes('\r\n') ? '\r\n' : '\n';
  const text = JSON.stringify(data, null, indent).replace(/\n/g, eol) + eol;
  const tmp = `${file}.claude-bridge.tmp`;
  fs.writeFileSync(tmp, text);
  fs.renameSync(tmp, file);
}

function backup() {
  const stamp = new Date().toISOString().replace(/[-:]/g, '').replace('T', '-').slice(0, 15);
  const dir = path.join(bridgeHome(), 'backups', `${stamp}-before-${action}`);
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

function setMcp(on) {
  const viaCli = hasClaudeCli();
  if (currentMcp()) {
    if (viaCli) claude(['mcp', 'remove', '--scope', 'user', NAME]);
    else {
      const j = readJson(globalConfig);
      delete j.mcpServers[NAME];
      writeJsonLike(globalConfig, j);
    }
  }
  if (!on) return;
  const [command, ...args] = mcpCommand(p);
  if (viaCli) claude(['mcp', 'add', '--scope', 'user', NAME, '--', command, ...args]);
  else {
    const j = readJson(globalConfig);
    j.mcpServers = { ...(j.mcpServers || {}), [NAME]: { type: 'stdio', command, args, env: {} } };
    writeJsonLike(globalConfig, j);
  }
}

const settings = readJson(settingsFile);
const next = action === 'install' ? withBridge(settings, p) : withoutBridge(settings);
const [command, ...args] = mcpCommand(p);

console.log(action === 'install' ? 'Install claude-bridge for every Claude account on this computer:' : 'Remove claude-bridge:');
console.log(`- ${globalConfig}: MCP server "${NAME}" (user scope) ${action === 'install' ? `-> ${command} ${args.join(' ')}` : 'taken out'}${currentMcp() ? ' (an entry is there now)' : ''}`);
console.log(`- ${settingsFile}: ${action === 'install' ? 'hooks Stop (wake-up), UserPromptSubmit (unread notice), PreToolUse on edits (claims), and permission' : 'its hooks and permission'} "${PERMISSION}"`);
if (!apply) {
  console.log('\nNothing changed. Run again with --apply to do it.');
  process.exit(0);
}

const dir = backup();
console.log(`\nBackup: ${dir}`);
setMcp(action === 'install');
writeJsonLike(settingsFile, next);

const ok = (action === 'install') === !!currentMcp() && JSON.stringify(readJson(settingsFile)) === JSON.stringify(next);
console.log(ok ? 'Done. New sessions get the bridge; running sessions keep what they had.' : 'Something did not stick: check the two files, the backup is above.');
process.exit(ok ? 0 : 1);
