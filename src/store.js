// claude-bridge storage: one SQLite file shared by every session's bridge
// process and by the hooks. WAL mode plus a busy timeout keep many writers safe.
// Several versions of the bridge may run at once (a session keeps the version
// it started with), so schema changes are only ever additive.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';

export const LIVE_MS = 2 * 60_000; // a session is active if it checked in within 2 minutes
export const WAKE_GAP_MS = 30_000; // at most one wake-up every 30 s per session
export const MAX_WAKES_PER_HOUR = 30; // a circuit breaker for sessions that keep answering each other
export const MAX_MESSAGE = 20_000; // characters
export const MAX_NOTE = 200_000; // characters
export const KEEP_DAYS = 30; // old messages, closed sessions and finished handoffs go after this

export class BridgeError extends Error {}

export function bridgeHome(env = process.env) {
  return env.CLAUDE_BRIDGE_HOME || path.join(os.homedir(), '.claude-bridge');
}

export function dbPath(env = process.env) {
  return path.join(bridgeHome(env), 'bridge.db');
}

export function shortId(key) {
  return String(key).replace(/^local_/, '').replace(/[^0-9a-z]/gi, '').slice(0, 6).toLowerCase();
}

export function label(s) {
  return `${s.name || '(unnamed)'} [${s.short}]`;
}

export function stamp(ms, { date = false, now = Date.now() } = {}) {
  const d = new Date(ms);
  const p = (n) => String(n).padStart(2, '0');
  const hm = `${p(d.getHours())}:${p(d.getMinutes())}`;
  return !date && d.toDateString() === new Date(now).toDateString() ? hm : `${p(d.getMonth() + 1)}-${p(d.getDate())} ${hm}`;
}

const SCHEMA_V1 = `
CREATE TABLE IF NOT EXISTS sessions (
  key TEXT PRIMARY KEY,
  short TEXT NOT NULL,
  session_id TEXT,
  name TEXT,
  account TEXT,
  entrypoint TEXT,
  cwd TEXT,
  project TEXT,
  pid INTEGER,
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  closed_at INTEGER,
  status TEXT,
  status_at INTEGER,
  last_wake_at INTEGER,
  waiter_pid INTEGER
);
CREATE INDEX IF NOT EXISTS sessions_by_session_id ON sessions(session_id);
CREATE TABLE IF NOT EXISTS messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  from_key TEXT NOT NULL,
  from_label TEXT NOT NULL,
  to_key TEXT,
  to_label TEXT,
  body TEXT NOT NULL,
  reply_to INTEGER,
  wake INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS messages_by_to ON messages(to_key, id);
CREATE TABLE IF NOT EXISTS receipts (
  message_id INTEGER NOT NULL,
  session_key TEXT NOT NULL,
  read_at INTEGER,
  woke_at INTEGER,
  PRIMARY KEY (message_id, session_key)
);
CREATE TABLE IF NOT EXISTS notes (
  name TEXT PRIMARY KEY COLLATE NOCASE,
  body TEXT NOT NULL,
  version INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS claims (
  resource TEXT PRIMARY KEY,
  label TEXT NOT NULL,
  kind TEXT NOT NULL,
  owner_key TEXT NOT NULL,
  note TEXT,
  created_at INTEGER NOT NULL,
  expires_at INTEGER
);
`;

// v2: how a session reaches the bridge (mcp, terminal or hook), its transcript,
// handoffs between sessions, and a small key/value table for housekeeping.
const V2_COLUMNS = [
  ['via', 'TEXT'],
  ['transcript_path', 'TEXT'],
];
const SCHEMA_V2 = `
CREATE TABLE IF NOT EXISTS handoffs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  from_key TEXT NOT NULL,
  from_label TEXT NOT NULL,
  from_account TEXT,
  for_account TEXT,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  cwd TEXT,
  project TEXT,
  branch TEXT,
  head TEXT,
  transcript_path TEXT,
  resources TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL DEFAULT 'open',
  taken_by TEXT,
  taken_label TEXT,
  taken_at INTEGER
);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT);
`;
export const SCHEMA_VERSION = 3;

