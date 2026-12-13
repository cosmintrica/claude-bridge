// Codex threads on the bridge: their hooks, the MCP server Codex starts, their
// conversations in read_session and find_sessions, and the setup that adds the
// bridge to Codex. Every id, name and folder here is made up.
package bridge

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	// Codex ids start with the time they were made: threads of the same hours share the start.
	codexThreadID = "019b2f00-1111-7222-8333-44445555aa01"
	codexSubID    = "019b2f00-1111-7222-8333-44445555aa02"
	otherThreadID = "019b2f00-1111-7222-8333-44445555aa03"
)

func writeLines(t *testing.T, file string, lines []any) {
	t.Helper()
	var out []string
	for _, l := range lines {
		out = append(out, jsonLine(t, l))
	}
	mustOK(t, os.WriteFile(file, []byte(strings.Join(out, "\n")+"\n"), 0o644))
}

// writeCodexHome makes a Codex folder as Codex keeps it: a thread with its
// title, and a sub-agent's thread, written a few seconds ago.
func writeCodexHome(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	day := filepath.Join(home, "sessions", "2026", "12", "13")
	mustOK(t, os.MkdirAll(day, 0o755))
	base := time.Now().Add(-15 * time.Second).UTC()
	at := func(s int) string { return base.Add(time.Duration(s) * time.Second).Format(time.RFC3339Nano) }
	type m = map[string]any
	item := func(s int, it m) m {
		return m{"timestamp": at(s), "type": "event_msg", "payload": m{"type": "item_completed", "item": it}}
	}
	lines := []any{
		m{"timestamp": at(0), "type": "session_meta", "payload": m{"id": codexThreadID, "session_id": codexThreadID, "cwd": "/work/codex-forum", "source": "vscode", "git": m{"branch": "feature/codex"}}},
		m{"timestamp": at(0), "type": "event_msg", "payload": m{"type": "task_started", "turn_id": "t1"}},
		m{"timestamp": at(0), "type": "turn_context", "payload": m{"turn_id": "t1", "cwd": "/work/codex-forum"}},
		item(1, m{"type": "UserMessage", "id": "u0", "content": []any{m{"type": "text", "text": "<environment_context>private context</environment_context>"}}}),
		item(1, m{"type": "UserMessage", "id": "u1", "content": []any{m{"type": "text", "text": "Fix the codex forum tests"}}}),
		item(2, m{"type": "Reasoning", "id": "r1", "summary_text": []any{"thinking"}}),
		item(3, m{"type": "CommandExecution", "id": "c1", "command": []any{`C:\Program Files\PowerShell\7\pwsh.exe`, "-Command", "npm test"},
			"aggregated_output": "# tests 4\n# pass 3\n# fail 1\nnot ok 2 - posts keep order", "exit_code": 1, "status": "completed"}),
		item(4, m{"type": "FileChange", "id": "f1", "status": "completed", "changes": m{
			"/work/codex-forum/src/posts.js": m{"type": "update", "unified_diff": "@@ -1 +1 @@", "move_path": nil},
			"/work/codex-forum/src/new.js":   m{"type": "add", "content": "x"}}}),
		item(5, m{"type": "McpToolCall", "id": "m1", "server": "claude-bridge", "tool": "send_message", "arguments": m{"to": "Alpha", "text": "Tests fixed"},
			"status": "completed", "result": m{"content": []any{m{"type": "text", "text": "Sent to Alpha [a1] (alpha@), message #1."}}, "isError": false}}),
		item(6, m{"type": "ImageView", "id": "i1", "path": "/work/codex-forum/shot.png"}),
		item(7, m{"type": "UserMessage", "id": "u2", "content": []any{m{"type": "text", "text": "claude-bridge: 1 new message for you from other Claude sessions"}}}),
		item(8, m{"type": "AgentMessage", "id": "a1", "phase": "final_answer", "content": []any{m{"type": "Text", "text": "Fixed: 4 of 4 tests pass."}}}),
		m{"timestamp": at(9), "type": "event_msg", "payload": m{"type": "task_complete", "turn_id": "t1"}},
	}
	file := filepath.Join(day, "rollout-2026-12-13T10-00-00-"+codexThreadID+".jsonl")
	writeLines(t, file, lines)
	writeLines(t, filepath.Join(day, "rollout-2026-12-13T10-00-05-"+codexSubID+".jsonl"), []any{
		m{"timestamp": at(0), "type": "session_meta", "payload": m{"id": codexSubID, "session_id": codexThreadID, "parent_thread_id": codexThreadID, "cwd": "/work/codex-forum", "source": m{"subagent": "other"}}},
	})
	writeLines(t, filepath.Join(home, "session_index.jsonl"), []any{
		m{"id": codexThreadID, "thread_name": "Old title", "updated_at": at(0)},
		m{"id": codexSubID, "thread_name": "Helper", "updated_at": at(1)},
		m{"id": codexThreadID, "thread_name": "Codex forum work", "updated_at": at(2)},
	})
	return home, file
}

