// What setup.js writes into Claude Code's settings: added once, removed cleanly,
// and nothing else touched.
import assert from 'node:assert/strict';
import test from 'node:test';
import { PERMISSION, hookCommand, launcherSource, mcpEntry, paths, withBridge, withoutBridge } from '../src/install.js';

const p = paths('/home/someone/.claude-bridge', '/usr/local/bin/node');
const theirs = {
  permissions: { allow: ['Bash(git status)', 'mcp__other'], additionalDirectories: ['/x'] },
  hooks: { Stop: [{ hooks: [{ type: 'command', command: 'echo their own stop hook' }] }] },
  model: 'opus',
};

test('install adds four hooks and one permission, once, next to what is there', () => {
  const once = withBridge(theirs, p);
  const twice = withBridge(once, p);
  assert.deepEqual(twice, once, 'running it again changes nothing');
  assert.equal(once.model, 'opus');
  assert.deepEqual(once.permissions.allow, ['Bash(git status)', 'mcp__other', PERMISSION]);
  assert.deepEqual(Object.keys(once.hooks).sort(), ['PreToolUse', 'SessionStart', 'Stop', 'UserPromptSubmit']);
  assert.equal(once.hooks.Stop.length, 2, 'their own Stop hook stays');
  assert.equal(once.hooks.Stop[0].hooks[0].command, 'echo their own stop hook');
  const stop = once.hooks.Stop[1].hooks[0];
  assert.deepEqual(
    [stop.asyncRewake, stop.command],
    [true, '/usr/local/bin/node --disable-warning=ExperimentalWarning /home/someone/.claude-bridge/bin/hook.mjs stop; exit $LASTEXITCODE'],
  );
  assert.match(stop.rewakeSummary, /^claude-bridge: /, 'no "Stop hook blocking error" label on a wake-up');
  assert.equal(once.hooks.PreToolUse[0].matcher, 'Edit|Write|MultiEdit|NotebookEdit');
  assert.match(once.hooks.SessionStart[0].hooks[0].command, /hook\.mjs start; exit \$LASTEXITCODE$/);
});

test('remove gives back exactly the settings from before, also from an older install', () => {
  assert.deepEqual(withoutBridge(withBridge(theirs, p)), theirs);
  assert.deepEqual(withoutBridge(withBridge({}, p)), {});
  assert.deepEqual(withoutBridge(theirs), theirs, 'nothing to remove');
  const older = structuredClone(theirs);
  older.hooks.Stop.push({ hooks: [{ type: 'command', command: 'node --disable-warning=ExperimentalWarning C:/x/claude-bridge/src/hook.js stop; exit $LASTEXITCODE', asyncRewake: true }] });
  assert.deepEqual(withoutBridge(older), theirs, 'hooks of the first version (src/hook.js) are found too');
  assert.equal(withBridge(older, p).hooks.Stop.length, 2, 'an update replaces them instead of adding a second set');
});

test('commands carry no quotes, so PowerShell, Git Bash and sh read them alike', () => {
  const w = paths('C:\\Users\\someone\\.claude-bridge', 'C:\\Program Files\\nodejs\\node.exe');
  assert.equal(hookCommand(w, 'guard'), 'node --disable-warning=ExperimentalWarning C:/Users/someone/.claude-bridge/bin/hook.mjs guard; exit $LASTEXITCODE');
  assert.deepEqual(mcpEntry(w), {
    type: 'stdio',
    command: 'C:/Program Files/nodejs/node.exe',
    args: ['--disable-warning=ExperimentalWarning', 'C:/Users/someone/.claude-bridge/bin/server.mjs'],
    env: {},
  });
  assert.deepEqual(withoutBridge(withBridge(theirs, w)), theirs, 'and they are still found for removal');
});

test('a launcher runs the current version of its file', () => {
  const src = launcherSource('hook.js');
  assert.match(src, /readFileSync\(path\.join\(home, 'current'\)/);
  assert.match(src, /path\.join\(home, 'app', version, 'src', 'hook\.js'\)/);
});
