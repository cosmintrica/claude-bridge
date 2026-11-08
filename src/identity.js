// Who is this bridge process talking for? Claude Code starts one bridge
// process per session and passes its own details in the environment; the
// session's record in ~/.claude/sessions/<pid>.json adds the name and state.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { findRepo } from './resources.js';
import { shortId } from './store.js';

export function claudeConfigDir(env = process.env) {
  return env.CLAUDE_CONFIG_DIR || path.join(os.homedir(), '.claude');
}

export function isAlive(pid) {
  if (!pid || pid <= 1) return false;
  try {
    process.kill(pid, 0);
    return true;
  } catch (e) {
    return e.code === 'EPERM';
  }
}

// Claude Code's own record of a running session: name, folder, busy or idle.
// Only the .json files are read, never anything else in that folder.
export function readSessionRecord(pid, env = process.env) {
  if (!pid) return null;
  try {
    return JSON.parse(fs.readFileSync(path.join(claudeConfigDir(env), 'sessions', `${pid}.json`), 'utf8'));
  } catch {
    return null;
  }
}

export function runningSessionRecords(env = process.env) {
  const dir = path.join(claudeConfigDir(env), 'sessions');
  let names = [];
  try {
    names = fs.readdirSync(dir).filter((n) => /^\d+\.json$/.test(n));
  } catch {
    return [];
  }
  return names
    .map((n) => readSessionRecord(Number.parseInt(n, 10), env))
    .filter((r) => r && isAlive(r.pid));
}

// The account's e-mail without the domain, e.g. "work@". Claude Desktop passes
// it to its sessions; a terminal session falls back to the CLI's own sign-in
// (a Desktop session never does: that sign-in may be another account).
export function accountLabel(env = process.env, entrypoint = env.CLAUDE_CODE_ENTRYPOINT) {
  let email = env.CLAUDE_CODE_USER_EMAIL;
  if (!email && entrypoint !== 'claude-desktop') {
    const file = env.CLAUDE_CONFIG_DIR ? path.join(env.CLAUDE_CONFIG_DIR, '.claude.json') : path.join(os.homedir(), '.claude.json');
    try {
      email = JSON.parse(fs.readFileSync(file, 'utf8')).oauthAccount?.emailAddress;
    } catch {}
  }
  return email ? `${String(email).split('@')[0]}@` : 'unknown';
}

export function projectLabel(cwd) {
  const repo = cwd ? findRepo(cwd) : null;
  if (!repo) return cwd ? path.basename(cwd) : null;
  const main = path.basename(repo.main);
  return repo.root === repo.main ? main : `${main}/${path.basename(repo.root)}`;
}

export function entrypointLabel(entrypoint) {
  if (entrypoint === 'claude-desktop') return 'Desktop';
  if (entrypoint === 'cli') return 'terminal';
  if (entrypoint === 'sdk-cli') return 'terminal (headless)';
  return entrypoint || '?';
}

export function detectSelf(env = process.env, ppid = process.ppid) {
  const pid = Number(env.CLAUDE_PID) || ppid;
  const rec = readSessionRecord(pid, env) || {};
  const sessionId = env.CLAUDE_CODE_SESSION_ID || rec.sessionId || null;
  const host = env.CLAUDE_CODE_HOST_SESSION_ID || rec.hostSessionId || null;
  // Desktop sessions keep their record id (local_...) across restarts.
  const key = env.CLAUDE_BRIDGE_SESSION || host || sessionId || `pid-${pid}`;
  const cwd = rec.cwd || process.cwd();
  const entrypoint = env.CLAUDE_CODE_ENTRYPOINT || rec.entrypoint || null;
  return {
    key,
    short: shortId(key),
    sessionId,
    name: rec.name || env.CLAUDE_BRIDGE_NAME || null,
    account: accountLabel(env, entrypoint),
    entrypoint,
    cwd,
    project: projectLabel(cwd),
    pid,
  };
}
