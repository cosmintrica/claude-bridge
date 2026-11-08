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

// ---- a made-up conversation, as Claude Code writes them ----

// Made-up secrets for the masking tests, built from pieces so that no file
// holds anything shaped like a real key, token or password.
const ABC = 'abcdefghijklmnopqrstuvwxyz';
export const FAKE = {
  abc: ABC,
  apiKey: ['sk', 'ant', `${ABC}123456`].join('-'),
  github: ['ghp', `${ABC}0123456789`].join('_'),
  password: 'hunter2' + 'secret',
  passwordWord: 'pass' + 'word',
};

// A 1x1 PNG.
export const PNG ='iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==';

export function writeConversation(configDir, sessionId = 'c0ffee11-2222-3333-4444-555566667777') {
  const at = (s) => `2026-11-08T10:00:${String(s).padStart(2, '0')}Z`;
  const lines = [
    { type: 'custom-title', customTitle: 'Forum editor work', sessionId },
    { type: 'attachment', attachment: { type: 'session_context', context: { userEmail: 'private-person@example.test' } }, timestamp: at(0) },
    { type: 'user', message: { role: 'user', content: 'Fix the forum tests' }, timestamp: at(1), cwd: '/work/forum', gitBranch: 'feature/forum', sessionId },
    { type: 'assistant', message: { content: [{ type: 'tool_use', id: 't1', name: 'Bash', input: { command: 'npm test', description: 'Run the tests' } }] }, timestamp: at(2) },
    {
      type: 'user',
      message: { content: [{ type: 'tool_result', tool_use_id: 't1', is_error: true, content: `> forum@1.0.0 test\n# tests 12\n# pass 11\n# fail 1\nnot ok 7 - posts keep order\nAPI_KEY=${FAKE.apiKey}` }] },
      timestamp: at(3),
    },
    { type: 'assistant', message: { content: [{ type: 'tool_use', id: 't2', name: 'Edit', input: { file_path: '/work/forum/src/posts.js', old_string: 'a', new_string: 'b' } }] }, timestamp: at(4) },
    { type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: 't2', content: 'The file was updated.' }] }, timestamp: at(5) },
    { type: 'assistant', message: { content: [{ type: 'tool_use', id: 't3', name: 'mcp__Claude_Browser__computer', input: { action: 'screenshot' } }] }, timestamp: at(6) },
    {
      type: 'user',
      message: { content: [{ type: 'tool_result', tool_use_id: 't3', content: [{ type: 'text', text: 'Screenshot taken' }, { type: 'image', source: { type: 'base64', media_type: 'image/png', data: PNG } }] }] },
      timestamp: at(7),
    },
    {
      type: 'user',
      message: {
        role: 'user',
        content:
          'Another Claude session sent a message: <cross-session-message from="uds:x" from-session="local_x" from-name="Checkout session" from-mode="prompting">Are the forum tests green?</cross-session-message>',
      },
      timestamp: at(8),
    },
    { type: 'api-request-blob', message: { content: [{ type: 'text', text: 'DUPLICATE SHOULD NOT SHOW' }] } },
    { type: 'assistant', message: { content: [{ type: 'text', text: `Fixed: 12 of 12 tests pass. ${FAKE.passwordWord}: ${FAKE.password}` }] }, timestamp: at(9) },
  ];
  const dir = path.join(configDir, 'projects', '-work-forum');
  fs.mkdirSync(dir, { recursive: true });
  const file = path.join(dir, `${sessionId}.jsonl`);
  fs.writeFileSync(file, `${lines.map((l) => JSON.stringify(l)).join('\n')}\n`);
  return file;
}
