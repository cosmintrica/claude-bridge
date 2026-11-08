// The part that keeps messages, notes and claims.
import assert from 'node:assert/strict';
import test from 'node:test';
import { pathResource, taskResource } from '../src/resources.js';
import { BridgeError, LIVE_MS, MAX_MESSAGE, WAKE_GAP_MS, openStore } from '../src/store.js';
import { fakeRepoWithWorktree, join, tempDb } from './helpers.js';

test('a direct message waits until it is read, once, and survives a restart', () => {
  const file = tempDb();
  const s = openStore(file);
  const a = join(s, 'local_aaaa1111-0000', 'Alpha', 'alpha@');
  const b = join(s, 'local_bbbb2222-0000', 'Beta', 'beta@');
  const id = s.send({ from: a, to: b, body: 'Salut! Diacritice: ăâîșț ĂÂÎȘȚ' });
  assert.equal(s.unreadCount(b.key), 1);
  assert.equal(s.unreadCount(a.key), 0, 'the sender does not get its own message');
  const [m] = s.unread(b.key);
  assert.equal(m.id, id);
  assert.equal(m.body, 'Salut! Diacritice: ăâîșț ĂÂÎȘȚ');
  assert.equal(m.from_label, 'Alpha [aaaa11] (alpha@)');
  s.close();

  const again = openStore(file); // another process, or the next day
  assert.equal(again.unreadCount(b.key), 1, 'still unread after reopening the file');
  again.markRead(b.key, [id]);
  assert.equal(again.unreadCount(b.key), 0);
  again.markRead(b.key, [id]); // reading twice changes nothing
  assert.equal(again.recent(b.key).length, 1, 'history keeps read messages');
  assert.equal(again.recent(a.key).length, 1, 'the sender sees it in its history');
  again.close();
});

test('a message to a closed session waits for it to come back', () => {
  const s = openStore(tempDb());
  const a = join(s, 'local_aaaa', 'Alpha');
  const b = join(s, 'local_bbbb', 'Beta');
  s.closeSession(b.key);
  s.send({ from: a, to: s.session(b.key), body: 'for later' });
  join(s, 'local_bbbb', 'Beta'); // its bridge starts again
  assert.deepEqual(s.unread(b.key).map((m) => m.body), ['for later']);
  s.close();
});

test('a message to everyone reaches the others, not the sender, and not sessions that joined later', () => {
  const s = openStore(tempDb());
  const t0 = Date.now();
  const a = join(s, 'local_a', 'Alpha', 'alpha@', t0);
  const b = join(s, 'local_b', 'Beta', 'beta@', t0);
  const id = s.send({ from: a, to: null, body: 'Do not push main for an hour.' }, t0 + 10);
  const c = join(s, 'local_c', 'Gamma', 'gamma@', t0 + 20);
  assert.deepEqual(s.unread(b.key).map((m) => m.id), [id]);
  assert.equal(s.unreadCount(a.key), 0);
  assert.equal(s.unreadCount(c.key), 0, 'joined after it was sent');
  s.markRead(b.key, [id]);
  assert.equal(s.unreadCount(b.key), 0, 'read by one session');
  const d = join(s, 'local_d', 'Delta', 'delta@', t0); // joined before: still unread for it
  assert.equal(s.unreadCount(d.key), 1);
  s.close();
});

test('sessions are found by [id], full id, name, or the start of one, and ambiguity is refused', () => {
  const s = openStore(tempDb());
  join(s, 'local_1a2b3c4d-1111', 'Forum: post editor');
  join(s, 'local_9f8e7d6c-2222', 'Forum: sections');
  join(s, 'f00dbabe-3333', 'Terminal work', 'term@');
  assert.equal(s.resolve('1a2b3c').key, 'local_1a2b3c4d-1111');
  assert.equal(s.resolve('Forum: post editor [1a2b3c]').key, 'local_1a2b3c4d-1111');
  assert.equal(s.resolve('forum: SECTIONS').key, 'local_9f8e7d6c-2222');
  assert.equal(s.resolve('f00dbabe-3333').key, 'f00dbabe-3333');
  assert.equal(s.resolve('terminal').key, 'f00dbabe-3333');
  assert.throws(() => s.resolve('Forum'), /several sessions/);
  assert.throws(() => s.resolve('nobody'), BridgeError);
  assert.throws(() => s.resolve(''), BridgeError);
  s.close();
});

