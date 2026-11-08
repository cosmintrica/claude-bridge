import { spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { after } from 'node:test';

const dirs = [];
after(() => {
  for (const d of dirs) fs.rmSync(d, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 });
});

export function tempDir() {
  const d = fs.mkdtempSync(path.join(os.tmpdir(), 'claude-bridge-test-'));
  dirs.push(d);
  return d;
}

export function tempDb() {
  return path.join(tempDir(), 'bridge.db');
}

// A session as its bridge process would register it. Names and accounts are stand-ins.
export function join(store, key, name, account = 'alpha@', now = Date.now(), extra = {}) {
  return store.upsertSession({ key, name, account, entrypoint: 'claude-desktop', cwd: os.tmpdir(), project: 'demo', pid: null, ...extra }, now);
}

// A tiny git layout: a main checkout and one worktree of it.
export function fakeRepoWithWorktree() {
  const base = tempDir();
  const main = path.join(base, 'repo');
  const wt = path.join(base, 'repo-worktree');
  fs.mkdirSync(path.join(main, '.git', 'worktrees', 'wt1'), { recursive: true });
  fs.writeFileSync(path.join(main, '.git', 'worktrees', 'wt1', 'commondir'), '../..\n');
  fs.mkdirSync(path.join(main, 'src'), { recursive: true });
  fs.mkdirSync(path.join(wt, 'src'), { recursive: true });
  fs.writeFileSync(path.join(wt, '.git'), `gitdir: ${path.join(main, '.git', 'worktrees', 'wt1')}\n`);
  return { main, wt };
}

// ---- bridge server processes, as Claude Code would start them ----

const serverPath = fileURLToPath(new URL('../src/server.js', import.meta.url));
const cleanEnv = Object.fromEntries(Object.entries(process.env).filter(([k]) => !/^(CLAUDE|ANTHROPIC|MCP_)/i.test(k)));

export function startServer(env, cwd) {
  const child = spawn(process.execPath, ['--disable-warning=ExperimentalWarning', serverPath], { env: { ...cleanEnv, ...env }, cwd });
  let buf = '';
  let stderr = '';
  let nextId = 1;
  const waiting = new Map();
  child.stderr.on('data', (d) => (stderr += d));
  child.stdout.on('data', (d) => {
    buf += d;
    for (let i = buf.indexOf('\n'); i >= 0; i = buf.indexOf('\n')) {
      const line = buf.slice(0, i);
      buf = buf.slice(i + 1);
      if (!line.trim()) continue;
      const msg = JSON.parse(line);
      waiting.get(msg.id)?.(msg);
      waiting.delete(msg.id);
    }
  });
  const request = (method, params) =>
    new Promise((resolve) => {
      const id = nextId++;
      waiting.set(id, resolve);
      child.stdin.write(`${JSON.stringify({ jsonrpc: '2.0', id, method, params })}\n`);
    });
  const tool = async (name, args = {}) => {
    const r = await request('tools/call', { name, arguments: args });
    return r.result.content[0].text;
  };
  const close = () =>
    new Promise((resolve) => {
      child.on('exit', resolve);
      child.stdin.end();
    });
  return { request, tool, close, child, stderr: () => stderr };
}

export function sessionEnv(home, n, name, email) {
  return {
    CLAUDE_BRIDGE_HOME: home,
    CLAUDE_CONFIG_DIR: path.join(home, 'claude-config'),
    CLAUDE_CODE_HOST_SESSION_ID: `local_${n}${n}${n}${n}0000-0000-4000-8000-000000000000`,
    CLAUDE_CODE_SESSION_ID: `${n}${n}${n}${n}aaaa-0000-4000-8000-000000000000`,
    CLAUDE_CODE_USER_EMAIL: email,
    CLAUDE_CODE_ENTRYPOINT: 'claude-desktop',
    CLAUDE_PID: '999999',
    CLAUDE_BRIDGE_NAME: name,
  };
}
