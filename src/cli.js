#!/usr/bin/env node
// Look at the bridge from a terminal. Read only: it never sends or changes anything.
//   node src/cli.js who | claims | notes | note <name> | messages [count]
import fs from 'node:fs';
import { dbPath, openStore } from './store.js';
import { claimsText, messageText, noteText, notesText, whoText } from './views.js';

const [cmd = 'who', arg] = process.argv.slice(2);
if (!fs.existsSync(dbPath())) {
  console.log('The bridge has not run on this computer yet.');
  process.exit(0);
}
const store = openStore();
let out;
if (cmd === 'who') out = whoText(store);
else if (cmd === 'claims') out = claimsText(store);
else if (cmd === 'notes') out = notesText(store);
else if (cmd === 'note') {
  const note = arg && store.readNote(arg);
  out = note ? noteText(note) : `No note "${arg ?? ''}".`;
} else if (cmd === 'messages') {
  const rows = store.st('SELECT * FROM messages ORDER BY id DESC LIMIT ?').all(Number(arg) || 20).reverse();
  out = rows.length ? rows.map((m) => messageText(m, null)).join('\n\n') : 'No messages yet.';
} else out = 'Usage: node src/cli.js who | claims | notes | note <name> | messages [count]';
console.log(out);