func TestACodexConversationReadsLikeAClaudeOne(t *testing.T) {
	_, file := writeCodexHome(t)
	events, info, err := readCodexEvents(file, 8*mb)
	mustOK(t, err)
	eq(t, []string{info.Title, info.Cwd, info.Branch, info.SessionID}, []string{"Codex forum work", "/work/codex-forum", "feature/codex", codexThreadID})
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	eq(t, kinds, []string{"prompt", "call", "result", "call", "call", "call", "result", "call", "wake", "reply"})

	text := digest(t, file, DigestOptions{Account: CodexAccount}).Text
	match(t, text, `^Codex thread "Codex forum work" · codex · codex-forum · branch feature/codex`)
	match(t, text, `User: Fix the codex forum tests`)
	match(t, text, `did: PowerShell, Write, Edit, claude-bridge__send_message, Read; changed /work/codex-forum/src/new\.js, /work/codex-forum/src/posts\.js`)
	match(t, text, `\$ npm test {3}\[failed\]`)
	match(t, text, `Woken by claude-bridge: claude-bridge: 1 new message`)
	match(t, text, `Codex: Fixed: 4 of 4 tests pass\.`)
	notMatch(t, text, `private context`)

	match(t, digest(t, file, DigestOptions{What: "commands"}).Text, `\$ npm test .*\[failed\]\n {6}# tests 4\n {6}# pass 3\n {6}# fail 1\n {6}not ok 2 - posts keep order`)
	files := digest(t, file, DigestOptions{What: "files"}).Text
	match(t, files, `Changed \(2\):\n.*/work/codex-forum/src/(new|posts)\.js\n.*/work/codex-forum/src/(new|posts)\.js\n\nRead \(1\):\n.*/work/codex-forum/shot\.png`)
	match(t, digest(t, file, DigestOptions{What: "messages"}).Text, `sent: claude-bridge__send_message .*Tests fixed`)
	match(t, digest(t, file, DigestOptions{Query: "keep order"}).Text, `result of PowerShell: ….*not ok 2 - posts keep order`)
}

func TestCodexThreadsAreListedAndFoundButNotTheirSubAgents(t *testing.T) {
	home, file := writeCodexHome(t)
	env := Env{"CLAUDE_CONFIG_DIR": t.TempDir(), "CODEX_HOME": home}
	found := ListConversations(env, 1)
	eq(t, len(found), 1, "the sub-agent's thread is left out")
	eq(t, []string{found[0].File, found[0].SessionID}, []string{file, codexThreadID})
	info := WithInfo(found[0])
	eq(t, []string{info.Title, info.Cwd, info.Branch}, []string{"Codex forum work", "/work/codex-forum", "feature/codex"})
	eq(t, FindConversationFile(codexThreadID, env), file)
	eq(t, FindConversationFile("55aa01e5", env), "")
}

func TestCodexThreadsOfTheSameHoursGetIDsOfTheirOwn(t *testing.T) {
	home, file := writeCodexHome(t)
	day := filepath.Dir(file)
	writeLines(t, filepath.Join(day, "rollout-2026-12-13T10-01-00-"+otherThreadID+".jsonl"), []any{
		map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "type": "session_meta", "payload": map[string]any{"id": otherThreadID, "session_id": otherThreadID, "cwd": "/work/other", "source": "exec"}},
	})
	env := Env{"CLAUDE_CONFIG_DIR": t.TempDir(), "CODEX_HOME": home}
	s := openTest(t, tempDB(t))
	defer s.Close()
	b := &Bridge{env: env, Store: s, via: "mcp"}
	found := b.Call("find_sessions", map[string]any{"days": 1}).Content[0]["text"].(string)
	match(t, found, `\(untitled\) \[55aa03\] · codex · other · Codex`)
	match(t, found, `Codex forum work \[55aa01\] · codex · codex-forum · feature/codex · Codex`)
	ref, err := b.conversationFor("55aa03")
	mustOK(t, err)
	eq(t, filepath.Base(ref.file), filepath.Base(day+"/rollout-2026-12-13T10-01-00-"+otherThreadID+".jsonl"))
	_, err = b.conversationFor("019b2f")
	mustFail(t, err, `matches 2 conversations: .*\[55aa0[13]\].*\[55aa0[13]\]`)
	match(t, b.Call("read_session", map[string]any{"session": "55aa03"}).Content[0]["text"].(string), `^Codex thread "\(untitled\)" · .*other`)

	h := setupHooks(t)
	defer h.s.Close()
	for _, id := range []string{codexThreadID, otherThreadID} {
		hook(t, "codex", map[string]any{"session_id": id, "hook_event_name": "SessionStart", "cwd": t.TempDir(), "source": "startup"}, withEnv(h.env, "CODEX_HOME", home)).wait(t)
	}
	one, _ := h.s.Session(codexThreadID)
	two, _ := h.s.Session(otherThreadID)
	eq(t, []string{one.Short, two.Short}, []string{"55aa01", "55aa03"})
}

