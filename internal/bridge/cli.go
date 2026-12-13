// The bridge from a terminal.
//
//	claude-bridge who | claims | notes | note <name> | messages [count] | handoffs
//	    Look only: these never send or change anything.
//	claude-bridge doctor
//	    Check that everything is in place and healthy.
//	claude-bridge tool <tool> [key=value ... | '{"json":"args"}']
//	    Run one bridge tool as the Claude Code session this command runs in
//	    (from its Bash or PowerShell tool). For sessions that started before
//	    the bridge was installed and so have no bridge tools of their own.
//	    Example: claude-bridge tool send_message to=abc123 "text=Hello"
package bridge

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const Usage = "Usage: claude-bridge who | claims | notes | note <name> | messages [count] | handoffs | doctor | tool <tool> [key=value ...] | setup [--apply] [remove] | version"

var (
	numberArgs = map[string]bool{"limit": true, "minutes": true, "reply_to": true, "if_version": true, "id": true}
	listArgs   = map[string]bool{"files": true, "tasks": true}
)

// ParseToolArgs reads key=value pairs, or one JSON object.
func ParseToolArgs(parts []string) (map[string]any, error) {
	if len(parts) == 1 && strings.HasPrefix(jsTrim(parts[0]), "{") {
		var out map[string]any
		if err := json.Unmarshal([]byte(parts[0]), &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	out := map[string]any{}
	for _, part := range parts {
		i := strings.Index(part, "=")
		if i < 1 {
			return nil, fmt.Errorf("\"%s\" is not key=value", part)
		}
		key, raw := part[:i], part[i+1:]
		var value any = raw
		if raw == "true" || raw == "false" {
			value = raw == "true"
		} else if numberArgs[key] {
			value = toNumber(raw)
		}
		if listArgs[key] {
			list, _ := out[key].([]any)
			out[key] = append(list, raw)
		} else {
			out[key] = value
		}
	}
	return out, nil
}

// RunCLI runs a terminal command and prints its answer.
func RunCLI(args []string, env Env, out io.Writer) int {
	cmd, arg := "who", ""
	if len(args) > 0 {
		cmd = args[0]
	}
	if len(args) > 1 {
		arg = args[1]
	}
	switch cmd {
	case "tool":
		var rest []string
		if len(args) > 2 {
			rest = args[2:]
		}
		return runTool(arg, rest, env, out)
	case "doctor":
		fmt.Fprintln(out, Doctor(env))
		return 0
	}
	if _, err := os.Stat(DBPath(env)); err != nil {
		fmt.Fprintln(out, "The bridge has not run on this computer yet.")
		return 0
	}
	store, err := OpenStore(DBPath(env))
	if err != nil {
		fmt.Fprintf(out, "claude-bridge could not open its storage: %v\n", err)
		return 1
	}
	defer store.Close()
	now := NowMS()
	var text string
	switch cmd {
	case "who":
		text, err = WhoText(store, env, "", false, now)
	case "claims":
		text, err = ClaimsText(store, now)
	case "notes":
		text, err = NotesText(store, now)
	case "handoffs":
		var rows []Handoff
		if rows, err = store.ListHandoffs(true); err == nil {
			text = HandoffsText(rows, now)
		}
	case "note":
		var note *Note
		if arg != "" {
			note, _ = store.ReadNote(arg)
		}
		if note != nil {
			text = NoteText(note, now)
		} else {
			text = "No note \"" + arg + "\"."
		}
	case "messages":
		n := toNumber(arg)
		if math.IsNaN(n) || n == 0 {
			n = 20
		}
		var rows []Message
		if rows, err = store.LatestMessages(int(n)); err == nil {
			var parts []string
			for i := range rows {
				parts = append(parts, MessageText(&rows[i], "", now))
			}
			text = "No messages yet."
			if len(parts) > 0 {
				text = strings.Join(parts, "\n\n")
			}
		}
	default:
		text = Usage
	}
	if err != nil {
		fmt.Fprintf(out, "claude-bridge error: %v\n", err)
		return 1
	}
	fmt.Fprintln(out, text)
	return 0
}

func runTool(tool string, rest []string, env Env, out io.Writer) int {
	if env["CLAUDE_CODE_SESSION_ID"] == "" && env["CLAUDE_BRIDGE_SESSION"] == "" {
		fmt.Fprintln(out, `Run "tool" from inside a Claude Code session (its Bash or PowerShell tool).`)
		return 1
	}
	args, err := ParseToolArgs(rest)
	if err != nil {
		fmt.Fprintf(out, "Arguments: %v. Use key=value pairs or one JSON object.\n", err)
		return 1
	}
	store, err := OpenStore(DBPath(env))
	if err != nil {
		fmt.Fprintf(out, "claude-bridge could not open its storage: %v\n", err)
		return 1
	}
	defer store.Close()
	b, err := NewBridge(env, int64(os.Getppid()), store, "terminal")
	if err != nil {
		fmt.Fprintf(out, "claude-bridge could not open its storage: %v\n", err)
		return 1
	}
	r := b.Call(tool, args)
	// Screenshots from read_session go to files a session can open with its Read tool.
	shots := filepath.Join(BridgeHome(env), "images")
	n := 0
	for _, c := range r.Content {
		switch c["type"] {
		case "text":
			fmt.Fprintln(out, c["text"])
		case "image":
			os.MkdirAll(shots, 0o755)
			if entries, err := os.ReadDir(shots); err == nil {
				for _, e := range entries {
					f := filepath.Join(shots, e.Name())
					if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) > 24*time.Hour {
						os.Remove(f)
					}
				}
			}
			ext := "png"
			switch c["mimeType"] {
			case "image/jpeg":
				ext = "jpg"
			case "image/webp":
				ext = "webp"
			}
			n++
			file := filepath.Join(shots, fmt.Sprintf("%d-%d.%s", NowMS(), n, ext))
			data, _ := base64.StdEncoding.DecodeString(jsString(c["data"]))
			if err := os.WriteFile(file, data, 0o644); err != nil {
				fmt.Fprintf(out, "(could not save a screenshot: %v)\n", err)
				continue
			}
			fmt.Fprintf(out, "(saved as %s; open it with your Read tool to see it)\n", filepath.ToSlash(file))
		}
	}
	if r.IsError {
		return 1
	}
	return 0
}

// Doctor checks that everything is in place and healthy.
func Doctor(env Env) string {
	var lines []string
	check := func(ok bool, text string) {
		mark := "FIX "
		if ok {
			mark = "OK  "
		}
		lines = append(lines, mark+" "+text)
	}
	home := BridgeHome(env)
	p := InstallPaths(home)
	binary := filepath.FromSlash(p.Binary)
	state, installed := "not installed", false
	if _, err := os.Stat(binary); err == nil {
		installed, state = true, "installed"
		if self, err := os.Executable(); err == nil {
			if same, _ := sameContent(self, binary); same {
				state = "installed, version " + Version
			} else {
				state = "installed, another version than this one (" + Version + ")"
			}
		}
	}
	check(installed, "program "+p.Binary+": "+state)

	global := globalConfigPath(env)
	check(mcpMatches(currentMcp(global), McpEntry(p)), "MCP server \""+Name+"\" in "+global+" (user scope, every account)")
	settings, err := readOrdered(filepath.Join(ClaudeConfigDir(env), "settings.json"))
	if err != nil {
		check(false, "Claude's settings, with the bridge's hooks and permission: "+err.Error())
	} else {
		// A hook counts as it is written, every field (Stop's asyncRewake wakes
		// the session) and the matcher, as setup would write it.
		have, _ := getOMap(settings, "hooks")
		want := BridgeHooks(p)
		for _, event := range want.Keys() {
			w, _ := want.Get(event)
			matcher, _ := w.(*OMap).Get("matcher")
			hv, _ := w.(*OMap).Get("hooks")
			item := hv.([]any)[0]
			found := false
			ev, _ := have.Get(event)
			entries, _ := ev.([]any)
			for _, e := range entries {
				em, ok := e.(*OMap)
				if !ok {
					continue
				}
				if m, _ := em.Get("matcher"); m != matcher {
					continue
				}
				lv, _ := em.Get("hooks")
				list, _ := lv.([]any)
				for _, h := range list {
					if sameJSON(h, item) {
						found = true
					}
				}
			}
			check(found, "hook "+event)
		}
		perms, _ := getOMap(settings, "permissions")
		av, _ := perms.Get("allow")
		allowed := false
		if allow, ok := av.([]any); ok {
			for _, x := range allow {
				if x == Permission {
					allowed = true
				}
			}
		}
		check(allowed, "permission "+Permission)
	}
	if codex, err := planCodex(env, p, true); err != nil {
		check(false, "Codex settings: "+err.Error())
	} else if codex.found {
		check(codex.problem == "" && !codex.configChange(), "Codex: MCP server \""+Name+"\" in "+codex.configFile)
		check(codex.problem == "" && !codex.hooksChange(), "Codex: hooks in "+codex.hooksFile+" (Codex asks once to trust them)")
	}

	db := DBPath(env)
	if _, err := os.Stat(db); err != nil {
		check(false, "storage: not created yet (it appears when the first session starts)")
		return strings.Join(lines, "\n")
	}
	store, err := OpenStore(db)
	if err != nil {
		check(false, "storage "+db+": "+err.Error())
		return strings.Join(lines, "\n")
	}
	defer store.Close()
	result := ""
	if rows, err := store.QueryStrings("PRAGMA quick_check"); err == nil && len(rows) > 0 {
		result = rows[0]
	}
	check(result == "ok", "storage "+db+": "+result)
	v, _ := store.UserVersion()
	check(v == SchemaVersion, fmt.Sprintf("storage version %d (this code: %d)", v, SchemaVersion))
	now := NowMS()
	live, _ := store.LiveSessions(now)
	withTools, listening := 0, 0
	for i := range live {
		if live[i].Via == "mcp" {
			withTools++
		}
		if IsListening(&live[i]) {
			listening++
		}
	}
	messages, _ := store.CountRows("SELECT COUNT(*) FROM messages")
	notes, _ := store.CountRows("SELECT COUNT(*) FROM notes")
	claims, _ := store.ListClaims(now)
	open, _ := store.ListHandoffs(false)
	var size int64
	for _, suffix := range []string{"", "-wal"} {
		if st, err := os.Stat(db + suffix); err == nil {
			size += st.Size()
		}
	}
	lines = append(lines, fmt.Sprintf("     %d active session(s) (%d with bridge tools, %d listening for wake-ups), %d message(s), %d note(s), %d claim(s), %d open handoff(s), %.0f KB",
		len(live), withTools, listening, messages, notes, len(claims), len(open), float64(size)/1024))
	recent, _ := store.ListSessions(now - 24*3600_000)
	stale := 0
	for i := range recent {
		r := &recent[i]
		if !IsLive(r, now) && r.ClosedAt == 0 && now-r.LastSeen > LiveMS {
			stale++
		}
	}
	if stale > 0 {
		lines = append(lines, fmt.Sprintf("     %d session(s) stopped checking in without closing (closed windows or a crash); they drop out by themselves.", stale))
	}
	return strings.Join(lines, "\n")
}
