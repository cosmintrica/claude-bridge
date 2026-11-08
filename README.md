# claude-bridge

A local MCP server that lets the Claude Code sessions on one computer talk to each other, across every Claude account: each Claude Desktop window (Code tab) and the terminal CLI. Nothing leaves the computer.

Romanian user guide: [GHID.md](GHID.md).

## What sessions get

| Tool | What it does |
|---|---|
| `who` | Active sessions: name, `[id]`, account, project, busy or idle, what each works on, what it claimed. Also running sessions that are not on the bridge. |
| `set_status` | One line about what this session works on. |
| `send_message` | To one session (name or `[id]`) or to `all`. Messages wait until read, so a closed session gets them later. |
| `read_messages` | Unread messages, marked read; `all=true` shows the history. |
| `list_notes`, `read_note`, `write_note` | Shared notes: replace, append (stamped), delete, optional version check. |
| `claim`, `release`, `list_claims` | Claim files, folders or tasks. The same file in any worktree of one repository is one claim. All or nothing. |

Hooks (installed with the server):

- **Stop** (`asyncRewake`): after each turn a small background process waits; a direct message makes it exit with code 2, and Claude Code wakes the idle session with the message's first lines. Messages to `all` never wake anyone. At most one wake-up per 30 s per session.
- **UserPromptSubmit**: mentions unread messages.
- **PreToolUse** on `Edit|Write|MultiEdit|NotebookEdit`: refuses an edit of a file that another active session claimed.

Every hook fails open: if anything goes wrong, it does nothing.

## How it works

- Claude Code starts one `src/server.js` per session (stdio JSON-RPC, no dependencies). All of them share one SQLite file, `~/.claude-bridge/bridge.db` (`CLAUDE_BRIDGE_HOME` moves it), in WAL mode.
- A server finds its session from Claude Code's environment and from `~/.claude/sessions/<pid>.json` (name, folder, busy/idle). Desktop sessions are keyed by their record id, terminal sessions by their session id. A session is active while its server checks in (every 30 s).
- Messages from other sessions are presented as information, never as instructions from the user.

## Install

Needs Node.js 22.13 or newer (built-in `node:sqlite`).

```
node scripts/setup.js                 # show what would change
node scripts/setup.js --apply         # back up, then add the server (user scope) and the hooks
node scripts/setup.js remove --apply  # back up, then take it all out
```

The server goes into `~/.claude.json` through `claude mcp add --scope user` (or directly when the CLI is missing), the hooks and the `mcp__claude-bridge` permission into `~/.claude/settings.json`. Both files are shared by every account that uses `~/.claude`, so one install covers all windows. Backups go to `~/.claude-bridge/backups/`. Hook commands carry no quotes and end with `; exit $LASTEXITCODE`, so Git Bash, PowerShell and sh run them alike and keep the exit code.

## Look from a terminal

```
node src/cli.js who | claims | notes | note <name> | messages [count]
```

## Tests

```
npm test
```

They cover the storage (messages, receipts, notes, claims, wake-ups), eight processes writing at once, two server processes on two accounts talking MCP, the hooks, and the settings merge.
