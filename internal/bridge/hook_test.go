// The hooks: joining the bridge, what a session learns at start, the unread
// notice, the edit guard, and the background wait that wakes an idle session
// (test/hook.test.js).
package bridge

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

type hookResult struct {
	code           int
	stdout, stderr string
}

type runningHook struct {
	cmd  *exec.Cmd
	done chan hookResult
}

func (h *runningHook) running() bool {
	select {
	case r := <-h.done:
		h.done <- r // put it back for whoever waits
		return false
	default:
		return true
	}
}

func (h *runningHook) wait(t *testing.T) hookResult {
	t.Helper()
	select {
	case r := <-h.done:
		return r
	case <-time.After(30 * time.Second):
		h.cmd.Process.Kill()
		t.Fatal("the hook did not end")
	}
	return hookResult{}
}

func hook(t *testing.T, mode string, input any, env map[string]string) *runningHook {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	all := map[string]string{"BRIDGE_TEST_MODE": "hook", "BRIDGE_TEST_HOOK": mode}
	for k, v := range env {
		all[k] = v
	}
	cmd.Env = cleanEnv(all)
	data, _ := json.Marshal(input)
	cmd.Stdin = strings.NewReader(string(data))
	var stdout, stderr safeBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	mustOK(t, cmd.Start())
	h := &runningHook{cmd: cmd, done: make(chan hookResult, 1)}
	go func() {
		cmd.Wait()
		h.done <- hookResult{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	}()
	return h
}

type hookSetup struct {
	home string
	s    *Store
	a, b *Session
	env  map[string]string
}

func setupHooks(t *testing.T) hookSetup {
	t.Helper()
	home := t.TempDir()
	s := openTest(t, filepath.Join(home, "bridge.db"))
	pid := int64(os.Getpid())
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0, func(in *SessionInput) { in.SessionID, in.Pid, in.Via = "sid-a", pid, "mcp" })
	b := join(t, s, "local_b2", "Beta", "beta@", 0, func(in *SessionInput) { in.SessionID, in.Pid, in.Via = "sid-b", pid, "mcp" })
	env := map[string]string{
		"CLAUDE_BRIDGE_HOME":     home,
		"CLAUDE_CONFIG_DIR":      filepath.Join(home, "claude-config"),
		"CLAUDE_CODE_ENTRYPOINT": "claude-desktop",
		"CLAUDE_PID":             strconv.Itoa(os.Getpid()),
	}
	return hookSetup{home, s, a, b, env}
}

func withEnv(env map[string]string, k, v string) map[string]string {
	out := map[string]string{}
	for key, val := range env {
		out[key] = val
	}
	out[k] = v
	return out
}

func hookOut(t *testing.T, r hookResult) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("stdout %q: %v (stderr %q)", r.stdout, err, r.stderr)
	}
	return out["hookSpecificOutput"].(map[string]any)
}

func TestGuardRefusesAFileAnotherActiveSessionClaimedAllowsItsOwner(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	main, wt := fakeRepoWithWorktree(t)
	_, err := h.s.Claim(h.a, []Resource{mustRes(t)(PathResource("src/app.js", main))}, "new editor", 0, NowMS())
	mustOK(t, err)
	other := hook(t, "guard", map[string]any{"session_id": "sid-b", "cwd": wt, "tool_name": "Edit", "tool_input": map[string]any{"file_path": filepath.Join(wt, "src", "app.js")}}, h.env).wait(t)
	eq(t, other.code, 0)
	out := hookOut(t, other)
	eq(t, out["permissionDecision"], "deny")
	match(t, out["permissionDecisionReason"].(string), `repo/src/app\.js is claimed by another session, Alpha \[a1\] \(alpha@\), since \d\d:\d\d \(new editor\)`)
	owner := hook(t, "guard", map[string]any{"session_id": "sid-a", "cwd": main, "tool_input": map[string]any{"file_path": "src/app.js"}}, h.env).wait(t)
	eq(t, []any{owner.code, owner.stdout}, []any{0, ""})
	unclaimed := hook(t, "guard", map[string]any{"session_id": "sid-b", "cwd": main, "tool_input": map[string]any{"file_path": "src/free.js"}}, h.env).wait(t)
	eq(t, []any{unclaimed.code, unclaimed.stdout}, []any{0, ""})
	noBridge := hook(t, "guard", map[string]any{"session_id": "x", "cwd": main, "tool_input": map[string]any{"file_path": "src/app.js"}}, map[string]string{"CLAUDE_BRIDGE_HOME": t.TempDir()}).wait(t)
	eq(t, []any{noBridge.code, noBridge.stdout}, []any{0, ""}, "no bridge yet: nothing happens")
}

