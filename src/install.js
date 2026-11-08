// What scripts/setup.js writes, as pure functions so the tests can check them
// without touching real files.
//
// Layout in the bridge's home (~/.claude-bridge):
//   app/<version>/       a released copy of src/ and package.json
//   current              the name of the version in use
//   bin/server.mjs, bin/hook.mjs, bin/bridge.mjs
//                        small launchers that run the current version
// Claude's settings point at the launchers, so an update of the bridge only
// changes files in its own home, never Claude's settings again. A session keeps
// the server version it started with; hooks use the current one at once.
import path from 'node:path';

export const NAME = 'claude-bridge';
export const PERMISSION = 'mcp__claude-bridge';
export const LAUNCHERS = { 'server.mjs': 'server.js', 'hook.mjs': 'hook.js', 'bridge.mjs': 'cli.js' };

const fwd = (p) => p.replace(/\\/g, '/');

export function paths(home, nodePath = process.execPath) {
  return {
    node: fwd(nodePath),
    server: fwd(path.join(home, 'bin', 'server.mjs')),
    hook: fwd(path.join(home, 'bin', 'hook.mjs')),
    cli: fwd(path.join(home, 'bin', 'bridge.mjs')),
  };
}

export function launcherSource(target) {
  return `// claude-bridge launcher: runs ${target} of the version named in ../current.
// Written by scripts/setup.js; an update of the bridge changes ../current only.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
const home = path.dirname(path.dirname(fileURLToPath(import.meta.url)));
const version = fs.readFileSync(path.join(home, 'current'), 'utf8').trim();
await import(pathToFileURL(path.join(home, 'app', version, 'src', '${target}')).href);
`;
}

export function mcpEntry(p) {
  return { type: 'stdio', command: p.node, args: ['--disable-warning=ExperimentalWarning', p.server], env: {} };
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
    // At start, resume, clear and compact: who am I, who else works, handoffs.
    SessionStart: { hooks: [{ type: 'command', command: hookCommand(p, 'start'), timeout: 15 }] },
    // When the user writes: mention unread messages.
    UserPromptSubmit: { hooks: [{ type: 'command', command: hookCommand(p, 'prompt'), timeout: 15 }] },
    // Before a file edit: refuse files another active session claimed.
    PreToolUse: { matcher: 'Edit|Write|MultiEdit|NotebookEdit', hooks: [{ type: 'command', command: hookCommand(p, 'guard'), timeout: 15 }] },
    // After every turn: wait in the background; a direct message wakes the session (exit code 2).
    // rewakeMessage and rewakeSummary replace Claude Code's default "Stop hook blocking error" label.
    Stop: {
      hooks: [
        {
          type: 'command',
          command: hookCommand(p, 'stop'),
          asyncRewake: true,
          rewakeMessage: 'claude-bridge woke this session:',
          rewakeSummary: 'claude-bridge: a message from another session',
          timeout: 43200,
        },
      ],
    },
  };
}

const isBridgeHook = (h) => typeof h?.command === 'string' && /claude-bridge/i.test(h.command) && /hook\.m?js"? (start|stop|prompt|guard)\b/.test(h.command);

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
