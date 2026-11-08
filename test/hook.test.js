// The hooks: joining the bridge, what a session learns at start, the unread
// notice, the edit guard, and the background wait that wakes an idle session.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import { pathResource, taskResource } from '../src/resources.js';
import { openStore } from '../src/store.js';
import { fakeRepoWithWorktree, join, tempDir } from './helpers.js';

const hookPath = fileURLToPath(new URL('../src/hook.js', import.meta.url));
const cleanEnv = Object.fromEntries(Object.entries(process.env).filter(([k]) => !/^(CLAUDE|ANTHROPIC|MCP_)/i.test(k)));

function hook(mode, input, env) {
  const child = spawn(process.execPath, ['--disable-warning=ExperimentalWarning', hookPath, mode], { env: { ...cleanEnv, ...env } });
  let stdout = '';
  let stderr = '';
  child.stdout.on('data', (d) => (stdout += d));
  child.stderr.on('data', (d) => (stderr += d));
  child.stdin.end(JSON.stringify(input));
  const done = new Promise((resolve) => child.on('exit', (code) => resolve({ code, stdout, stderr })));
  return { child, done };
}

function setup() {
  const home = tempDir();
  const s = openStore(path.join(home, 'bridge.db'));
  const a = join(s, 'local_a1', 'Alpha', 'alpha@', Date.now(), { sessionId: 'sid-a', pid: process.pid, via: 'mcp' });
  const b = join(s, 'local_b2', 'Beta', 'beta@', Date.now(), { sessionId: 'sid-b', pid: process.pid, via: 'mcp' });
  const env = {
    CLAUDE_BRIDGE_HOME: home,
    CLAUDE_CONFIG_DIR: path.join(home, 'claude-config'),
    CLAUDE_CODE_ENTRYPOINT: 'claude-desktop',
    CLAUDE_PID: String(process.pid),
  };
  return { home, s, a, b, env };
}

test('guard: refuses to edit a file another active session claimed, allows its owner', async () => {
  const { s, a, env } = setup();
  const { main, wt } = fakeRepoWithWorktree();
  s.claim({ owner: a, items: [pathResource('src/app.js', main)], note: 'new editor' });
  const other = await hook('guard', { session_id: 'sid-b', cwd: wt, tool_name: 'Edit', tool_input: { file_path: path.join(wt, 'src', 'app.js') } }, env).done;
  assert.equal(other.code, 0);
  const out = JSON.parse(other.stdout).hookSpecificOutput;
  assert.equal(out.permissionDecision, 'deny');
  assert.match(out.permissionDecisionReason, /repo\/src\/app\.js is claimed by another session, Alpha \[a1\] \(alpha@\), since \d\d:\d\d \(new editor\)/);
  const owner = await hook('guard', { session_id: 'sid-a', cwd: main, tool_input: { file_path: 'src/app.js' } }, env).done;
  assert.deepEqual([owner.code, owner.stdout], [0, '']);
  const unclaimed = await hook('guard', { session_id: 'sid-b', cwd: main, tool_input: { file_path: 'src/free.js' } }, env).done;
  assert.deepEqual([unclaimed.code, unclaimed.stdout], [0, '']);
  const noBridge = await hook('guard', { session_id: 'x', cwd: main, tool_input: { file_path: 'src/app.js' } }, { CLAUDE_BRIDGE_HOME: tempDir() }).done;
  assert.deepEqual([noBridge.code, noBridge.stdout], [0, ''], 'no bridge yet: nothing happens');
  s.close();
});

