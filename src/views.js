// Text views shared by the MCP tools and the terminal command.
import path from 'node:path';
import { LIVE_MS, label, stamp } from './store.js';
import { entrypointLabel, isAlive, readSessionRecord, runningSessionRecords } from './identity.js';

function kindSuffix(c) {
  return c.kind === 'task' ? ' (task)' : '';
}

function claimsByOwner(store, now) {
  const map = new Map();
  for (const c of store.listClaims(now)) map.set(c.owner_key, [...(map.get(c.owner_key) || []), c]);
  return map;
}

// "busy" or "idle", read from Claude Code's own record of the session.
function liveState(row, env) {
  const rec = readSessionRecord(row.pid, env);
  if (!rec || (rec.hostSessionId !== row.key && rec.sessionId !== row.session_id)) return null;
  return rec.status || null;
}

export function isListening(row) {
  return !!row?.waiter_pid && isAlive(row.waiter_pid);
}

function describe(store, row, claims, { env, now }) {
  const parts = [label(row), row.account || '?', entrypointLabel(row.entrypoint), row.project || '?'];
  if (!store.isLive(row, now)) parts.push(row.closed_at ? `closed ${stamp(row.closed_at, { now })}` : `last seen ${stamp(row.last_seen, { now })}`);
  else {
    const state = liveState(row, env);
    if (state) parts.push(state);
  }
  let s = parts.join(' · ');
  if (row.status) s += `\n    working on: ${row.status} (since ${stamp(row.status_at, { now })})`;
  const mine = claims.get(row.key) || [];
  if (mine.length) {
    const shown = mine.slice(0, 8).map((c) => c.label + kindSuffix(c)).join(', ');
    s += `\n    claimed: ${shown}${mine.length > 8 ? `, +${mine.length - 8} more` : ''}`;
  }
  return s;
}

export function whoText(store, { env = process.env, selfKey = null, includeClosed = false, now = Date.now() } = {}) {
  const since = includeClosed ? now - 24 * 3600_000 : now - LIVE_MS;
  const rows = store.listSessions({ since }).filter((r) => includeClosed || store.isLive(r, now));
  const claims = claimsByOwner(store, now);
  const lines = [];
  const me = selfKey ? store.session(selfKey) : null;
  if (me) lines.push(`You: ${describe(store, me, claims, { env, now })}`, '');
  const others = rows.filter((r) => r.key !== selfKey);
  lines.push(others.length ? `${me ? 'Other sessions' : 'Sessions'} on the bridge (${others.length}):` : `No ${me ? 'other ' : ''}session is on the bridge right now.`);
  for (const r of others) lines.push(`- ${describe(store, r, claims, { env, now })}`);

  const known = new Set(store.listSessions({ since: now - LIVE_MS }).flatMap((r) => [r.key, r.session_id]).filter(Boolean));
  const outside = runningSessionRecords(env).filter((rec) => !known.has(rec.hostSessionId) && !known.has(rec.sessionId));
  if (outside.length) {
    lines.push('', `Running but not on the bridge (${outside.length}): they started before the bridge was set up, so they cannot get bridge messages yet.`);
    for (const rec of outside) {
      lines.push(`- ${rec.name || '(unnamed)'} · ${entrypointLabel(rec.entrypoint)} · ${rec.cwd ? path.basename(rec.cwd) : '?'} · ${rec.status || '?'}`);
    }
  }
  return lines.join('\n');
}

export function claimsText(store, now = Date.now()) {
  const rows = store.listClaims(now);
  if (!rows.length) return 'No active claims.';
  return [
    `Active claims (${rows.length}):`,
    ...rows.map((c) => {
      const until = c.expires_at ? `, until ${stamp(c.expires_at, { now })}` : '';
      const note = c.note ? ` - ${c.note}` : '';
      return `- ${c.label}${kindSuffix(c)} · ${c.owner_name || '(unnamed)'} [${c.owner_short}] (${c.owner_account || '?'}) · since ${stamp(c.created_at, { now })}${until}${note}`;
    }),
  ].join('\n');
}

export function notesText(store, now = Date.now()) {
  const rows = store.listNotes();
  if (!rows.length) return 'No notes yet. Any session can start one with write_note.';
  return [
    `Shared notes (${rows.length}):`,
    ...rows.map((n) => `- ${n.name} · v${n.version} · ${n.size} characters · ${stamp(n.updated_at, { now })} by ${n.updated_by}`),
  ].join('\n');
}

export function noteText(note, now = Date.now()) {
  return `Note "${note.name}" · v${note.version} · ${stamp(note.updated_at, { now })} by ${note.updated_by}\n\n${note.body}`;
}

export function messageText(m, selfKey, now = Date.now()) {
  const from = m.from_key === selfKey ? 'you' : m.from_label;
  const to = m.to_key == null ? 'everyone' : m.to_key === selfKey ? 'you' : m.to_label;
  const answers = m.reply_to ? ` · answers #${m.reply_to}` : '';
  return `#${m.id} · ${stamp(m.created_at, { now })} · from ${from} · to ${to}${answers}\n${m.body}`;
}
