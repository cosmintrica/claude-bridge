// One "session process" for the concurrency test: joins, sends messages to the
// receiver, then races for the same task claim. Prints what it got.
import { taskResource } from '../../src/resources.js';
import { openStore } from '../../src/store.js';

const [file, count, index] = process.argv.slice(2);
const store = openStore(file);
const me = store.upsertSession({ key: `local_writer-${index}`, name: `Writer ${index}`, account: `w${index}@` });
const receiver = store.session('local_receiver');
let sent = 0;
for (let i = 0; i < Number(count); i++) {
  store.send({ from: me, to: receiver, body: `message ${i} from writer ${index}` });
  store.writeNote({ name: 'log', text: `writer ${index} line ${i}`, mode: 'append', by: me.name });
  sent++;
}
const claimed = store.claim({ owner: me, items: [taskResource('the race')] }).ok;
store.close();
process.stdout.write(JSON.stringify({ sent, claimed }));