func TestStartTheSessionLearnsWhoItIsWhoElseWorksHandoffsAndUnread(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	now := NowMS()
	_, err := h.s.SetStatus(h.a.Key, "Checkout form", now)
	mustOK(t, err)
	_, err = h.s.Claim(h.a, []Resource{mustRes(t)(TaskResource("push main"))}, "", 0, now)
	mustOK(t, err)
	_, err = h.s.CreateHandoff(HandoffInput{From: h.a, Title: "Search page tests", Body: "Next: finish them"}, now)
	mustOK(t, err)
	_, err = h.s.Send(h.a, h.b, "hello", true, 0, now)
	mustOK(t, err)
	r := hook(t, "start", map[string]any{"session_id": "sid-b", "hook_event_name": "SessionStart", "source": "startup"}, h.env).wait(t)
	text := hookOut(t, r)["additionalContext"].(string)
	match(t, text, `^claude-bridge: you are Beta \[b2\] on beta@`)
	match(t, text, `- Alpha \[a1\] · alpha@ · demo · working on: Checkout form · claimed: push main`)
	match(t, text, `#1 "Search page tests" · from Alpha \[a1\] \(alpha@\)`)
	match(t, text, `You have 1 unread message`)
}

func TestASessionTheBridgeNeverSawJoinsThroughAnyHookWithoutBridgeTools(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	env := withEnv(h.env, "CLAUDE_CODE_HOST_SESSION_ID", "local_c3c3c3c3-0000")
	r := hook(t, "prompt", map[string]any{"session_id": "sid-new", "cwd": t.TempDir()}, env).wait(t)
	match(t, hookOut(t, r)["additionalContext"].(string), `started before it was installed, so it has no bridge tools; use the bridge from your shell tool: "\S+ tool who"`)
	row, _ := h.s.Session("local_c3c3c3c3-0000")
	eq(t, []string{row.SessionID, row.Via, row.Short}, []string{"sid-new", "hook", "c3c3c3"})
	_, err := h.s.Send(h.a, row, "can you see this?", true, 0, NowMS())
	mustOK(t, err)
	notice := hook(t, "prompt", map[string]any{"session_id": "sid-new"}, env).wait(t)
	match(t, hookOut(t, notice)["additionalContext"].(string), `1 unread message .* Read them with \S+ tool read_messages`)
	notMatch(t, notice.stdout, `started before it was installed`)
}

func TestStopWaitsAndWakesTheSessionWhenADirectMessageArrives(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	waiter := hook(t, "stop", map[string]any{"session_id": "sid-b", "hook_event_name": "Stop"}, h.env)
	time.Sleep(1500 * time.Millisecond)
	eq(t, waiter.running(), true, "still waiting")
	w, _ := h.s.WaiterOf(h.b.Key)
	eq(t, w, int64(waiter.cmd.Process.Pid))
	_, err := h.s.Send(h.a, h.b, "Can you check the forum tests?", true, 0, NowMS())
	mustOK(t, err)
	t0 := time.Now()
	r := waiter.wait(t)
	eq(t, r.code, 2, "exit code 2 wakes the model")
	eq(t, time.Since(t0) < 5*time.Second, true, "within a few seconds")
	match(t, r.stderr, `1 new message for you .*\n#1 from Alpha \[a1\] \(alpha@\): Can you check the forum tests\?\nRead them in full with read_messages`)
	eq(t, unreadCount(t, h.s, h.b.Key), 1, "still unread: the session reads it itself")
}

func TestStopASessionWithoutBridgeToolsIsToldHowToAnswerFromItsTerminal(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	c := join(t, h.s, "local_c3", "Gamma", "gamma@", 0, func(in *SessionInput) { in.SessionID, in.Pid, in.Via = "sid-c", int64(os.Getpid()), "hook" })
	waiter := hook(t, "stop", map[string]any{"session_id": "sid-c"}, h.env)
	time.Sleep(1200 * time.Millisecond)
	_, err := h.s.Send(h.a, c, "ping", true, 0, NowMS())
	mustOK(t, err)
	r := waiter.wait(t)
	eq(t, r.code, 2)
	match(t, r.stderr, `no bridge tools .* \S+ tool read_messages ; answer with: \S+ tool send_message to=<id>`)
}