function migrate(db) {
  if (db.prepare('PRAGMA user_version').get().user_version >= SCHEMA_VERSION) return;
  db.exec('BEGIN IMMEDIATE');
  try {
    if (db.prepare('PRAGMA user_version').get().user_version < 2) {
      const have = new Set(db.prepare('PRAGMA table_info(sessions)').all().map((c) => c.name));
      for (const [name, type] of V2_COLUMNS) if (!have.has(name)) db.exec(`ALTER TABLE sessions ADD COLUMN ${name} ${type}`);
      db.exec(SCHEMA_V2);
      db.exec('PRAGMA user_version = 2');
    }
    // v3: when a session without bridge tools was told how to use the bridge.
    if (db.prepare('PRAGMA user_version').get().user_version < 3) {
      const have = new Set(db.prepare('PRAGMA table_info(sessions)').all().map((c) => c.name));
      if (!have.has('told_at')) db.exec('ALTER TABLE sessions ADD COLUMN told_at INTEGER');
      db.exec('PRAGMA user_version = 3');
    }
    db.exec('COMMIT');
  } catch (e) {
    try {
      db.exec('ROLLBACK');
    } catch {}
    throw e;
  }
}

export function openStore(file = dbPath()) {
  if (file !== ':memory:') fs.mkdirSync(path.dirname(file), { recursive: true });
  // Several sessions can start at the same moment; the first open of a new
  // file may find it locked for a few milliseconds.
  for (let attempt = 1; ; attempt++) {
    try {
      const db = new DatabaseSync(file);
      db.exec('PRAGMA busy_timeout = 10000');
      if (file !== ':memory:') db.exec('PRAGMA journal_mode = WAL');
      db.exec('PRAGMA synchronous = NORMAL');
      db.exec(SCHEMA_V1);
      migrate(db);
      return new Store(db);
    } catch (e) {
      if (attempt >= 5 || !/locked|busy/i.test(String(e.message))) throw e;
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 50 * attempt);
    }
  }
}

const NOTE_NAME = /^[^\s].{0,79}$/u;

export class Store {
  constructor(db) {
    this.db = db;
    this.statements = new Map();
  }

  st(sql) {
    let s = this.statements.get(sql);
    if (!s) {
      s = this.db.prepare(sql);
      this.statements.set(sql, s);
    }
    return s;
  }

  tx(fn) {
    this.db.exec('BEGIN IMMEDIATE');
    try {
      const out = fn();
      this.db.exec('COMMIT');
      return out;
    } catch (e) {
      try {
        this.db.exec('ROLLBACK');
      } catch {}
      throw e;
    }
  }

  close() {
    this.db.close();
  }

  meta(key) {
    return this.st('SELECT value FROM meta WHERE key = ?').get(key)?.value ?? null;
  }

  setMeta(key, value) {
    this.st('INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value').run(key, String(value));
  }

  // ---- sessions ----