test('start: the session learns who it is, who else works, open handoffs and unread messages', async () => {
  const { s, a, b, env } = setup();
  s.setStatus(a.key, 'Checkout form');
  s.claim({ owner: a, items: [taskResource('push main')] });
  s.createHandoff({ from: a, title: 'Search page tests', body: 'Next: finish them' });
  s.send({ from: a, to: b, body: 'hello' });
  const r = await hook('start', { session_id: 'sid-b', hook_event_name: 'SessionStart', source: 'startup' }, env).done;
  const text = JSON.parse(r.stdout).hookSpecificOutput.additionalContext;
  assert.match(text, /^claude-bridge: you are Beta \[b2\] on beta@/);
  assert.match(text, /- Alpha \[a1\] · alpha@ · demo · working on: Checkout form · claimed: push main/);
  assert.match(text, /#1 "Search page tests" · from Alpha \[a1\] \(alpha@\)/);
  assert.match(text, /You have 1 unread message/);
  s.close();
});

test('a session the bridge never saw joins through any hook, without bridge tools', async () => {
  const { s, a, env } = setup();
  const r = await hook('prompt', { session_id: 'sid-new', cwd: tempDir() }, { ...env, CLAUDE_CODE_HOST_SESSION_ID: 'local_c3c3c3c3-0000' }).done;
  assert.match(JSON.parse(r.stdout).hookSpecificOutput.additionalContext, /started before it was installed, so it has no bridge tools; use the bridge from your shell tool: "node .*cli\.js tool who"/, 'told once how to use the bridge');
  const row = s.session('local_c3c3c3c3-0000');
  assert.deepEqual([row.session_id, row.via, row.short], ['sid-new', 'hook', 'c3c3c3']);
  s.send({ from: a, to: row, body: 'can you see this?' });
  const notice = await hook('prompt', { session_id: 'sid-new' }, { ...env, CLAUDE_CODE_HOST_SESSION_ID: 'local_c3c3c3c3-0000' }).done;
  assert.match(JSON.parse(notice.stdout).hookSpecificOutput.additionalContext, /1 unread message .* Read them with node .*cli\.js tool read_messages/);
  assert.doesNotMatch(notice.stdout, /started before it was installed/, 'and only once');
  s.close();
});

test('stop: waits in the background and wakes the session when a direct message arrives', async () => {
  const { s, a, b, env } = setup();
  const waiter = hook('stop', { session_id: 'sid-b', hook_event_name: 'Stop' }, env);
  await new Promise((r) => setTimeout(r, 1500));
  assert.equal(waiter.child.exitCode, null, 'still waiting');
  assert.equal(s.waiterOf(b.key), waiter.child.pid);
  s.send({ from: a, to: b, body: 'Can you check the forum tests?' });
  const t0 = Date.now();
  const r = await waiter.done;
  assert.equal(r.code, 2, 'exit code 2 wakes the model');
  assert.ok(Date.now() - t0 < 5000, 'within a few seconds');
  assert.match(r.stderr, /1 new message for you .*\n#1 from Alpha \[a1\] \(alpha@\): Can you check the forum tests\?\nRead them in full with read_messages/);
  assert.equal(s.unreadCount(b.key), 1, 'still unread: the session reads it itself');
  s.close();
});

test('stop: a session without bridge tools is told how to answer from its terminal', async () => {
  const { s, a, env } = setup();
  const c = join(s, 'local_c3', 'Gamma', 'gamma@', Date.now(), { sessionId: 'sid-c', pid: process.pid, via: 'hook' });
  const waiter = hook('stop', { session_id: 'sid-c' }, env);
  await new Promise((r) => setTimeout(r, 1200));
  s.send({ from: a, to: c, body: 'ping' });
  const r = await waiter.done;
  assert.equal(r.code, 2);
  assert.match(r.stderr, /no bridge tools .* node .*cli\.js tool read_messages ; answer with: node .*cli\.js tool send_message to=<id>/);
  s.close();
});

test('stop: a newer wait replaces the older one; a message to everyone wakes no one', async () => {
  const { s, a, env } = setup();
  const first = hook('stop', { session_id: 'sid-b' }, env);
  await new Promise((r) => setTimeout(r, 800));
  const second = hook('stop', { session_id: 'sid-b' }, env);
  assert.equal((await first.done).code, 0, 'the older wait steps aside');
  s.send({ from: a, to: null, body: 'to everyone' });
  await new Promise((r) => setTimeout(r, 3000));
  assert.equal(second.child.exitCode, null, 'a message to everyone does not wake');
  second.child.kill();
  s.close();
});

test('stop: does nothing in headless runs, and ends once the session is gone', async () => {
  const { s, env } = setup();
  const headless = await hook('stop', { session_id: 'sid-b' }, { ...env, CLAUDE_CODE_ENTRYPOINT: 'sdk-cli' }).done;
  assert.equal(headless.code, 0);
  const t0 = Date.now();
  const gone = await hook('stop', { session_id: 'sid-b' }, { ...env, CLAUDE_PID: '999999' }).done;
  assert.equal(gone.code, 0);
  assert.ok(Date.now() - t0 < 6000, 'notices the session ended');
  s.close();
});