func TestStopANewerWaitReplacesTheOlderAMessageToEveryoneWakesNoOne(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	first := hook(t, "stop", map[string]any{"session_id": "sid-b"}, h.env)
	time.Sleep(800 * time.Millisecond)
	second := hook(t, "stop", map[string]any{"session_id": "sid-b"}, h.env)
	eq(t, first.wait(t).code, 0, "the older wait steps aside")
	_, err := h.s.Send(h.a, nil, "to everyone", true, 0, NowMS())
	mustOK(t, err)
	time.Sleep(3 * time.Second)
	eq(t, second.running(), true, "a message to everyone does not wake")
	second.cmd.Process.Kill()
	second.wait(t)
}

// A restart of the session's tools (its MCP server) closes it and opens it again
// within seconds: the wait goes on and messages still wake it. A real close ends it.
func TestStopKeepsWaitingThroughAToolsRestartAndEndsAfterARealClose(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	waiter := hook(t, "stop", map[string]any{"session_id": "sid-b"}, h.env)
	time.Sleep(1200 * time.Millisecond)
	mustOK(t, h.s.CloseSession(h.b.Key, NowMS()))
	time.Sleep(2500 * time.Millisecond)
	eq(t, waiter.running(), true, "closed a moment ago: its tools may be restarting")
	_, err := h.s.Send(h.a, h.b, "still there?", true, 0, NowMS())
	mustOK(t, err)
	eq(t, waiter.wait(t).code, 2, "a message still wakes it")

	second := hook(t, "stop", map[string]any{"session_id": "sid-b"}, h.env)
	time.Sleep(1200 * time.Millisecond)
	mustOK(t, h.s.CloseSession(h.b.Key, NowMS()-ReopenMS-1000))
	t0 := time.Now()
	eq(t, second.wait(t).code, 0)
	eq(t, time.Since(t0) < 5*time.Second, true, "a real close ends the wait")
}

// The 11-13 bug: CLAUDE_PID named a session that was gone, so the wait ended at
// once and messages could not wake the session.
func TestStopWaitsWithAClaudePidInheritedFromAnotherSession(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	sessions := filepath.Join(h.env["CLAUDE_CONFIG_DIR"], "sessions")
	mustOK(t, os.MkdirAll(sessions, 0o755))
	data, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "sessionId": "sid-b", "hostSessionId": "local_b2", "name": "Beta"})
	mustOK(t, os.WriteFile(filepath.Join(sessions, strconv.Itoa(os.Getpid())+".json"), data, 0o644))
	waiter := hook(t, "stop", map[string]any{"session_id": "sid-b"}, withEnv(h.env, "CLAUDE_PID", "999999"))
	time.Sleep(3 * time.Second)
	eq(t, waiter.running(), true, "the session's own process runs, so it keeps waiting")
	_, err := h.s.Send(h.a, h.b, "still there?", true, 0, NowMS())
	mustOK(t, err)
	eq(t, waiter.wait(t).code, 2)
}

func TestStopDoesNothingInHeadlessRunsAndEndsOnceTheSessionIsGone(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	headless := hook(t, "stop", map[string]any{"session_id": "sid-b"}, withEnv(h.env, "CLAUDE_CODE_ENTRYPOINT", "sdk-cli")).wait(t)
	eq(t, headless.code, 0)
	t0 := time.Now()
	gone := hook(t, "stop", map[string]any{"session_id": "sid-b"}, withEnv(h.env, "CLAUDE_PID", "999999")).wait(t)
	eq(t, gone.code, 0)
	eq(t, time.Since(t0) < 6*time.Second, true, "notices the session ended")
}