  // via: how the session reaches the bridge. "mcp" (its own tools) beats
  // "terminal" (the cli.js tool command), which beats "hook" (seen by a hook only).
  upsertSession(s, now = Date.now()) {
    this.st(`INSERT INTO sessions (key, short, session_id, name, account, entrypoint, cwd, project, pid, first_seen, last_seen, via, transcript_path)
      VALUES (:key, :short, :session_id, :name, :account, :entrypoint, :cwd, :project, :pid, :now, :now, :via, :transcript_path)
      ON CONFLICT(key) DO UPDATE SET
        session_id = COALESCE(excluded.session_id, session_id),
        name = COALESCE(excluded.name, name),
        account = CASE WHEN excluded.account IS NULL OR excluded.account = 'unknown' THEN COALESCE(account, excluded.account) ELSE excluded.account END,
        entrypoint = COALESCE(excluded.entrypoint, entrypoint),
        cwd = COALESCE(excluded.cwd, cwd),
        project = COALESCE(excluded.project, project),
        pid = COALESCE(excluded.pid, pid),
        transcript_path = COALESCE(excluded.transcript_path, transcript_path),
        via = CASE
          WHEN excluded.via IS NULL THEN via
          WHEN via IS NULL OR excluded.via = 'mcp' OR via = 'hook' THEN excluded.via
          ELSE via END,
        last_seen = excluded.last_seen,
        closed_at = NULL`).run({
      key: s.key,
      short: s.short ?? shortId(s.key),
      session_id: s.sessionId ?? null,
      name: s.name ?? null,
      account: s.account ?? null,
      entrypoint: s.entrypoint ?? null,
      cwd: s.cwd ?? null,
      project: s.project ?? null,
      pid: s.pid ?? null,
      via: s.via ?? null,
      transcript_path: s.transcriptPath ?? null,
      now,
    });
    return this.session(s.key);
  }

  markTold(key, now = Date.now()) {
    this.st('UPDATE sessions SET told_at = ? WHERE key = ?').run(now, key);
  }

  touch(key, now = Date.now()) {
    this.st('UPDATE sessions SET last_seen = ?, closed_at = NULL WHERE key = ?').run(now, key);
  }

  // A clean exit: the session leaves the active list and its claims end.
  closeSession(key, now = Date.now()) {
    this.tx(() => {
      this.st('UPDATE sessions SET closed_at = ?, waiter_pid = NULL WHERE key = ?').run(now, key);
      this.st('DELETE FROM claims WHERE owner_key = ?').run(key);
    });
  }

  session(key) {
    return this.st('SELECT * FROM sessions WHERE key = ?').get(key) ?? null;
  }

  sessionBySessionId(sessionId) {
    return this.st('SELECT * FROM sessions WHERE session_id = ? ORDER BY last_seen DESC LIMIT 1').get(sessionId) ?? null;
  }

  isLive(row, now = Date.now()) {
    return !!row && row.closed_at == null && now - row.last_seen < LIVE_MS;
  }

  listSessions({ since = 0 } = {}) {
    return this.st('SELECT * FROM sessions WHERE last_seen >= ? ORDER BY last_seen DESC').all(since);
  }

  liveSessions(now = Date.now()) {
    return this.listSessions({ since: now - LIVE_MS }).filter((r) => this.isLive(r, now));
  }

  setStatus(key, text, now = Date.now()) {
    const t = String(text ?? '').trim().replace(/\s+/g, ' ').slice(0, 300);
    this.st('UPDATE sessions SET status = ?, status_at = ? WHERE key = ?').run(t || null, t ? now : null, key);
    return t;
  }

  // Finds a session by [id], full id, name, or the start of one of them.
  resolve(target, now = Date.now()) {
    let q = String(target ?? '').trim();
    const bracket = /\[([0-9a-z]{3,})\]\s*$/i.exec(q);
    if (bracket) q = bracket[1];
    if (!q) throw new BridgeError('Say who the message is for: a session name, its [id] from `who`, or "all".');
    const lower = q.toLowerCase();
    const all = this.st('SELECT * FROM sessions ORDER BY last_seen DESC').all();
    const pick = (rows) => {
      if (rows.length <= 1) return rows[0] ?? null;
      const live = rows.filter((r) => this.isLive(r, now));
      if (live.length === 1) return live[0];
      return { ambiguous: live.length ? live : rows };
    };
    let hit = pick(all.filter((r) => r.key === q || r.session_id === q || r.short === lower || (r.name && r.name.toLowerCase() === lower)));
    if (!hit) {
      hit = pick(all.filter((r) => r.short.startsWith(lower) || r.key.toLowerCase().startsWith(lower) || (r.name && r.name.toLowerCase().startsWith(lower))));
    }
    if (!hit) throw new BridgeError(`No session matches "${target}". Use \`who\` to see names and [ids].`);
    if (hit.ambiguous) {
      const names = hit.ambiguous.slice(0, 6).map(label).join('; ');
      throw new BridgeError(`"${target}" matches several sessions: ${names}. Use the [id].`);
    }
    return hit;
  }

