// How a bridge process works out which session it serves.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { detectSelf } from '../src/identity.js';
import { tempDir } from './helpers.js';

function configWith(record, cliEmail) {
  const dir = tempDir();
  fs.mkdirSync(path.join(dir, 'sessions'));
  if (record) fs.writeFileSync(path.join(dir, 'sessions', `${record.pid}.json`), JSON.stringify(record));
  if (cliEmail) fs.writeFileSync(path.join(dir, '.claude.json'), JSON.stringify({ oauthAccount: { emailAddress: cliEmail } }));
  return dir;
}

test('a Desktop session: record id as key, name and folder from Claude Code\'s record, account from the app', () => {
  const work = tempDir();
  const dir = configWith({ pid: 4242, sessionId: 'cli-1', hostSessionId: 'local_abcdef12-0000', name: 'Forum editor', cwd: work, status: 'busy' }, 'terminal@example.test');
  const self = detectSelf({ CLAUDE_CONFIG_DIR: dir, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop', CLAUDE_CODE_USER_EMAIL: 'work@example.test', CLAUDE_CODE_SESSION_ID: 'cli-1' }, 4242);
  assert.deepEqual(
    [self.key, self.short, self.sessionId, self.name, self.account, self.cwd, self.pid],
    ['local_abcdef12-0000', 'abcdef', 'cli-1', 'Forum editor', 'work@', work, 4242],
  );
});

test('a Desktop session without the e-mail is "unknown", never the terminal\'s account', () => {
  const dir = configWith({ pid: 7, sessionId: 's', hostSessionId: 'local_1234567' }, 'terminal@example.test');
  assert.equal(detectSelf({ CLAUDE_CONFIG_DIR: dir, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' }, 7).account, 'unknown');
});

test('a terminal session: its session id as key, the CLI sign-in as account', () => {
  const dir = configWith({ pid: 99, sessionId: 'c0ffee00-1111', name: 'probe', cwd: tempDir() }, 'terminal@example.test');
  const self = detectSelf({ CLAUDE_CONFIG_DIR: dir, CLAUDE_CODE_ENTRYPOINT: 'cli' }, 99);
  assert.deepEqual([self.key, self.short, self.account, self.entrypoint], ['c0ffee00-1111', 'c0ffee', 'terminal@', 'cli']);
});

test('a hook, whose parent is a shell, finds its session by the id in its input', () => {
  const work = tempDir();
  const dir = configWith({ pid: process.pid, sessionId: 'sid-hook', hostSessionId: 'local_feedbeef-0000', name: 'Hooked', cwd: work }, null);
  const self = detectSelf({ CLAUDE_CONFIG_DIR: dir, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop', CLAUDE_CODE_USER_EMAIL: 'work@example.test' }, 1, { sessionId: 'sid-hook' });
  assert.deepEqual([self.key, self.name, self.pid, self.cwd], ['local_feedbeef-0000', 'Hooked', process.pid, work]);
});