func TestPatchFilesAndTheIDsInACallsMeta(t *testing.T) {
	patch := "*** Begin Patch\n*** Add File: a.txt\n+x\n*** Update File: dir/b.go\n*** Move to: dir/c.go\n@@\n-a\n+b\n*** Delete File: old.txt\r\n*** End Patch"
	eq(t, patchFiles(jobj{"command": patch}), []string{"a.txt", "dir/b.go", "dir/c.go", "old.txt"})
	eq(t, len(patchFiles(jobj{"command": "Get-ChildItem"})), 0)
	ids := metaIDs(map[string]any{
		"threadId":              codexSubID,
		"x-codex-turn-metadata": `{"session_id":"` + codexThreadID + `","turn_id":"t9"}`,
		"parent_thread_id":      otherThreadID,
		"callId":                "c1",
	})
	eq(t, ids, []string{codexThreadID, codexSubID}, "the session first, a parent never")
}

func TestACodexThreadStaysActiveLongerSoItsClaimsHold(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	now := NowMS()
	tenMinutesAgo := now - 10*60_000
	codex := join(t, s, codexThreadID, "Codex work", CodexAccount, tenMinutesAgo, func(in *SessionInput) { in.Entrypoint = CodexEntrypoint })
	claude := join(t, s, "local_c1", "Claude work", "alpha@", tenMinutesAgo)
	beta := join(t, s, "local_b2", "Beta", "beta@", now)
	eq(t, []bool{IsLive(codex, now), IsLive(claude, now)}, []bool{true, false})
	task := mustRes(t)(TaskResource("deploy"))
	_, err := s.Claim(codex, []Resource{task}, "", 0, tenMinutesAgo)
	mustOK(t, err)
	held, err := s.Conflicts(beta.Key, task.Resource, now)
	mustOK(t, err)
	eq(t, len(held), 1, "an idle Codex thread's claim still holds")
	claims, err := s.ListClaims(now)
	mustOK(t, err)
	eq(t, len(claims), 1)
	live, err := s.LiveSessions(now)
	mustOK(t, err)
	var names []string
	for _, r := range live {
		names = append(names, r.Name)
	}
	sort.Strings(names)
	eq(t, names, []string{"Beta", "Codex work"})
	held, _ = s.Conflicts(beta.Key, task.Resource, now+CodexLiveMS)
	eq(t, len(held), 0, "after half an hour without a step it lapses")
}

func codexInput(event string, cwd string, extra map[string]any) map[string]any {
	in := map[string]any{"session_id": codexThreadID, "hook_event_name": event, "cwd": cwd, "model": "a-model", "permission_mode": "default", "transcript_path": nil}
	for k, v := range extra {
		in[k] = v
	}
	return in
}