  // ---- messages ----

  // from: a sessions row. to: a sessions row, or null for every session.
  send({ from, to, body, wake = true, replyTo = null }, now = Date.now()) {
    const text = String(body ?? '').trim();
    if (!text) throw new BridgeError('The message is empty.');
    if (text.length > MAX_MESSAGE) {
      throw new BridgeError(`The message has ${text.length} characters; the limit is ${MAX_MESSAGE}. Put long text in a note and send its name.`);
    }
    if (to && to.key === from.key) throw new BridgeError('That session is you.');
    return this.tx(() => {
      const info = this.st(`INSERT INTO messages (created_at, from_key, from_label, to_key, to_label, body, reply_to, wake)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)`).run(
        now,
        from.key,
        `${label(from)}${from.account ? ` (${from.account})` : ''}`,
        to ? to.key : null,
        to ? label(to) : null,
        text,
        replyTo ?? null,
        to && wake ? 1 : 0,
      );
      const id = Number(info.lastInsertRowid);
      if (to) this.st('INSERT INTO receipts (message_id, session_key) VALUES (?, ?)').run(id, to.key);
      return id;
    });
  }

  // Direct messages not read yet, plus messages to everyone sent since the
  // session first joined.
  unread(key) {
    const me = this.session(key);
    if (!me) return [];
    return this.st(`SELECT m.* FROM messages m
      WHERE (m.to_key = :key OR (m.to_key IS NULL AND m.from_key <> :key AND m.created_at >= :since))
        AND NOT EXISTS (SELECT 1 FROM receipts r WHERE r.message_id = m.id AND r.session_key = :key AND r.read_at IS NOT NULL)
      ORDER BY m.id`).all({ key, since: me.first_seen });
  }

  unreadCount(key) {
    return this.unread(key).length;
  }

  markRead(key, ids, now = Date.now()) {
    if (!ids.length) return;
    this.tx(() => {
      const s = this.st(`INSERT INTO receipts (message_id, session_key, read_at) VALUES (?, ?, ?)
        ON CONFLICT(message_id, session_key) DO UPDATE SET read_at = COALESCE(read_at, excluded.read_at)`);
      for (const id of ids) s.run(id, key, now);
    });
  }

  // The latest messages to or from this session, and to everyone, read or not.
  recent(key, limit = 20) {
    const me = this.session(key);
    if (!me) return [];
    return this.st(`SELECT m.* FROM messages m
      WHERE m.to_key = :key OR m.from_key = :key OR (m.to_key IS NULL AND m.created_at >= :since)
      ORDER BY m.id DESC LIMIT :limit`).all({ key, since: me.first_seen, limit }).reverse();
  }

  // For the wake-up hook: direct messages that asked to wake the session and
  // have not woken it yet. Each message wakes it once; wake-ups keep a gap and
  // stop for the hour after MAX_WAKES_PER_HOUR (the messages still arrive).
  takeWake(key, now = Date.now()) {
    const find = `SELECT m.* FROM messages m
      JOIN receipts r ON r.message_id = m.id AND r.session_key = :key
      WHERE m.to_key = :key AND m.wake = 1 AND r.read_at IS NULL AND r.woke_at IS NULL
      ORDER BY m.id`;
    if (!this.st(find).all({ key }).length) return []; // cheap look, no write lock
    return this.tx(() => {
      const me = this.session(key);
      if (!me || (me.last_wake_at && now - me.last_wake_at < WAKE_GAP_MS)) return [];
      const lastHour = this.st('SELECT COUNT(DISTINCT woke_at) AS n FROM receipts WHERE session_key = ? AND woke_at >= ?').get(key, now - 3600_000).n;
      if (lastHour >= MAX_WAKES_PER_HOUR) return [];
      const rows = this.st(find).all({ key });
      const mark = this.st('UPDATE receipts SET woke_at = ? WHERE message_id = ? AND session_key = ?');
      for (const m of rows) mark.run(now, m.id, key);
      if (rows.length) this.st('UPDATE sessions SET last_wake_at = ? WHERE key = ?').run(now, key);
      return rows;
    });
  }