func TestAProgramThatGotADeadSessionsIDIsNotTakenForIt(t *testing.T) {
	me := int64(os.Getpid())
	started := processStarted(me)

	eq(t, IsListening(&Session{WaiterPid: me}), true, "the waiter is the bridge's program")
	eq(t, IsListening(&Session{WaiterPid: int64(os.Getppid())}), false, "another program got the waiter's id")

	config := t.TempDir()
	env := Env{"CLAUDE_CONFIG_DIR": config}
	record := filepath.Join(config, "sessions", strconv.FormatInt(me, 10)+".json")
	mustOK(t, os.MkdirAll(filepath.Dir(record), 0o755))
	mustOK(t, os.WriteFile(record, []byte(`{"pid":`+strconv.FormatInt(me, 10)+`,"sessionId":"s-1","hostSessionId":"local_r1"}`), 0o644))
	eq(t, len(RunningSessionRecords(env)), 1, "its process wrote the record")
	old := time.UnixMilli(started - 60_000)
	mustOK(t, os.Chtimes(record, old, old))
	eq(t, len(RunningSessionRecords(env)), 0, "the record is older than the process with its id: that session crashed")

	s := openTest(t, tempDB(t))
	defer s.Close()
	putWake(t, s, codexWake{Pid: me, Started: started, At: NowMS()})
	eq(t, readCodexWake(s, codexThreadID).running(NowMS()), true)
	putWake(t, s, codexWake{Pid: me, Started: started - 60_000, At: NowMS()})
	eq(t, readCodexWake(s, codexThreadID).running(NowMS()), false, "the waker is gone, and another program got its id")
}

// junction makes the kind of link a project moved to another drive leaves in
// its old place (a symbolic link outside Windows).
func junction(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Skipf("mklink: %s", out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
}

func TestAFileReachedThroughAJunctionIsOneClaim(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	main, wt := fakeRepoWithWorktree(t)
	if real, ok := finalPath(main); ok {
		main = real
	}
	moved := filepath.Join(t.TempDir(), "Moved Project")
	junction(t, moved, main)
	throughLink := mustRes(t)(PathResource("src/app.js", moved))
	direct := mustRes(t)(PathResource("src/app.js", main))
	eq(t, throughLink.Resource, direct.Resource)
	eq(t, throughLink.Label, "repo/src/app.js")
	eq(t, throughLink.Alias != "" && throughLink.Alias != direct.Resource, true, "the key older versions gave the path as written")
	eq(t, direct.Alias, "")
	eq(t, mustRes(t)(PathResource("src/new/file.js", moved)).Resource, mustRes(t)(PathResource("src/new/file.js", main)).Resource, "a file not made yet")
	mustOK(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(moved, ".git", "worktrees", "wt1")+"\n"), 0o644))
	eq(t, mustRes(t)(PathResource("src/app.js", wt)).Resource, direct.Resource, "a worktree made through the junction")

	edit := func(cwd string) hookResult {
		return hook(t, "guard", map[string]any{"session_id": "sid-b", "cwd": cwd, "tool_name": "Edit", "tool_input": map[string]any{"file_path": "src/app.js"}}, h.env).wait(t)
	}
	for _, c := range []struct {
		claimed       Resource
		editFrom, why string
	}{
		{direct, moved, "claimed in the folder, edited through the junction"},
		{throughLink, main, "claimed through the junction, edited in the folder"},
		{Resource{Resource: throughLink.Alias, Label: throughLink.Label, Kind: "file"}, moved, "an older version's claim on the path as written"},
	} {
		r, err := h.s.Claim(h.a, []Resource{c.claimed}, "", 0, NowMS())
		mustOK(t, err)
		eq(t, r.OK, true, c.why)
		eq(t, hookOut(t, edit(c.editFrom))["permissionDecision"], "deny", c.why)
		clash, err := h.s.Claim(h.b, []Resource{throughLink}, "", 0, NowMS())
		mustOK(t, err)
		eq(t, clash.OK, false, c.why)
		_, err = h.s.Release(h.a, []string{throughLink.Resource, throughLink.Alias}, false, false)
		mustOK(t, err)
	}
	eq(t, []any{edit(moved).stdout, edit(main).stdout}, []any{"", ""}, "released: both paths are free")
}

// Claude Code waits for the start and prompt hooks: one that takes too long
// answers nothing rather than hold the session up.
func TestAHookThatTakesTooLongAnswersNothingRatherThanHoldTheSessionUp(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var out bytes.Buffer
	began := time.Now()
	code := withDeadline(100*time.Millisecond, &out, func(w io.Writer) int {
		<-release
		io.WriteString(w, "too late")
		return 2
	})
	eq(t, []any{code, out.String()}, []any{0, ""})
	eq(t, time.Since(began) < 5*time.Second, true, "it did not wait for the work")
	code = withDeadline(5*time.Second, &out, func(w io.Writer) int {
		io.WriteString(w, "in time")
		return 0
	})
	eq(t, []any{code, out.String()}, []any{0, "in time"})
	eq(t, waitFor < 43200*time.Second, true, "the waiting hook ends before the 12 hours its settings give it")
}