func TestCodexHooksJoinTellUnreadAddTheThreadGuardEditsAndContinueTheTurn(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	codexHome, _ := writeCodexHome(t)
	env := withEnv(h.env, "CODEX_HOME", codexHome)
	main, wt := fakeRepoWithWorktree(t)
	type m = map[string]any

	r := hook(t, "codex", codexInput("SessionStart", main, m{"source": "startup"}), env).wait(t)
	eq(t, r.code, 0)
	text := hookOut(t, r)["additionalContext"].(string)
	match(t, text, `^claude-bridge: you are Codex forum work \[55aa01\] on codex`)
	match(t, text, `- Alpha \[a1\] · alpha@`)
	match(t, text, `send_message reaches any of them, and an idle one wakes up for it\. Messages for you arrive at the end of your turn; when you are idle, the bridge wakes you`)
	row, _ := h.s.Session(codexThreadID)
	eq(t, []string{row.Entrypoint, row.Account, row.Via, row.Short, row.Project}, []string{CodexEntrypoint, CodexAccount, "mcp", "55aa01", "repo"})

	_, err := h.s.Send(h.a, row, "Are the codex tests green?", true, 0, NowMS())
	mustOK(t, err)
	r = hook(t, "codex", codexInput("UserPromptSubmit", main, m{"prompt": "go on", "turn_id": "t2"}), env).wait(t)
	match(t, hookOut(t, r)["additionalContext"].(string), `you have 1 unread message from other sessions \(Alpha \[a1\] \(alpha@\)\)\. Read them with read_messages`)
	r = hook(t, "codex", codexInput("UserPromptSubmit", main, m{"prompt": "a task", "agent_id": "sub1", "agent_type": "worker"}), env).wait(t)
	eq(t, []any{r.code, r.stdout}, []any{0, ""}, "a sub-agent's prompt is its thread's")

	for _, tool := range []string{"mcp__claude-bridge__send_message", "mcp__claude_bridge__send_message"} {
		r = hook(t, "codex", codexInput("PreToolUse", main, m{"tool_name": tool, "tool_use_id": "c1", "tool_input": m{"to": "Alpha", "text": "hi"}}), env).wait(t)
		out := hookOut(t, r)
		eq(t, out["permissionDecision"], "allow")
		eq(t, out["updatedInput"], map[string]any{"to": "Alpha", "text": "hi", "_thread": codexThreadID})
	}

	_, err = h.s.Claim(h.b, []Resource{mustRes(t)(PathResource("src/app.js", main))}, "", 0, NowMS())
	mustOK(t, err)
	patch := "*** Begin Patch\n*** Update File: src/free.js\n@@\n-a\n+b\n*** Update File: " + filepath.Join(wt, "src", "app.js") + "\n@@\n-a\n+b\n*** End Patch"
	r = hook(t, "codex", codexInput("PreToolUse", main, m{"tool_name": "apply_patch", "tool_input": m{"command": patch}}), env).wait(t)
	out := hookOut(t, r)
	eq(t, out["permissionDecision"], "deny")
	match(t, out["permissionDecisionReason"].(string), `repo/src/app\.js is claimed by another session, Beta \[b2\] \(beta@\)`)
	free := "*** Begin Patch\n*** Add File: src/free.js\n+b\n*** End Patch"
	r = hook(t, "codex", codexInput("PreToolUse", main, m{"tool_name": "apply_patch", "tool_input": m{"command": free}}), env).wait(t)
	eq(t, []any{r.code, r.stdout}, []any{0, ""})
	r = hook(t, "codex", codexInput("PreToolUse", main, m{"tool_name": "Bash", "tool_input": m{"command": "ls"}}), env).wait(t)
	eq(t, []any{r.code, r.stdout}, []any{0, ""})

	r = hook(t, "codex", codexInput("Stop", main, m{"stop_hook_active": false, "last_assistant_message": "done", "turn_id": "t2"}), env).wait(t)
	var stop map[string]any
	mustOK(t, json.Unmarshal([]byte(r.stdout), &stop))
	eq(t, stop["decision"], "block", "the turn goes on with the message")
	match(t, stop["reason"].(string), `1 new message for you .*\n#1 from Alpha \[a1\] \(alpha@\): Are the codex tests green\?\nRead them in full with read_messages`)
	r = hook(t, "codex", codexInput("Stop", main, m{"stop_hook_active": true, "last_assistant_message": "ok", "turn_id": "t2"}), env).wait(t)
	eq(t, []any{r.code, r.stdout}, []any{0, ""}, "a message continues a turn once")

	_, err = h.s.Claim(row, []Resource{mustRes(t)(TaskResource("codex task"))}, "", 0, NowMS())
	mustOK(t, err)
	r = hook(t, "codex", codexInput("SessionEnd", main, m{"reason": "exit"}), env).wait(t)
	eq(t, r.code, 0)
	row, _ = h.s.Session(codexThreadID)
	eq(t, row.ClosedAt != 0, true, "off the bridge")
	held, _ := h.s.ListClaims(NowMS())
	for _, c := range held {
		eq(t, c.OwnerKey != codexThreadID, true, "its claims end")
	}
	mustOK(t, h.s.Touch(codexThreadID, NowMS()+ReopenMS+1))
	claims, _ := h.s.ClaimsOf(codexThreadID, NowMS()+ReopenMS+1)
	eq(t, len(claims), 0, "and do not come back with it")
}