  setWaiter(key, pid) {
    this.st('UPDATE sessions SET waiter_pid = ? WHERE key = ?').run(pid, key);
  }

  waiterOf(key) {
    return this.st('SELECT waiter_pid FROM sessions WHERE key = ?').get(key)?.waiter_pid ?? null;
  }

  // ---- notes ----

  listNotes() {
    return this.st('SELECT name, version, updated_at, updated_by, length(body) AS size FROM notes ORDER BY updated_at DESC').all();
  }

  readNote(name) {
    return this.st('SELECT * FROM notes WHERE name = ?').get(cleanNoteName(name)) ?? null;
  }

  writeNote({ name, text, mode = 'replace', ifVersion = null, by }, now = Date.now()) {
    const n = cleanNoteName(name);
    return this.tx(() => {
      const cur = this.st('SELECT * FROM notes WHERE name = ?').get(n) ?? null;
      const have = cur ? cur.version : 0;
      if (ifVersion != null && ifVersion !== have) {
        throw new BridgeError(`Note "${n}" is at version ${have}, not ${ifVersion}: another session changed it. Read it again, then write.`);
      }
      if (mode === 'delete') {
        if (!cur) throw new BridgeError(`There is no note "${n}".`);
        this.st('DELETE FROM notes WHERE name = ?').run(n);
        return { name: cur.name, version: have, deleted: true };
      }
      const t = String(text ?? '');
      if (!t.trim()) throw new BridgeError('The text is empty.');
      let body;
      if (mode === 'append') body = `${cur ? `${cur.body.replace(/\s+$/, '')}\n` : ''}[${stamp(now, { date: true })} ${by}] ${t.trim()}`;
      else if (mode === 'replace') body = t;
      else throw new BridgeError(`Unknown mode "${mode}": use replace, append or delete.`);
      if (body.length > MAX_NOTE) throw new BridgeError(`The note would have ${body.length} characters; the limit is ${MAX_NOTE}.`);
      const version = have + 1;
      this.st(`INSERT INTO notes (name, body, version, updated_at, updated_by) VALUES (?, ?, ?, ?, ?)
        ON CONFLICT(name) DO UPDATE SET body = excluded.body, version = excluded.version,
          updated_at = excluded.updated_at, updated_by = excluded.updated_by`).run(cur ? cur.name : n, body, version, now, by);
      return { name: cur ? cur.name : n, version, size: body.length };
    });
  }

  // ---- claims ----

  // Claims of active sessions that overlap a resource. A folder claim
  // ("path:.../dir/") covers everything under it.
  conflicts(ownerKey, resource, now = Date.now()) {
    return this.st(`SELECT c.*, s.name AS owner_name, s.short AS owner_short, s.account AS owner_account
      FROM claims c JOIN sessions s ON s.key = c.owner_key
      WHERE c.owner_key <> :owner AND s.closed_at IS NULL AND s.last_seen >= :live
        AND (c.expires_at IS NULL OR c.expires_at > :now)
        AND (c.resource = :r
          OR (substr(c.resource, -1) = '/' AND substr(:r, 1, length(c.resource)) = c.resource)
          OR (substr(:r, -1) = '/' AND substr(c.resource, 1, length(:r)) = :r))`).all({
      owner: ownerKey,
      r: resource,
      live: now - LIVE_MS,
      now,
    });
  }

  claimsOf(key, now = Date.now()) {
    return this.st('SELECT * FROM claims WHERE owner_key = ? AND (expires_at IS NULL OR expires_at > ?) ORDER BY created_at').all(key, now);
  }