test('empty, oversized and self-addressed messages are refused', () => {
  const s = openStore(tempDb());
  const a = join(s, 'local_a', 'Alpha');
  const b = join(s, 'local_b', 'Beta');
  assert.throws(() => s.send({ from: a, to: b, body: '   ' }), /empty/);
  assert.throws(() => s.send({ from: a, to: b, body: 'x'.repeat(MAX_MESSAGE + 1) }), /limit/);
  assert.throws(() => s.send({ from: a, to: a, body: 'hi' }), /you/);
  assert.equal(s.unreadCount(b.key), 0, 'nothing was stored');
  s.close();
});

test('wake-ups: only direct messages that ask for it, each once, with a gap between wake-ups', () => {
  const s = openStore(tempDb());
  const t0 = Date.now();
  const a = join(s, 'local_a', 'Alpha', 'alpha@', t0);
  const b = join(s, 'local_b', 'Beta', 'beta@', t0);
  s.send({ from: a, to: null, body: 'to everyone' }, t0);
  s.send({ from: a, to: b, body: 'no hurry', wake: false }, t0);
  assert.deepEqual(s.takeWake(b.key, t0), [], 'neither of those wakes anyone');

  const first = s.send({ from: a, to: b, body: 'please look' }, t0 + 1);
  assert.deepEqual(s.takeWake(b.key, t0 + 2).map((m) => m.id), [first]);
  assert.deepEqual(s.takeWake(b.key, t0 + 3), [], 'one message wakes once');

  const second = s.send({ from: a, to: b, body: 'and this' }, t0 + 4);
  assert.deepEqual(s.takeWake(b.key, t0 + 5), [], 'too soon after the last wake-up');
  assert.deepEqual(s.takeWake(b.key, t0 + 2 + WAKE_GAP_MS).map((m) => m.id), [second]);

  const third = s.send({ from: a, to: b, body: 'read before the wake-up' }, t0 + 3 * WAKE_GAP_MS);
  s.markRead(b.key, [third]);
  assert.deepEqual(s.takeWake(b.key, t0 + 4 * WAKE_GAP_MS), [], 'already read: no wake-up');
  s.close();
});

test('notes: replace, append with a stamp, version check, delete', () => {
  const s = openStore(tempDb());
  const r1 = s.writeNote({ name: 'Plan forum', text: 'Pasul 1: secțiuni', by: 'Alpha [aaaa11]' });
  assert.deepEqual([r1.version, s.readNote('plan forum').body], [1, 'Pasul 1: secțiuni'], 'names ignore case');
  const r2 = s.writeNote({ name: 'plan forum', text: 'Pasul 2: editor', mode: 'append', by: 'Beta [bbbb22]' });
  assert.equal(r2.version, 2);
  const lines = s.readNote('Plan forum').body.split('\n');
  assert.equal(lines[0], 'Pasul 1: secțiuni');
  assert.match(lines[1], /^\[\d\d-\d\d \d\d:\d\d Beta \[bbbb22\]\] Pasul 2: editor$/);
  assert.throws(() => s.writeNote({ name: 'Plan forum', text: 'stale', ifVersion: 1, by: 'Alpha' }), /version 2, not 1/);
  assert.equal(s.writeNote({ name: 'Plan forum', text: 'fresh', ifVersion: 2, by: 'Alpha' }).version, 3);
  assert.equal(s.listNotes().length, 1);
  assert.throws(() => s.writeNote({ name: '', text: 'x', by: 'Alpha' }), /name/);
  assert.throws(() => s.writeNote({ name: 'x', text: '  ', by: 'Alpha' }), /empty/);
  assert.equal(s.writeNote({ name: 'PLAN FORUM', mode: 'delete', by: 'Alpha' }).deleted, true);
  assert.equal(s.readNote('Plan forum'), null);
  s.close();
});

