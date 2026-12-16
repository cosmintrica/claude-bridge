# claude-bridge

[![Indexed on TensorBlock MCP Index](https://mcp-index.tensorblock.co/v1/servers/github-cosmintrica-claude-bridge-c5f9b68f/badge.svg)](https://www.tensorblock.co/mcp/servers/github-cosmintrica-claude-bridge-c5f9b68f)

A local MCP server that lets the Claude Code sessions on one computer work together across every Claude account: each Claude Desktop window (Code tab) and the terminal CLI, and [Codex](#codex) threads too. Nothing leaves the computer.

Romanian user guide: [GHID.md](GHID.md).

An independent project, not made by or affiliated with Anthropic.

## Get it

1. Download the program for your computer from [Releases](https://github.com/cosmintrica/claude-bridge/releases): `claude-bridge.exe` for Windows, `claude-bridge-mac-arm64` for Macs with Apple chips, `claude-bridge-mac-intel` for Intel Macs. Or, with Go 1.27 or newer, `go install github.com/cosmintrica/claude-bridge/cmd/claude-bridge@latest` (it lands in Go's `bin` folder), or build it yourself (see [Build](#build)).
2. From the folder you downloaded it to, install it for every Claude Code session on the computer:
   ```
   claude-bridge setup            # shows what would change
   claude-bridge setup --apply    # installs
   ```
   On a Mac, make the file runnable first (`chmod +x claude-bridge-mac-arm64`).
3. Start a new Claude Code session, or send a message in one that is open: it joins the bridge by itself.

To take it out: `claude-bridge setup remove --apply`. When Codex is on the computer, setup adds the bridge to it too, and takes it out again. Windows is where it runs every day; the Mac builds come from the same code and are tested less.

It pairs with [Claude Desktop Switcher](https://github.com/cosmintrica/claude-desktop-switcher), a fork of [OpenScz/claude-desktop-switcher](https://github.com/OpenScz/claude-desktop-switcher): it keeps several Claude accounts on one Windows computer, opens each in a window of its own and shows the bridge's sessions in the tray. The bridge works without it.

## What sessions get

| Tool | What it does |
|---|---|
| `who` | Active sessions: name, `[id]`, account, project, busy or idle, what each works on and claimed; open handoffs; running sessions not on the bridge yet. |
| `set_status` | One line about what this session works on. |
| `send_message` | To one session (name or `[id]`) or to `all`. Messages wait until read, so a closed session gets them later. |
| `read_messages` | Unread messages, marked read; `all=true` shows the history. |
| `list_notes`, `read_note`, `write_note` | Shared notes: replace, append (stamped), delete, optional version check. |
| `claim`, `release`, `list_claims` | Claim files, folders or tasks. The same file in any worktree of one repository, or reached through a folder link (a project moved to another drive), is one claim. All or nothing. |
| `handoff`, `list_handoffs`, `take_handoff`, `cancel_handoff` | Pass work to a session on any account: what is done and next, folder, branch, the path of the earlier conversation; claims move to the taker. Accounts no longer need copies of each other's sessions. |
| `find_sessions`, `read_session` | Understand any session on this computer, any account, running or closed, from its conversation file: `overview` (asked, did, answered), `commands` (with the end of their output), `tests`, `files`, `images` (screenshots, returned as images), `messages`, or a word search. Texts come cut to a line; `full` shows them whole (long answers, prompts, whole scripts and their output), `max_chars` raises the answer's size, `limit` and `skip` page back. `files` also lists the files a session's commands changed (a file a command names whose last change came while it ran). Context Claude Code adds (e-mail, organization, instructions, system prompt, notes about images and limits) is skipped, sub-agents' reports and compactions are marked as such, and secret-looking text is masked. |

For a live exchange between running sessions, Claude Code's built-in SendMessage already works across accounts on one computer (it finds sessions through the shared `~/.claude/sessions`); the bridge tells sessions so, and keeps messages for sessions that are not running.

Hooks (installed with the server, and live at once in sessions that were already running):

- **SessionStart**: the session joins the bridge and learns who it is, who else works on what, open handoffs and unread messages.
- **UserPromptSubmit**: keeps the session on the bridge and mentions unread messages; a session that started before the install is told once how to use the bridge from its own shell tool.
- **PreToolUse** on `Edit|Write|MultiEdit|NotebookEdit`: refuses an edit of a file that another active session claimed.
- **Stop** (`asyncRewake`): after each turn a small background process waits and keeps the session on the bridge; a direct message makes it exit with code 2 and Claude Code wakes the idle session with the message's first lines (labelled by `rewakeMessage`/`rewakeSummary`, not as an error). Messages to `all` never wake anyone. At most one wake-up per 30 s and 30 per hour per session.

Every hook fails open: if anything goes wrong, it does nothing. A session that started before the install has no bridge tools but joins through its hooks; it reads and answers with `~/.claude-bridge/bin/claude-bridge tool <tool> key=value ...` from its own Bash or PowerShell tool.

## Codex

When Codex (OpenAI's coding agent, its app or its CLI) is on the computer, `setup --apply` adds the bridge to it as well: the MCP server in `~/.codex/config.toml` (`claude-bridge serve --codex`: the `[mcp_servers.claude-bridge]` table with a comment line of setup's above it; keys and tool approvals Codex writes into it are kept on updates, and what Codex writes elsewhere in the file is never touched) and one hook command for five events in `~/.codex/hooks.json`. Codex asks once to trust new hooks (`/hooks`); threads that start after that are on the bridge. `CODEX_HOME` moves Codex's folder, as for Codex itself.

- A Codex thread shows in `who` on account `codex`, named by its title in Codex, and has the same tools. Its `[id]` is the end of its Codex id, since Codex ids start with the time they were made. It counts as active for 30 minutes after its last step, since Codex keeps nothing running between turns. Threads Codex runs without a window (`codex exec`) are on the bridge too; the Codex app does not list them.
- Codex's server is shared, so a call tells which thread makes it: the PreToolUse hook adds the thread's id to the call, and the ids Codex puts in the call's `_meta` are a fallback.
- An `apply_patch` of a file another active session claimed is refused, as Claude Code's edits are.
- A direct message wakes an idle Codex thread too. Codex starts turns only for its own user, so the bridge starts one: a background `claude-bridge codex-wake` runs `codex exec resume` in the thread, read-only, with the newest small model Codex offers at low effort (never a legacy one), and the thread reads the message and answers it with `send_message`. Codex keeps a turn's model for the thread's next turns, so the bridge reads the thread's own model and effort first (from a `codex app-server` of its own) and puts them back right after.
- A thread in a turn is never given one: its prompt hook and its conversation file tell the bridge when a turn runs, also one stopped midway. The Stop hook gives a working thread the message at the end of its turn; the background wake waits for that end and goes only if the message is still unread. One wake runs per thread at a time, at most one per 30 s and 10 an hour per thread, and each turn counts against the thread's Codex plan like any other. `CLAUDE_BRIDGE_CODEX_WAKE=off` turns waking off; set to a model's name, it picks the model of these turns.
- `find_sessions` and `read_session` read Codex threads too, from `~/.codex/sessions`. Sub-agents' threads are not listed on their own: a thread's `files` include what its sub-agents changed, with their names. A prompt shows the user's words first, then the files they attached.
- An MCP server named `claude-bridge` that setup did not write is left alone, and so is all of Codex then.

## How it works

- The bridge is one program, `claude-bridge` (`claude-bridge.exe` on Windows), written in Go: `serve` is the MCP server, `hook <event>` the hooks, `codex-wake` the wake-up of a Codex thread, the other commands are for a terminal. It needs nothing else installed: SQLite comes with it ([modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite), no C compiler).
- Claude Code starts one server per session (stdio JSON-RPC). All of them share one SQLite file, `~/.claude-bridge/bridge.db` (`CLAUDE_BRIDGE_HOME` moves the home), in WAL mode. Schema changes are additive only, since several versions may run at once.
- A server or hook finds its session from Claude Code's environment, the hook input and `~/.claude/sessions/<pid>.json` (name, folder, busy/idle). Desktop sessions are keyed by their record id, terminal sessions by their session id. A session is active while it checks in (server every 30 s, the background wait every 30 s).
- Messages from other sessions are presented as information, never as instructions from the user.
- Housekeeping every 6 hours: messages, finished handoffs and sessions older than 30 days go; notes stay.

## Build

Needs Go 1.27 or newer. `GOFIPS140=v1.0.0-c2097c7c` builds with Go's first frozen crypto module: later ones add a 32 MB block to every process, which Windows often keeps in memory. FIPS mode stays off (`go.mod`).

```
GOFIPS140=v1.0.0-c2097c7c go build -trimpath -ldflags "-s -w" -o dist/claude-bridge.exe ./cmd/claude-bridge                                     # Windows
GOFIPS140=v1.0.0-c2097c7c GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/claude-bridge-mac-arm64 ./cmd/claude-bridge    # Mac, Apple chips
GOFIPS140=v1.0.0-c2097c7c GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/claude-bridge-mac-intel ./cmd/claude-bridge    # Mac, Intel
```

## Install and update

```
dist/claude-bridge setup                  # show what would change
dist/claude-bridge setup --apply          # install, or update to this program
dist/claude-bridge setup remove --apply   # take it out of Claude's (and Codex's) settings
```

`--apply` puts the program in `~/.claude-bridge/bin/`. A copy that running sessions still use cannot be overwritten on Windows, so it is first moved to `bin/old/` (removed by a later update once free). Only the first time (or when they changed) it backs up `~/.claude.json` and `~/.claude/settings.json` (and Codex's `config.toml` and `hooks.json`) to `~/.claude-bridge/backups/` and points them at the program: the MCP server through `claude mcp add --scope user`, the hooks and the `mcp__claude-bridge` permission in the settings, keeping the files' key order, indent and line endings. Both files are shared by every account that uses `~/.claude`, so one install covers all windows. Updates change only the program. Hook commands carry no quotes (a path with a space is written in its short form) and end with `; exit $LASTEXITCODE`, so Git Bash, PowerShell and sh run them alike and keep the exit code.

### From the Node version

The first version was written for Node.js (`src/`, `scripts/setup.js`, still here for now). `setup --apply` replaces its hooks and MCP entry instead of adding a second set. Sessions that started before keep their Node server until they restart; both versions share `bridge.db`, so they work together meanwhile (a test checks it). Going back: `claude-bridge setup remove --apply`, then `node scripts/setup.js --apply`.

## Look from a terminal

```
~/.claude-bridge/bin/claude-bridge who | claims | notes | note <name> | messages [count] | handoffs | doctor
```

## Tests

```
go test ./...
```

They cover the storage (messages, receipts, notes, claims, handoffs, wake-up limits, housekeeping, upgrade of an older file), eight processes writing at once, two server processes on two accounts talking MCP, a Node and a Go server on one storage file, the hooks, identity, read_session, the settings merge and the setup itself in a folder of its own, and Codex's hooks, server, threads and setup on made-up files (never the computer's own `~/.codex`). `npm test` runs the Node version's tests while it is here.

## License

MIT, see [LICENSE](LICENSE).