  // All or nothing: if an active session holds any of the items, nothing changes.
  claim({ owner, items, note = null, minutes = null }, now = Date.now()) {
    if (!items.length) throw new BridgeError('Name at least one file, folder or task.');
    return this.tx(() => this.claimInTx({ owner, items, note, minutes }, now));
  }

  claimInTx({ owner, items, note = null, minutes = null }, now) {
    this.st('DELETE FROM claims WHERE expires_at IS NOT NULL AND expires_at <= ?').run(now);
    const conflicts = [];
    for (const item of items) for (const claim of this.conflicts(owner.key, item.resource, now)) conflicts.push({ item, claim });
    if (conflicts.length) return { ok: false, conflicts };
    const expires = minutes ? now + minutes * 60_000 : null;
    // A claim left by a session that stopped checking in is taken over.
    const up = this.st(`INSERT INTO claims (resource, label, kind, owner_key, note, created_at, expires_at)
      VALUES (?, ?, ?, ?, ?, ?, ?)
      ON CONFLICT(resource) DO UPDATE SET label = excluded.label, kind = excluded.kind,
        note = COALESCE(excluded.note, CASE WHEN owner_key = excluded.owner_key THEN note END),
        created_at = CASE WHEN owner_key = excluded.owner_key THEN created_at ELSE excluded.created_at END,
        owner_key = excluded.owner_key, expires_at = excluded.expires_at`);
    for (const item of items) up.run(item.resource, item.label, item.kind, owner.key, note ?? null, now, expires);
    return { ok: true, items };
  }

  // Returns the claims that were removed. force: also other sessions' claims.
  release({ owner, resources = [], all = false, force = false }) {
    return this.tx(() => {
      const removed = all
        ? this.st('SELECT * FROM claims WHERE owner_key = ?').all(owner.key)
        : resources.flatMap((r) => this.st('SELECT * FROM claims WHERE resource = ?').all(r)).filter((c) => force || c.owner_key === owner.key);
      const del = this.st('DELETE FROM claims WHERE resource = ?');
      for (const c of removed) del.run(c.resource);
      return removed;
    });
  }

  listClaims(now = Date.now()) {
    return this.st(`SELECT c.*, s.name AS owner_name, s.short AS owner_short, s.account AS owner_account
      FROM claims c JOIN sessions s ON s.key = c.owner_key
      WHERE s.closed_at IS NULL AND s.last_seen >= ? AND (c.expires_at IS NULL OR c.expires_at > ?)
      ORDER BY s.last_seen DESC, c.created_at`).all(now - LIVE_MS, now);
  }

  // ---- handoffs: a session passes its work to a session on any account ----

  createHandoff({ from, title, body, forAccount = null, cwd = null, project = null, branch = null, head = null, transcriptPath = null }, now = Date.now()) {
    const t = String(title ?? '').trim().replace(/\s+/g, ' ');
    const b = String(body ?? '').trim();
    if (!t || t.length > 120) throw new BridgeError('A handoff needs a title of 1 to 120 characters.');
    if (!b) throw new BridgeError('Say what is done and what comes next.');
    if (b.length > MAX_MESSAGE) throw new BridgeError(`The handoff has ${b.length} characters; the limit is ${MAX_MESSAGE}. Put the rest in a note and name it.`);
    return this.tx(() => {
      const resources = this.st('SELECT resource, label, kind FROM claims WHERE owner_key = ? AND (expires_at IS NULL OR expires_at > ?)').all(from.key, now);
      const info = this.st(`INSERT INTO handoffs (created_at, from_key, from_label, from_account, for_account, title, body, cwd, project, branch, head, transcript_path, resources)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`).run(
        now,
        from.key,
        label(from),
        from.account ?? null,
        forAccount ? String(forAccount).trim() || null : null,
        t,
        b,
        cwd,
        project,
        branch,
        head,
        transcriptPath,
        JSON.stringify(resources),
      );
      return Number(info.lastInsertRowid);
    });
  }

