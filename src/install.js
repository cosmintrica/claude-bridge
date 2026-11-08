// What scripts/setup.js writes into Claude Code's user settings, as pure
// functions so the tests can check them without touching real files.
import path from 'node:path';

export const NAME = 'claude-bridge';
export const PERMISSION = 'mcp__claude-bridge';

const fwd = (p) => p.replace(/\\/g, '/');

export function paths(repoDir, nodePath = process.execPath) {
  return { node: fwd(nodePath), server: fwd(path.join(repoDir, 'src', 'server.js')), hook: fwd(path.join(repoDir, 'src', 'hook.js')) };
}

export function mcpCommand(p) {
  return [p.node, '--disable-warning=ExperimentalWarning', p.server];
}

// Claude Code runs a hook through Git Bash, PowerShell or sh, depending on the
// version and the computer. A command without quotes reads the same in all of
// them, so a node path with a space ("Program Files") becomes plain "node".
// "exit $LASTEXITCODE" keeps node's exit code: PowerShell would turn the 2 that
// wakes a session into 1, while in Bash and sh the unset variable leaves a
// plain "exit", which keeps the last command's code too.
export function hookCommand(p, mode) {
  const node = /\s/.test(p.node) ? 'node' : p.node;
  const hook = /\s/.test(p.hook) ? `"${p.hook}"` : p.hook;
  return `${node} --disable-warning=ExperimentalWarning ${hook} ${mode}; exit $LASTEXITCODE`;
}

export function bridgeHooks(p) {
  return {
    // After every turn: wait in the background; a direct message wakes the session (exit code 2).
    Stop: { hooks: [{ type: 'command', command: hookCommand(p, 'stop'), asyncRewake: true, timeout: 43200 }] },
    // When the user writes: mention unread messages.
    UserPromptSubmit: { hooks: [{ type: 'command', command: hookCommand(p, 'prompt'), timeout: 15 }] },
    // Before a file edit: refuse files another active session claimed.
    PreToolUse: { matcher: 'Edit|Write|MultiEdit|NotebookEdit', hooks: [{ type: 'command', command: hookCommand(p, 'guard'), timeout: 15 }] },
  };
}

const isBridgeHook = (h) => typeof h?.command === 'string' && /claude-bridge/i.test(h.command) && /hook\.js"? (stop|prompt|guard)\b/.test(h.command);

// The settings without any claude-bridge hook or permission. Everything else stays as it was.
export function withoutBridge(settings) {
  const s = structuredClone(settings);
  if (s.hooks) {
    for (const [event, entries] of Object.entries(s.hooks)) {
      if (!Array.isArray(entries)) continue;
      const kept = entries
        .map((e) => (Array.isArray(e?.hooks) ? { ...e, hooks: e.hooks.filter((h) => !isBridgeHook(h)) } : e))
        .filter((e) => !Array.isArray(e?.hooks) || e.hooks.length > 0);
      if (kept.length) s.hooks[event] = kept;
      else delete s.hooks[event];
    }
    if (!Object.keys(s.hooks).length) delete s.hooks;
  }
  if (Array.isArray(s.permissions?.allow)) {
    s.permissions.allow = s.permissions.allow.filter((x) => x !== PERMISSION);
    if (!s.permissions.allow.length) delete s.permissions.allow;
    if (!Object.keys(s.permissions).length) delete s.permissions;
  }
  return s;
}

export function withBridge(settings, p) {
  const s = withoutBridge(settings);
  s.hooks ??= {};
  for (const [event, entry] of Object.entries(bridgeHooks(p))) (s.hooks[event] ??= []).push(entry);
  s.permissions ??= {};
  s.permissions.allow ??= [];
  s.permissions.allow.push(PERMISSION);
  return s;
}