func TestTheServerCodexStartsKnowsTheThreadFromTheHookOrFromItsMeta(t *testing.T) {
	home := t.TempDir()
	codexHome, _ := writeCodexHome(t)
	s := openTest(t, filepath.Join(home, "bridge.db"))
	defer s.Close()
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0, func(in *SessionInput) { in.SessionID, in.Via = "sid-a", "mcp" })
	env := map[string]string{"CLAUDE_BRIDGE_HOME": home, "CLAUDE_CONFIG_DIR": filepath.Join(home, "claude-config"), "CODEX_HOME": codexHome, "BRIDGE_TEST_MODE": "serve-codex"}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = cleanEnv(env)
	cmd.Dir = t.TempDir()
	srv := launch(t, cmd)
	defer srv.close()
	type m = map[string]any

	init := srv.request("initialize", m{"protocolVersion": "2025-06-18"})
	match(t, init["result"].(m)["instructions"].(string), `links this Codex thread`)
	hints := map[string]any{}
	for _, tool := range srv.request("tools/list", nil)["result"].(m)["tools"].([]any) {
		hints[tool.(m)["name"].(string)] = tool.(m)["annotations"]
	}
	eq(t, hints["who"], m{"readOnlyHint": true, "openWorldHint": false})
	eq(t, hints["send_message"], m{"readOnlyHint": false, "openWorldHint": false, "destructiveHint": false})
	eq(t, hints["write_note"], m{"readOnlyHint": false, "openWorldHint": false, "destructiveHint": true})

	result := srv.request("tools/call", m{"name": "who", "arguments": m{}})["result"].(m)
	eq(t, result["isError"], true)
	match(t, result["content"].([]any)[0].(m)["text"].(string), `does not know yet which Codex thread this is.*trust the claude-bridge hooks`)

	who := srv.tool("who", m{"_thread": codexThreadID})
	match(t, who, `^You: Codex forum work \[55aa01\] · codex · Codex · codex-forum · last step \d\d:\d\d`)
	match(t, who, `- Alpha \[a1\] · alpha@`)
	match(t, who, `send_message reaches any of them by name or \[id\]`)

	sent := srv.request("tools/call", m{"name": "send_message", "arguments": m{"to": "Alpha", "text": "Tests fixed"},
		"_meta": m{"x-codex-turn-metadata": `{"session_id":"` + codexThreadID + `","turn_id":"t9"}`, "parent_thread_id": otherThreadID}})
	match(t, sent["result"].(m)["content"].([]any)[0].(m)["text"].(string), `^Sent to Alpha \[a1\] \(alpha@\), message #1\.`)
	unread, err := s.Unread(a.Key)
	mustOK(t, err)
	eq(t, []string{unread[0].FromLabel, unread[0].Body}, []string{"Codex forum work [55aa01] (codex)", "Tests fixed"})

	alpha := &Bridge{env: Env(withEnv(env, CodexWakeEnv, "off")), Store: s, via: "mcp", Self: inputOf(a)}
	answer := alpha.Call("send_message", map[string]any{"to": "55aa01", "text": "Are you done?"})
	match(t, answer.Content[0]["text"].(string), `^Sent to Codex forum work \[55aa01\] \(codex\), message #2\. It is an idle Codex thread the bridge cannot wake: waking Codex threads is off`)
}