  handoff(id) {
    return this.st('SELECT * FROM handoffs WHERE id = ?').get(Number(id)) ?? null;
  }

  listHandoffs({ all = false } = {}) {
    if (!all) return this.st("SELECT * FROM handoffs WHERE status = 'open' ORDER BY id").all();
    return this.st('SELECT * FROM handoffs ORDER BY id DESC LIMIT 20').all().reverse();
  }

  // Marks the handoff taken and moves its files and tasks to the taker: from
  // the first session if it still holds them, else claimed afresh.
  takeHandoff({ id, taker }, now = Date.now()) {
    return this.tx(() => {
      const h = this.handoff(id);
      if (!h) throw new BridgeError(`There is no handoff #${id}.`);
      if (h.status === 'taken') throw new BridgeError(`Handoff #${id} was already taken by ${h.taken_label} at ${stamp(h.taken_at, { now })}.`);
      if (h.status !== 'open') throw new BridgeError(`Handoff #${id} was cancelled.`);
      if (h.from_key === taker.key) throw new BridgeError(`Handoff #${id} is your own; cancel_handoff takes it back.`);
      this.st("UPDATE handoffs SET status = 'taken', taken_by = ?, taken_label = ?, taken_at = ? WHERE id = ?").run(taker.key, label(taker), now, h.id);
      const items = JSON.parse(h.resources || '[]');
      const moved = [];
      const fresh = [];
      for (const item of items) {
        const r = this.st('UPDATE claims SET owner_key = ?, created_at = ? WHERE resource = ? AND owner_key = ?').run(taker.key, now, item.resource, h.from_key);
        if (Number(r.changes)) moved.push(item);
        else fresh.push(item);
      }
      const claimed = fresh.length ? this.claimInTx({ owner: taker, items: fresh, note: `handoff #${h.id}` }, now) : { ok: true };
      return { handoff: { ...h, status: 'taken' }, moved, claimed: claimed.ok ? fresh : [], conflicts: claimed.ok ? [] : claimed.conflicts };
    });
  }

  cancelHandoff({ id, by }, now = Date.now()) {
    return this.tx(() => {
      const h = this.handoff(id);
      if (!h) throw new BridgeError(`There is no handoff #${id}.`);
      if (h.from_key !== by.key) throw new BridgeError(`Handoff #${id} belongs to ${h.from_label}; only it can cancel it.`);
      if (h.status !== 'open') throw new BridgeError(`Handoff #${id} is already ${h.status}.`);
      this.st("UPDATE handoffs SET status = 'cancelled', taken_at = ? WHERE id = ?").run(now, h.id);
      return h;
    });
  }

  // ---- housekeeping ----

  // At most every 6 hours: drop what is older than KEEP_DAYS and no longer
  // needed. Notes and open handoffs stay.
  tidy(now = Date.now()) {
    const last = Number(this.meta('tidied_at') || 0);
    if (now - last < 6 * 3600_000) return false;
    const old = now - KEEP_DAYS * 24 * 3600_000;
    this.tx(() => {
      this.st('DELETE FROM receipts WHERE message_id IN (SELECT id FROM messages WHERE created_at < ?)').run(old);
      this.st('DELETE FROM messages WHERE created_at < ?').run(old);
      this.st("DELETE FROM handoffs WHERE status <> 'open' AND COALESCE(taken_at, created_at) < ?").run(old);
      this.st('DELETE FROM sessions WHERE last_seen < ? AND key NOT IN (SELECT owner_key FROM claims)').run(old);
      this.setMeta('tidied_at', now);
    });
    return true;
  }
}

function cleanNoteName(name) {
  const n = String(name ?? '').trim().replace(/\s+/g, ' ');
  if (!NOTE_NAME.test(n)) throw new BridgeError('A note needs a name of 1 to 80 characters.');
  return n;
}
