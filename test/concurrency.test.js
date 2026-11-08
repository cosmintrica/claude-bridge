// Many sessions write at the same moment: nothing may be lost or doubled.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import { openStore } from '../src/store.js';
import { join, tempDb } from './helpers.js';

const writer = fileURLToPath(new URL('./fixtures/writer.js', import.meta.url));

function run(file, count, index) {
  return new Promise((resolve, reject) => {
    execFile(process.execPath, ['--disable-warning=ExperimentalWarning', writer, file, String(count), String(index)], (err, stdout, stderr) => {
      if (err) reject(new Error(`writer ${index}: ${stderr || err.message}`));
      else resolve(JSON.parse(stdout));
    });
  });
}

test('8 processes writing at once lose nothing, and exactly one wins a claim race', async () => {
  const file = tempDb();
  const s = openStore(file);
  join(s, 'local_receiver', 'Receiver', 'r@', Date.now() - 1000);
  s.close();

  const writers = 8;
  const each = 40;
  const results = await Promise.all(Array.from({ length: writers }, (_, i) => run(file, each, i)));

  assert.equal(results.reduce((n, r) => n + r.sent, 0), writers * each);
  assert.equal(results.filter((r) => r.claimed).length, 1, 'one claim wins, the others are refused');

  const check = openStore(file);
  const inbox = check.unread('local_receiver');
  assert.equal(inbox.length, writers * each, 'every message arrived');
  assert.equal(new Set(inbox.map((m) => m.body)).size, writers * each, 'no message doubled');
  for (let i = 0; i < writers; i++) {
    const mine = inbox.filter((m) => m.from_key === `local_writer-${i}`).map((m) => m.body);
    assert.deepEqual(mine, Array.from({ length: each }, (_, k) => `message ${k} from writer ${i}`), `writer ${i}'s messages keep their order`);
  }
  const log = check.readNote('log');
  assert.equal(log.version, writers * each, 'every append counted');
  assert.equal(log.body.split('\n').length, writers * each, 'every appended line kept');
  check.close();
});