func TestSetupAddsTheBridgeToCodexAndTakesItOutCleanly(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".claude-bridge")
	config := t.TempDir()
	codexHome := t.TempDir()
	env := Env{"CLAUDE_BRIDGE_HOME": home, "CLAUDE_CONFIG_DIR": config, "CLAUDE_BRIDGE_NO_CLI": "1", "CODEX_HOME": codexHome}
	configFile, hooksFile := filepath.Join(codexHome, "config.toml"), filepath.Join(codexHome, "hooks.json")
	toml := "model = \"a-model\"\r\n\r\n[mcp_servers.other]\r\ncommand = \"x\"\r\n" // line ends as a Windows editor writes them
	theirs := `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "echo their own"}]}]}}`
	mustOK(t, os.WriteFile(configFile, []byte(toml), 0o644))
	mustOK(t, os.WriteFile(hooksFile, []byte(theirs), 0o644))
	p := InstallPaths(home)

	var out strings.Builder
	eq(t, Setup(nil, env, &out), 0, out.String())
	match(t, out.String(), `config\.toml: MCP server "claude-bridge" -> \S+ serve --codex`)
	match(t, out.String(), `hooks\.json: hooks SessionStart, UserPromptSubmit, PreToolUse \(edits, bridge tools\), Stop \(messages\), SessionEnd`)
	data, _ := os.ReadFile(configFile)
	eq(t, string(data), toml, "a dry run changes nothing")

	out.Reset()
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	match(t, out.String(), `trust the claude-bridge hooks`)
	data, _ = os.ReadFile(configFile)
	eq(t, string(data), toml+"\r\n"+strings.Join(codexEntryLines(p), "\r\n")+"\r\n")
	match(t, string(data), "\\[mcp_servers\\.claude-bridge\\]\r\ncommand = \"\\S+claude-bridge(\\.exe)?\"\r\nargs = \\[\"serve\", \"--codex\"\\]\r\n")
	hooks, err := readOrdered(hooksFile)
	mustOK(t, err)
	eq(t, len(path(t, hooks, "hooks", "Stop").([]any)), 2, "their own Stop hook and the bridge's")
	eq(t, path(t, hooks, "hooks", "Stop", 0, "hooks", 0, "command"), "echo their own")
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "Stop", "SessionEnd"} {
		entries := path(t, hooks, "hooks", event).([]any)
		eq(t, path(t, entries[len(entries)-1], "hooks", 0, "command"), CodexHookCommand(p), event)
	}
	eq(t, path(t, hooks, "hooks", "PreToolUse", 0, "matcher"), `^(apply_patch|Edit|Write)$|^mcp__claude.bridge__`)
	eq(t, CompactJSON(path(t, hooks, "hooks", "SessionEnd", 0, "hooks", 0, "timeout")), "3", "Codex allows SessionEnd 3 seconds")
	backups, _ := os.ReadDir(filepath.Join(home, "backups"))
	eq(t, len(backups), 1)
	kept, _ := os.ReadFile(filepath.Join(home, "backups", backups[0].Name(), "config.toml"))
	eq(t, string(kept), toml, "the backup holds Codex's settings as they were")
	doctor := Doctor(env)
	match(t, doctor, `OK +Codex: MCP server "claude-bridge"`)
	match(t, doctor, `OK +Codex: hooks in `)

	out.Reset()
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	match(t, out.String(), `config\.toml: no change`)
	match(t, out.String(), `hooks\.json: no change`)
	backups, _ = os.ReadDir(filepath.Join(home, "backups"))
	eq(t, len(backups), 1, "nothing to change: no new backup")

	// Codex writes its trust in the hooks after the entry, and a tool's approval in it.
	data, _ = os.ReadFile(configFile)
	codexWrote := strings.Replace(string(data), "args = [\"serve\", \"--codex\"]\r\n",
		"args = [\"serve\", \"--codex\"]\r\n\r\n[mcp_servers.claude-bridge.tools.who]\r\napproval_mode = \"approve\"\r\n\r\n[hooks.state.\"bridge:session_start:0:0\"]\r\ntrusted_hash = \"abc\"\r\n", 1)
	mustOK(t, os.WriteFile(configFile, []byte(codexWrote), 0o644))
	out.Reset()
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	match(t, out.String(), `config\.toml: no change`)
	match(t, Doctor(env), `OK +Codex: MCP server "claude-bridge"`)

	out.Reset()
	eq(t, Setup([]string{"remove", "--apply"}, env, &out), 0, out.String())
	data, _ = os.ReadFile(configFile)
	eq(t, string(data), toml+"\r\n[hooks.state.\"bridge:session_start:0:0\"]\r\ntrusted_hash = \"abc\"\r\n", "config.toml is as it was, with what Codex wrote outside the entry")
	hooks, _ = readOrdered(hooksFile)
	eq(t, sameJSON(hooks, parsed(t, theirs)), true, CompactJSON(hooks))
}

func TestSetupLeavesACodexEntryItDidNotWriteAlone(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".claude-bridge")
	codexHome := t.TempDir()
	env := Env{"CLAUDE_BRIDGE_HOME": home, "CLAUDE_CONFIG_DIR": t.TempDir(), "CLAUDE_BRIDGE_NO_CLI": "1", "CODEX_HOME": codexHome}
	toml := "[mcp_servers.claude-bridge]\ncommand = \"their own\"\n"
	mustOK(t, os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(toml), 0o644))
	var out strings.Builder
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	match(t, out.String(), `Codex: left as it is: its config\.toml already has an MCP server named claude-bridge that setup did not write`)
	data, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	eq(t, string(data), toml)
	_, err := os.Stat(filepath.Join(codexHome, "hooks.json"))
	eq(t, os.IsNotExist(err), true, "no hooks without the server")
}