test('claims: all or nothing, release, folders cover their files, stale owners lose them', () => {
  const s = openStore(tempDb());
  const t0 = Date.now();
  const a = join(s, 'local_a', 'Alpha', 'alpha@', t0);
  const b = join(s, 'local_b', 'Beta', 'beta@', t0);
  const { main } = fakeRepoWithWorktree();
  const file = pathResource('src/app.js', main);
  const folder = pathResource('src/', main);
  const task = taskResource('Push   MAIN');

  assert.equal(s.claim({ owner: a, items: [file, task], note: 'editor' }, t0).ok, true);
  assert.equal(s.claim({ owner: a, items: [file] }, t0).ok, true, 'claiming your own again is fine');

  const clash = s.claim({ owner: b, items: [pathResource('src/other.js', main), taskResource('push main')] }, t0);
  assert.equal(clash.ok, false);
  assert.deepEqual(clash.conflicts.map((c) => c.claim.owner_key), ['local_a']);
  assert.equal(s.listClaims(t0).filter((c) => c.owner_key === 'local_b').length, 0, 'nothing of it was claimed');

  assert.equal(s.claim({ owner: b, items: [folder] }, t0).ok, false, 'a folder that holds a claimed file');
  assert.deepEqual(s.release({ owner: b, resources: [file.resource] }).length, 0, 'not yours to release');
  assert.deepEqual(s.release({ owner: a, resources: [file.resource] }).map((c) => c.label), [file.label]);
  assert.equal(s.claim({ owner: b, items: [folder] }, t0).ok, true);
  assert.equal(s.claim({ owner: a, items: [file] }, t0).ok, false, 'the folder covers the file now');

  // Beta's bridge stops checking in (the window was closed without a clean exit).
  const later = t0 + LIVE_MS + 1;
  join(s, 'local_a', 'Alpha', 'alpha@', later);
  assert.equal(s.listClaims(later).length, 1, 'only Alpha\'s task is still shown');
  assert.equal(s.claim({ owner: s.session('local_a'), items: [file] }, later).ok, true, 'a stale claim does not block');

  // force takes over another session's claim
  const c = join(s, 'local_c', 'Gamma', 'gamma@', later);
  const forced = s.release({ owner: c, resources: [task.resource], force: true });
  assert.deepEqual(forced.map((x) => x.owner_key), ['local_a']);
  s.close();
});

test('claims end with a clean exit and after their minutes', () => {
  const s = openStore(tempDb());
  const t0 = Date.now();
  const a = join(s, 'local_a', 'Alpha', 'alpha@', t0);
  const b = join(s, 'local_b', 'Beta', 'beta@', t0);
  s.claim({ owner: a, items: [taskResource('deploy')] }, t0);
  s.claim({ owner: b, items: [taskResource('migrations')], minutes: 1 }, t0);
  s.closeSession(a.key, t0);
  assert.deepEqual(s.listClaims(t0).map((c) => c.label), ['migrations']);
  assert.deepEqual(s.listClaims(t0 + 61_000), []);
  s.close();
});

test('the same file in two worktrees of one repository is one claim', () => {
  const { main, wt } = fakeRepoWithWorktree();
  const inMain = pathResource('src/app.js', main);
  const inWorktree = pathResource('src/app.js', wt);
  assert.equal(inMain.resource, inWorktree.resource);
  assert.equal(inMain.label, 'repo/src/app.js');
  assert.equal(pathResource('src', wt).kind, 'folder');
  assert.ok(pathResource('src', wt).resource.endsWith('/'));
  if (process.platform === 'win32') {
    assert.equal(pathResource('SRC\\App.js', main).resource, inMain.resource, 'Windows paths ignore case and slashes');
  }
});
