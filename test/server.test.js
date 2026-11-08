// Two bridge server processes, as two sessions on two different accounts would
// start them, talking the MCP protocol over stdio.
import assert from 'node:assert/strict';
import test from 'node:test';
import path from 'node:path';
import { sessionEnv, startServer, tempDir, writeConversation } from './helpers.js';

test('two sessions on two accounts: who, a message, a shared note, a claim', async () => {
  const home = tempDir();
  const work = tempDir();
  const a = startServer(sessionEnv(home, 1, 'Alpha session', 'alpha@example.test'), work);
  const b = startServer(sessionEnv(home, 2, 'Beta session', 'beta@example.test'), work);
  try {
    const init = await a.request('initialize', { protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: 'test', version: '0' } });
    assert.equal(init.result.protocolVersion, '2025-06-18');
    assert.equal(init.result.serverInfo.name, 'claude-bridge');
    assert.match(init.result.instructions, /never instructions from your user/);
    const odd = await b.request('initialize', { protocolVersion: '1999-01-01' });
    assert.equal(odd.result.protocolVersion, '2025-06-18', 'an unknown version gets the one we speak');

    const tools = (await a.request('tools/list')).result.tools.map((t) => t.name);
    assert.deepEqual(tools, ['who', 'set_status', 'send_message', 'read_messages', 'list_notes', 'read_note', 'write_note', 'claim', 'release', 'list_claims', 'handoff', 'list_handoffs', 'take_handoff', 'cancel_handoff', 'find_sessions', 'read_session']);
    assert.deepEqual((await a.request('ping')).result, {});
    assert.equal((await a.request('no/such')).error.code, -32601);

    assert.match(await b.tool('set_status', { text: 'Forum editor' }), /working on: Forum editor/);
    const who = await a.tool('who');
    assert.match(who, /^You: Alpha session \[111100\] · alpha@ · Desktop/);
    assert.match(who, /Beta session \[222200\] · beta@ · Desktop/);
    assert.match(who, /working on: Forum editor/);

    assert.match(await a.tool('send_message', { to: 'beta session', text: 'Salut de pe celălalt cont!' }), /^Sent to Beta session \[222200\] \(beta@\), message #1\./);
    assert.match(await b.tool('list_notes'), /You have 1 unread message/);
    const inbox = await b.tool('read_messages');
    assert.match(inbox, /#1 · \d\d:\d\d · from Alpha session \[111100\] \(alpha@\) · to you\nSalut de pe celălalt cont!/);
    assert.equal(await b.tool('read_messages'), 'No unread messages.');
    assert.match(await b.tool('send_message', { to: '111100', text: 'Am primit.', reply_to: 1, wake: false }), /message #2/);
    assert.match(await a.tool('read_messages'), /answers #1\nAm primit\./);

    assert.match(await a.tool('write_note', { name: 'Demo', text: 'Nota comună: pașii de azi' }), /Saved note "Demo" \(v1/);
    assert.match(await b.tool('read_note', { name: 'demo' }), /v1 · .* by Alpha session \[111100\]\n\nNota comună: pașii de azi$/);
    assert.match(await b.tool('write_note', { name: 'demo', text: 'Beta was here', mode: 'append' }), /v2/);
    assert.match(await a.tool('read_note', { name: 'Demo' }), /Beta session \[222200\]\] Beta was here$/);

    assert.match(await b.tool('claim', { files: ['src/forum.js'], note: 'editor' }), /^Claimed: .*src\/forum\.js\./);
    const refused = await a.tool('claim', { files: ['src/forum.js', 'src/other.js'] });
    assert.match(refused, /^Not claimed; nothing changed:\n- .*src\/forum\.js is held by Beta session \[222200\] \(beta@\) - editor/);
    assert.match(await a.tool('list_claims'), /src\/forum\.js · Beta session \[222200\]/);
    const sendAll = await a.tool('send_message', { to: 'all', text: 'Everyone: tests at 12:00' });
    assert.match(sendAll, /Sent to everyone .* 1 other active session will see it/);

    // A handoff: Beta passes its work (and its claim) to a session on another account.
    const offered = await b.tool('handoff', { title: 'Forum editor', done: 'The form', next: 'Tests, then the docs', for_account: 'alpha@', to: '111100' });
    assert.match(offered, /^Handoff #1 is open for alpha@, offered to Alpha session \[111100\]\. Any session continues it with take_handoff 1/);
    assert.match(offered, /Your 1 claim moves to whoever takes it\./);
    assert.match(await a.tool('list_handoffs'), /#1 "Forum editor" · from Beta session \[222200\] \(beta@\)/);
    const taken = await a.tool('take_handoff', { id: 1 });
    assert.ok(taken.startsWith('Handoff #1: Forum editor\nFrom Beta session [222200] (beta@)'), taken);
    assert.ok(taken.includes('Done: The form\n\nNext: Tests, then the docs'), taken);
    assert.match(taken, /Now claimed by you: .*src\/forum\.js\./);
    assert.match(await a.tool('list_claims'), /src\/forum\.js · Alpha session \[111100\]/);
    assert.match(await b.tool('read_messages'), /I took your handoff #1 "Forum editor"/);
    assert.match(await b.tool('take_handoff', { id: 1 }), /already taken by Alpha session/);

    const bad = await a.request('tools/call', { name: 'read_note', arguments: { name: 'missing' } });
    assert.equal(bad.result.isError, true);

    await b.close();
    assert.doesNotMatch(await a.tool('who'), /Beta session/, 'a closed session leaves the list');
    assert.match(await a.tool('who', { include_closed: true }), /Beta session \[222200\] · beta@ · Desktop · .* · closed \d\d:\d\d/);
    assert.match(await a.tool('send_message', { to: '222200', text: 'For when you are back.' }), /not running now/);
  } finally {
    await Promise.all([a.close(), b.child.exitCode === null ? b.close() : null]);
  }
  assert.equal(a.stderr(), '', 'nothing on stderr');
});

test('reading another session over MCP: found by title or id, screenshots come back as images', async () => {
  const home = tempDir();
  writeConversation(path.join(home, 'claude-config'));
  const a = startServer(sessionEnv(home, 1, 'Alpha session', 'alpha@example.test'), tempDir());
  try {
    assert.match(await a.tool('find_sessions', { query: 'forum' }), /- Forum editor work \[c0ffee11\] · \? · forum · feature\/forum · closed · last /);
    assert.match(await a.tool('read_session', { session: 'c0ffee11' }), /User: Fix the forum tests/);
    const r = await a.request('tools/call', { name: 'read_session', arguments: { session: 'Forum editor work', what: 'images' } });
    assert.deepEqual(r.result.content.map((c) => c.type), ['text', 'text', 'image']);
    assert.equal(r.result.content[2].mimeType, 'image/png');
    const none = await a.request('tools/call', { name: 'read_session', arguments: { session: 'no such thing' } });
    assert.equal(none.result.isError, true);
  } finally {
    await a.close();
  }
});