func TestTheCodexEntryComesOutAsItWentInAndKeepsWhatCodexWrote(t *testing.T) {
	p := PathsFor("/home/someone/.claude-bridge", "claude-bridge")
	entry := strings.Join(codexEntryLines(p), "\n") + "\n"
	for _, c := range [][2]string{{"", ""}, {"a = 1\n", "a = 1\n"}, {"a = 1\n\n", "a = 1\n\n"}, {"a = 1\r\n[t]\r\nb = 2\r\n", "a = 1\r\n[t]\r\nb = 2\r\n"},
		{"a = 1", "a = 1\n"}} { // a last line without its line end gets one
		with, err := WithCodexEntry(c[0], p)
		mustOK(t, err)
		again, err := WithCodexEntry(with, p)
		mustOK(t, err)
		eq(t, again, with, "a second run changes nothing")
		eq(t, WithoutCodexEntry(with), c[1], "removed, the text is as it was: "+c[0])
	}

	// Tables Codex puts after the entry stay; keys and sub-tables it puts in it stay until it goes.
	later := "x = 1\n\n" + entry + "[projects.'/work']\ntrust_level = \"trusted\"\n"
	eq(t, WithoutCodexEntry(later), "x = 1\n\n[projects.'/work']\ntrust_level = \"trusted\"\n")
	moved := strings.Replace(entry, "command = "+tomlString(p.Binary), `command = "/old/place/claude-bridge"`, 1) +
		"default_tools_approval_mode = \"approve\"\n\n[mcp_servers.claude-bridge.tools.who]\napproval_mode = \"approve\"\n"
	updated, err := WithCodexEntry("a = 1\n\n"+moved, p)
	mustOK(t, err)
	eq(t, updated, "a = 1\n\n"+entry+"default_tools_approval_mode = \"approve\"\n\n[mcp_servers.claude-bridge.tools.who]\napproval_mode = \"approve\"\n", "only the program's place changes")
	eq(t, WithoutCodexEntry(updated), "a = 1\n")
	noArgs := "a = 1\n\n" + strings.Replace(entry, `args = ["serve", "--codex"]`+"\n", "enabled = false\n", 1)
	fixed, err := WithCodexEntry(noArgs, p)
	mustOK(t, err)
	eq(t, fixed, "a = 1\n\n"+strings.Join(codexEntryLines(p)[:2], "\n")+"\n"+`args = ["serve", "--codex"]`+"\ncommand = "+tomlString(p.Binary)+"\nenabled = false\n")

	// The first 0.5.0 build closed the entry with a line Codex may move past its own tables.
	old := "x = 1\n\n# >>> claude-bridge (written by \"claude-bridge setup\"; \"claude-bridge setup remove\" takes it out)\n" +
		strings.Join(codexEntryLines(p)[1:], "\n") + "\n[hooks.state.\"k\"]\ntrusted_hash = \"h\"\n# <<< claude-bridge\n"
	now, err := WithCodexEntry(old, p)
	mustOK(t, err)
	eq(t, now, "x = 1\n\n"+entry+"[hooks.state.\"k\"]\ntrusted_hash = \"h\"\n")
	eq(t, WithoutCodexEntry(old), "x = 1\n\n[hooks.state.\"k\"]\ntrusted_hash = \"h\"\n")

	for text, want := range map[string]string{
		"mcp_servers = { other = { command = \"x\" } }\n":                   `on one line`,
		"[mcp_servers]\nclaude-bridge = { command = \"x\" }\n":              `setup did not write`,
		"mcp_servers.claude-bridge.command = \"x\"\n":                       `setup did not write`,
		"[mcp_servers.claude-bridge]\ncommand = \"theirs\"\n":               `setup did not write`,
		"# claude-bridge setup\n[mcp_servers.claude-bridge]\nargs = [\n]\n": `written in a way setup does not change`,
	} {
		_, err := WithCodexEntry(text, p)
		mustFail(t, err, want)
		eq(t, WithoutCodexEntry(text) == text || strings.HasPrefix(text, "# claude-bridge setup"), true, "what setup did not write stays: "+text)
	}
	_, err = WithCodexEntry("[mcp_servers]\nother = { command = \"x\" }\n", p)
	mustOK(t, err)
}

