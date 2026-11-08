// Text views shared by the MCP tools, the hooks and the terminal command.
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

// Sessions that started before the bridge was installed have no bridge tools;
// a hook still wakes them, and they answer through the terminal command.
function reachNote(row) {
  if (row.via === 'mcp' || row.via == null) return '';
  return ' · no bridge tools (answers through the terminal command)';
}

function describe(store, row, claims, { env, now }) {
  const parts = [label(row), row.account || '?', entrypointLabel(row.entrypoint), row.project || '?'];
  if (!store.isLive(row, now)) parts.push(row.closed_at ? `closed ${stamp(row.closed_at, { now })}` : `last seen ${stamp(row.last_seen, { now })}`);
  else {
    const state = liveState(row, env);
    if (state) parts.push(state);
  }
  let s = parts.join(' · ') + reachNote(row);
  if (row.status) s += `\n    working on: ${row.status} (since ${stamp(row.status_at, { now })})`;
  const mine = claims.get(row.key) || [];
  if (mine.length) {
    const shown = mine.slice(0, 8).map((c) => c.label + kindSuffix(c)).join(', ');
    s += `\n    claimed: ${shown}${mine.length > 8 ? `, +${mine.length - 8} more` : ''}`;
  }
  return s;
}

function outsideSessions(store, env, now) {
  const known = new Set(store.listSessions({ since: now - LIVE_MS }).flatMap((r) => [r.key, r.session_id]).filter(Boolean));
  return runningSessionRecords(env).filter((rec) => !known.has(rec.hostSessionId) && !known.has(rec.sessionId));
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

  const outside = outsideSessions(store, env, now);
  if (outside.length) {
    lines.push(
      '',
      `Running but not on the bridge yet (${outside.length}): they join at the end of their next turn. Until then the built-in SendMessage reaches them (it works across accounts on this computer).`,
    );
    for (const rec of outside) {
      lines.push(`- ${rec.name || '(unnamed)'} · ${entrypointLabel(rec.entrypoint)} · ${rec.cwd ? path.basename(rec.cwd) : '?'} · ${rec.status || '?'}`);
    }
  }
  const open = store.listHandoffs();
  if (open.length) lines.push('', handoffsText(open, { now }));
  lines.push('', 'Live exchange with a running session: the built-in SendMessage to its name. What any session asked, ran, tested or saw: read_session.');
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

export function handoffsText(rows, { now = Date.now() } = {}) {
  if (!rows.length) return 'No open handoffs.';
  const lines = [`Handoffs (${rows.length}):`];
  for (const h of rows) {
    const state = h.status === 'open' ? 'open' : h.status === 'taken' ? `taken by ${h.taken_label} ${stamp(h.taken_at, { now })}` : 'cancelled';
    const forWho = h.for_account ? ` · for ${h.for_account}` : '';
    lines.push(`- #${h.id} "${h.title}" · from ${h.from_label} (${h.from_account || '?'}) · ${h.project || '?'} · ${stamp(h.created_at, { now })}${forWho} · ${state}`);
  }
  if (rows.some((h) => h.status === 'open')) lines.push('take_handoff with the number continues one.');
  return lines.join('\n');
}

export function handoffText(h, now = Date.now()) {
  const resources = JSON.parse(h.resources || '[]');
  return [
    `Handoff #${h.id}: ${h.title}`,
    `From ${h.from_label} (${h.from_account || '?'}), ${stamp(h.created_at, { now })}. Project ${h.project || '?'}${h.branch ? `, branch ${h.branch}${h.head ? ` at ${h.head}` : ''}` : ''}.`,
    h.cwd ? `Its folder: ${h.cwd}` : null,
    h.transcript_path ? `Its whole conversation (read the end of it for detail): ${h.transcript_path}` : null,
    resources.length ? `Files and tasks it held: ${resources.map((r) => r.label + kindSuffix(r)).join(', ')}` : null,
    '',
    h.body,
  ]
    .filter((x) => x !== null)
    .join('\n');
}

// What a new session learns at start: who it is and who else is working.
export function awarenessText(store, { env = process.env, selfKey, now = Date.now() } = {}) {
  const me = store.session(selfKey);
  const others = store.liveSessions(now).filter((r) => r.key !== selfKey);
  const claims = claimsByOwner(store, now);
  const open = store.listHandoffs();
  const unread = me ? store.unreadCount(selfKey) : 0;
  const lines = [];
  lines.push(
    me
      ? `claude-bridge: you are ${label(me)} on ${me.account || '?'}; other sessions on this computer (every account) can reach you by that name or [id].`
      : 'claude-bridge: sessions on this computer (every account) can talk through the bridge.',
  );
  if (others.length) {
    lines.push(`Working now (${others.length}):`);
    for (const r of others.slice(0, 10)) {
      const status = r.status ? ` · working on: ${r.status}` : '';
      const mine = claims.get(r.key) || [];
      const held = mine.length ? ` · claimed: ${mine.slice(0, 4).map((c) => c.label).join(', ')}${mine.length > 4 ? '…' : ''}` : '';
      lines.push(`- ${label(r)} · ${r.account || '?'} · ${r.project || '?'}${status}${held}`);
    }
    if (others.length > 10) lines.push(`- and ${others.length - 10} more (who lists them).`);
  }
  if (open.length) lines.push(handoffsText(open, { now }));
  if (unread) lines.push(`You have ${unread} unread message${unread === 1 ? '' : 's'} (read_messages).`);
  if (others.length || open.length) lines.push('Before you change files, check they are not claimed by another session, and claim yours.');
  lines.push('read_session shows what any session on this computer was asked, ran, tested, changed or saw; the built-in SendMessage reaches running sessions of every account.');
  return lines.join('\n');
}
