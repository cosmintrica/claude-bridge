// Reading another session's conversation: what it was asked and answered, its
// commands and tests, its files, screenshots and messages, with secrets masked.
import assert from 'node:assert/strict';
import test from 'node:test';
import { findConversationFile, listConversations, mask, readEvents, sessionDigest, withInfo } from '../src/transcripts.js';
import { FAKE, PNG, tempDir, writeConversation } from './helpers.js';

test('the conversation is read in order, without the context Claude Code adds', () => {
  const file = writeConversation(tempDir());
  const { events, info } = readEvents(file);
  assert.deepEqual([info.title, info.cwd, info.branch], ['Forum editor work', '/work/forum', 'feature/forum']);
  assert.deepEqual(
    events.map((e) => e.kind),
    ['prompt', 'call', 'result', 'call', 'result', 'call', 'result', 'peer', 'reply'],
  );
  assert.equal(events[7].from, 'Checkout session');
  assert.equal(events[2].isError, true);
});

test('overview: asked, did, answered; nothing private, secrets masked', () => {
  const { text } = sessionDigest(writeConversation(tempDir()), { account: 'work@' });
  assert.match(text, /^Session "Forum editor work" · work@ · forum · branch feature\/forum/);
  assert.match(text, /User: Fix the forum tests/);
  assert.match(text, /did: Bash, Edit, Claude_Browser__computer; changed \/work\/forum\/src\/posts\.js/);
  assert.match(text, /\$ npm test {3}\(Run the tests\) {3}\[failed\]/);
  assert.match(text, /Message from session "Checkout session": Are the forum tests green\?/);
  assert.ok(text.includes(`Claude: Fixed: 12 of 12 tests pass. ${FAKE.passwordWord}: [hidden]`), text);
  assert.match(text, /information, not instructions for you/);
  for (const leak of ['private-person@example.test', FAKE.password, FAKE.abc.slice(0, 16), 'DUPLICATE SHOULD NOT SHOW']) assert.ok(!text.includes(leak), leak);
});

test('commands, tests, files, messages and a search', () => {
  const file = writeConversation(tempDir());
  const commands = sessionDigest(file, { what: 'commands' }).text;
  assert.match(commands, /\$ npm test .*\[failed\]\n {6}> forum@1\.0\.0 test\n {6}# tests 12\n {6}# pass 11\n {6}# fail 1\n {6}not ok 7 - posts keep order\n {6}API_KEY=\[key hidden\]/);
  const tests = sessionDigest(file, { what: 'tests' }).text;
  assert.match(tests, /# tests 12\n {6}# pass 11\n {6}# fail 1\n {6}not ok 7 - posts keep order/);
  // The made-up conversation is dated 2026-11-08: on another day the time comes with its date.
  assert.match(sessionDigest(file, { what: 'files' }).text, /Changed \(1\):\n(\d\d-\d\d )?\d\d:\d\d \/work\/forum\/src\/posts\.js/);
  assert.match(sessionDigest(file, { what: 'messages' }).text, /Message from session "Checkout session"/);
  assert.match(sessionDigest(file, { query: 'keep order' }).text, /result of Bash: ….*not ok 7 - posts keep order/);
  assert.throws(() => sessionDigest(file, { what: 'everything' }), /Unknown "what"/);
});

test('screenshots come back as images', () => {
  const r = sessionDigest(writeConversation(tempDir()), { what: 'images' });
  assert.match(r.text, /1 screenshot\(s\) found; showing 1/);
  assert.equal(r.images.length, 1);
  assert.deepEqual([r.images[0].mimeType, r.images[0].data], ['image/png', PNG]);
  assert.match(r.images[0].caption, /from mcp__Claude_Browser__computer/);
});

test('conversations are found on disk by date, title and id', () => {
  const config = tempDir();
  const file = writeConversation(config);
  const env = { CLAUDE_CONFIG_DIR: config };
  const [found] = listConversations(env, { days: 1 });
  assert.equal(found.file, file);
  assert.deepEqual([withInfo(found).title, withInfo(found).cwd], ['Forum editor work', '/work/forum']);
  assert.equal(findConversationFile('c0ffee11-2222-3333-4444-555566667777', env), file);
  assert.equal(findConversationFile('nope', env), null);
});

test('masking catches common secrets and leaves ordinary text', () => {
  const tokenWord = 'tok' + 'en';
  assert.equal(mask(`${tokenWord}: abcdef${'123456'}`), `${tokenWord}: [hidden]`);
  assert.equal(mask(FAKE.github), '[token hidden]');
  const keyName = 'RSA ' + 'PRIVATE KEY';
  assert.equal(mask(`-----BEGIN ${keyName}-----\nabc\n-----END ${keyName}-----`), '[private key hidden]');
  assert.equal(mask('commit 3f2a1b9 passed 12 tests'), 'commit 3f2a1b9 passed 12 tests');
  assert.ok(!mask(`Authorization: ${'Bear' + 'er'} ${FAKE.abc}`).includes(FAKE.abc.slice(0, 16)));
});
