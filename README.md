# claude-bridge

A local MCP server that lets the Claude Code sessions on one computer work together across every Claude account: each Claude Desktop window (Code tab) and the terminal CLI. Nothing leaves the computer.

Romanian user guide: [GHID.md](GHID.md).

## What sessions get

| Tool | What it does |
|---|---|
| `who` | Active sessions: name, `[id]`, account, project, busy or idle, what each works on and claimed; open handoffs; running sessions not on the bridge yet. |
| `set_status` | One line about what this session works on. |
| `send_message` | To one session (name or `[id]`) or to `all`. Messages wait until read, so a closed session gets them later. |
| `read_messages` | Unread messages, marked read; `all=true` shows the history. |
| `list_notes`, `read_note`, `write_note` | Shared notes: replace, append (stamped), delete, optional version check. |
| `claim`, `release`, `list_claims` | Claim files, folders or tasks. The same file in any worktree of one repository is one claim. All or nothing. |
| `handoff`, `list_handoffs`, `take_handoff`, `cancel_handoff` | Pass work to a session on any account: what is done and next, folder, branch, the path of the earlier conversation; claims move to the taker. Accounts no longer need copies of each other's sessions. |
| `find_sessions`, `read_session` | Understand any session on this computer, any account, running or closed, from its conversation file: `overview` (asked, did, answered), `commands` (with the end of their output), `tests`, `files`, `images` (screenshots, returned as images), `messages`, or a word search. Context Claude Code adds (e-mail, organization, instructions, system prompt) is skipped and secret-looking text is masked. |

For a live exchange between running sessions, Claude Code's built-in SendMessage already works across accounts on one computer (it finds sessions through the shared `~/.claude/sessions`); the bridge tells sessions so, and keeps messages for sessions that are not running.

Hooks (installed with the server, and live at once in sessions that were already running):

- **SessionStart**: the session joins the bridge and learns who it is, who else works on what, open handoffs and unread messages.
- **UserPromptSubmit**: keeps the session on the bridge and mentions unread messages; a session that started before the install is told once how to use the bridge from its own shell tool.
- **PreToolUse** on `Edit|Write|MultiEdit|NotebookEdit`: refuses an edit of a file that another active session claimed.
- **Stop** (`asyncRewake`): after each turn a small background process waits and keeps the session on the bridge; a direct message makes it exit with code 2 and Claude Code wakes the idle session with the message's first lines (labelled by `rewakeMessage`/`rewakeSummary`, not as an error). Messages to `all` never wake anyone. At most one wake-up per 30 s and 30 per hour per session.

Every hook fails open: if anything goes wrong, it does nothing. A session that started before the install has no bridge tools but joins through its hooks; it reads and answers with `node ~/.claude-bridge/bin/bridge.mjs tool <tool> key=value ...` from its own Bash or PowerShell tool.

## How it works

- Claude Code starts one server per session (stdio JSON-RPC, no dependencies). All of them share one SQLite file, `~/.claude-bridge/bridge.db` (`CLAUDE_BRIDGE_HOME` moves the home), in WAL mode. Schema changes are additive only, since several versions may run at once.
- A server or hook finds its session from Claude Code's environment, the hook input and `~/.claude/sessions/<pid>.json` (name, folder, busy/idle). Desktop sessions are keyed by their record id, terminal sessions by their session id. A session is active while it checks in (server every 30 s, the background wait every 30 s).
- Messages from other sessions are presented as information, never as instructions from the user.
- Housekeeping every 6 hours: messages, finished handoffs and sessions older than 30 days go; notes stay.

## Install and update

Needs Node.js 22.13 or newer (built-in `node:sqlite`).

```
node scripts/setup.js                 # show what would change
node scripts/setup.js --apply         # install, or update to this folder's code
node scripts/setup.js remove --apply  # take it out of Claude's settings
```

`--apply` copies `src/` to `~/.claude-bridge/app/<version>-<hash>/`, makes it current and writes three launchers in `~/.claude-bridge/bin/`. Only the first time (or when they changed) it backs up `~/.claude.json` and `~/.claude/settings.json` to `~/.claude-bridge/backups/` and points them at the launchers: the MCP server through `claude mcp add --scope user`, the hooks and the `mcp__claude-bridge` permission in the settings. Both files are shared by every account that uses `~/.claude`, so one install covers all windows. Updates change only the bridge's own folder. Hook commands carry no quotes and end with `; exit $LASTEXITCODE`, so Git Bash, PowerShell and sh run them alike and keep the exit code.

## Look from a terminal

```
node ~/.claude-bridge/bin/bridge.mjs who | claims | notes | note <name> | messages [count] | handoffs | doctor
```

## Tests

```
npm test
```

They cover the storage (messages, receipts, notes, claims, handoffs, wake-up limits, housekeeping, upgrade of an older file), eight processes writing at once, two server processes on two accounts talking MCP, the hooks, identity, and the settings merge.