// fileURL is a folder as Codex names a command's folder.
func fileURL(dir string) string {
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func TestACodexPromptShowsTheUsersWordsAndFilesAndTheBridgesHookTextsAreMessages(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	day := filepath.Join(home, "sessions", "2026", "12", "13")
	mustOK(t, os.MkdirAll(day, 0o755))
	base := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	at := func(s int) string { return base.Add(time.Duration(s) * time.Second).Format(time.RFC3339Nano) }
	written := filepath.Join(work, "terrain.py")
	mustOK(t, os.WriteFile(written, []byte("x"), 0o644))
	changedAt := base.Add(9 * time.Second) // while the command ran, 7.5 to 10 s
	mustOK(t, os.Chtimes(written, changedAt, changedAt))
	shot := filepath.Join(work, "codex-clipboard-1.png")
	type m = map[string]any
	item := func(s int, it m) m {
		return m{"timestamp": at(s), "type": "event_msg", "payload": m{"type": "item_completed", "item": it}}
	}
	file := filepath.Join(day, "rollout-2026-12-13T10-00-00-"+codexThreadID+".jsonl")
	writeLines(t, file, []any{
		m{"timestamp": at(0), "type": "session_meta", "payload": m{"id": codexThreadID, "cwd": work}},
		item(1, m{"type": "UserMessage", "id": "u1", "content": []any{
			m{"type": "text", "text": "\n# Files mentioned by the user:\n\n## codex-clipboard-1.png: " + filepath.ToSlash(shot) + "\n\n## My request:\nWhy is the sea brown?\n"},
			m{"type": "local_image", "path": shot}}}),
		item(10, m{"type": "CommandExecution", "id": "c1", "command": []any{"pwsh.exe", "-Command", "@'\np=Path(\"terrain.py\")\np.write_text(s,'utf-8')\n'@ | python -"},
			"cwd": fileURL(work), "duration": m{"secs": 2, "nanos": 500_000_000}, "aggregated_output": "", "exit_code": 0, "status": "completed"}),
		item(11, m{"type": "HookPrompt", "id": "h1", "fragments": []any{m{"text": "claude-bridge: 1 new message for you from other sessions: #7 from Alpha: Is it done?", "hookRunId": "stop:1"}}}),
		item(12, m{"type": "AgentMessage", "id": "a1", "content": []any{m{"type": "Text", "text": "The sea is blue again."}}}),
	})
	// A sub-agent it started changed a file with apply_patch, in a conversation of its own.
	writeLines(t, filepath.Join(day, "rollout-2026-12-13T10-00-03-"+codexSubID+".jsonl"), []any{
		m{"timestamp": at(3), "type": "session_meta", "payload": m{"id": codexSubID, "session_id": codexThreadID, "parent_thread_id": codexThreadID,
			"agent_nickname": "Lorentz", "cwd": work, "source": m{"subagent": m{"thread_spawn": m{"parent_thread_id": codexThreadID}}}}},
		item(5, m{"type": "FileChange", "id": "f1", "status": "completed", "changes": m{filepath.Join(work, "world.py"): m{"type": "update"}}}),
	})

	overview := digest(t, file, DigestOptions{}).Text
	match(t, overview, `User: Why is the sea brown\? \[attached: `+regexp.QuoteMeta(filepath.ToSlash(shot))+`\]\n`)
	notMatch(t, overview, `Files mentioned`)
	eq(t, strings.Count(overview, "User:"), 1, "the hook's text does not start a turn")
	match(t, overview, `did: PowerShell\n.*\$ @'.*\n\d\d:\d\d Codex: The sea is blue again\.`)
	match(t, digest(t, file, DigestOptions{What: "messages"}).Text, `\d\d:\d\d claude-bridge: 1 new message for you from other sessions: #7 from Alpha: Is it done\?`)
	match(t, digest(t, file, DigestOptions{What: "files"}).Text, `With the work of its 1 sub-agent \(names in brackets\)\.\n\nChanged \(1\):\n\S*\s?\d\d:\d\d `+
		regexp.QuoteMeta(filepath.Join(work, "world.py"))+` \[sub-agent Lorentz\]\n\nChanged by commands \(1; .*\):\n\S*\s?\d\d:\d\d `+regexp.QuoteMeta(written)+`\n`)
}
