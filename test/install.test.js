// What setup.js writes into Claude Code's settings: added once, removed cleanly,
// and nothing else touched.
import assert from 'node:assert/strict';
import test from 'node:test';
import { PERMISSION, hookCommand, paths, withBridge, withoutBridge } from '../src/install.js';

const p = paths('/home/someone/claude-bridge', '/usr/local/bin/node');
const theirs = {
  permissions: { allow: ['Bash(git status)', 'mcp__other'], additionalDirectories: ['/x'] },
  hooks: { Stop: [{ hooks: [{ type: 'command', command: 'echo their own stop hook' }] }] },
  model: 'opus',
};

test('install adds three hooks and one permission, once, next to what is there', () => {
  const once = withBridge(theirs, p);
  const twice = withBridge(once, p);
  assert.deepEqual(twice, once, 'running it again changes nothing');
  assert.equal(once.model, 'opus');
  assert.deepEqual(once.permissions.allow, ['Bash(git status)', 'mcp__other', PERMISSION]);
  assert.equal(once.hooks.Stop.length, 2, 'their own Stop hook stays');
  assert.equal(once.hooks.Stop[0].hooks[0].command, 'echo their own stop hook');
  const stop = once.hooks.Stop[1].hooks[0];
  assert.deepEqual([stop.asyncRewake, stop.command], [true, '/usr/local/bin/node --disable-warning=ExperimentalWarning /home/someone/claude-bridge/src/hook.js stop; exit $LASTEXITCODE']);
  assert.equal(once.hooks.PreToolUse[0].matcher, 'Edit|Write|MultiEdit|NotebookEdit');
  assert.match(once.hooks.UserPromptSubmit[0].hooks[0].command, /hook\.js prompt; exit \$LASTEXITCODE$/);
});

test('hook commands carry no quotes, so PowerShell, Git Bash and sh read them alike', () => {
  const w = paths('C:\\Tools\\claude-bridge', 'C:\\Program Files\\nodejs\\node.exe');
  assert.equal(hookCommand(w, 'guard'), 'node --disable-warning=ExperimentalWarning C:/Tools/claude-bridge/src/hook.js guard; exit $LASTEXITCODE');
  assert.deepEqual(withoutBridge(withBridge(theirs, w)), theirs, 'and they are still found for removal');
});

test('remove gives back exactly the settings from before', () => {
  assert.deepEqual(withoutBridge(withBridge(theirs, p)), theirs);
  assert.deepEqual(withoutBridge(withBridge({}, p)), {});
  assert.deepEqual(withoutBridge(theirs), theirs, 'nothing to remove');
});

test('Windows paths are written with forward slashes', () => {
  const w = paths('C:\\Tools\\claude-bridge', 'C:\\Program Files\\nodejs\\node.exe');
  assert.deepEqual(w, { node: 'C:/Program Files/nodejs/node.exe', server: 'C:/Tools/claude-bridge/src/server.js', hook: 'C:/Tools/claude-bridge/src/hook.js' });
});
