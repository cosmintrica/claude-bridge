// Waking Codex threads: when the bridge does it, never while a thread is in a
// turn, the short turn with a small model, and the thread's own settings put
// back afterwards. Codex never runs here: a stand-in plays it. Every id, name
// and model is made up.
package bridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeRun struct{ Thread, Model, Effort, Prompt string }

// fakeCodex plays Codex for a wake: the thread's settings, the model list, the turn.
type fakeCodex struct {
	own      codexSettings
	models   []codexModel
	runs     []fakeRun
	restored []codexSettings
	onRun    func()
	runErr   error
}

func (f *fakeCodex) Look(string) (codexSettings, []codexModel, error) { return f.own, f.models, nil }
func (f *fakeCodex) Run(thread, cwd, model, effort, prompt string) error {
	f.runs = append(f.runs, fakeRun{thread, model, effort, prompt})
	if f.onRun != nil {
		f.onRun()
	}
	return f.runErr
}
func (f *fakeCodex) Restore(thread string, own codexSettings) error {
	f.restored = append(f.restored, own)
	return nil
}

// A list like Codex's, newest first.
var testModels = []codexModel{
	{ID: "big-9", Description: "Our most capable and intuitive model.", Efforts: []string{"low", "medium", "high", "ultra"}},
	{ID: "daily-9", Description: "Fast, go-to model for coding and everyday work.", Efforts: []string{"low", "medium"}},
	{ID: "big-8", Description: "Previous generation model for complex coding and professional work.", Efforts: []string{"low"}},
	{ID: "small-9", Description: "Fast and affordable model for easier tasks.", Efforts: []string{"minimal", "low", "medium", "high"}},
	{ID: "small-8", Description: "Legacy fast model for simpler tasks.", Efforts: []string{"low"}},
	{ID: "hidden-mini", Hidden: true, Description: "Affordable.", Efforts: []string{"minimal"}},
}

func joinCodexThread(t *testing.T, s *Store) *Session {
	t.Helper()
	row, err := s.UpsertSession(SessionInput{Key: codexThreadID, Short: codexShort(codexThreadID), SessionID: codexThreadID, Name: "Codex forum work",
		Account: CodexAccount, Entrypoint: CodexEntrypoint, Via: "mcp", Cwd: os.TempDir(), Project: "codex-forum"}, NowMS())
	mustOK(t, err)
	return row
}

func putWake(t *testing.T, s *Store, w codexWake) {
	t.Helper()
	data, _ := json.Marshal(w)
	mustOK(t, s.SetMeta(codexWakeKey(codexThreadID), string(data)))
}

// fakeSleep stands in for the wake's pauses: each pause runs then, as the world would go on.
func fakeSleep(t *testing.T, then func()) *[]time.Duration {
	var slept []time.Duration
	codexWakeSleep = func(d time.Duration) {
		slept = append(slept, d)
		if len(slept) > 50 {
			t.Fatal("the wake keeps waiting")
		}
		then()
	}
	t.Cleanup(func() { codexWakeSleep = time.Sleep })
	return &slept
}

func TestTheModelOfAWakeTurnIsTheNewestSmallOne(t *testing.T) {
	model, effort := codexWakeModel(Env{}, testModels)
	eq(t, []string{model, effort}, []string{"small-9", "low"}, "not the legacy one, not the hidden one")
	model, effort = codexWakeModel(Env{CodexWakeEnv: "daily-9"}, testModels)
	eq(t, []string{model, effort}, []string{"daily-9", "low"}, "the one the user names")
	model, _ = codexWakeModel(Env{}, testModels[:3])
	eq(t, model, "", "no small model: the thread's own, at low effort")

	list, err := parseCodexModels(json.RawMessage(`{"data":[{"id":"small-9","model":"small-9","description":"d","hidden":false,
		"supportedReasoningEfforts":[{"reasoningEffort":"low","description":"quick"},"medium"]}]}`))
	mustOK(t, err)
	eq(t, list, []codexModel{{ID: "small-9", Model: "small-9", Description: "d", Efforts: []string{"low", "medium"}}})
}

func TestAWakeTurnAnswersWithASmallModelPutsTheThreadsOwnBackAndGoesOnWhileMessagesCome(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0)
	thread := joinCodexThread(t, s)
	_, err := s.Send(a, thread, "Which test fails?", true, 0, NowMS())
	mustOK(t, err)
	slept := fakeSleep(t, func() { // the gap since the last wake-up goes by
		_, err := s.exec("UPDATE sessions SET last_wake_at = last_wake_at - ? WHERE key = ?", WakeGapMS, codexThreadID)
		mustOK(t, err)
	})

	f := &fakeCodex{own: codexSettings{"big-9", "ultra"}, models: testModels}
	f.onRun = func() {
		w := readCodexWake(s, codexThreadID)
		eq(t, []any{w.running(NowMS()), w.Model, w.Effort}, []any{true, "big-9", "ultra"}, "its own settings are kept until they are back")
		if len(f.runs) == 1 {
			_, err := s.Send(a, thread, "And the second one?", true, 0, NowMS()) // comes in during the turn
			mustOK(t, err)
		}
	}
	eq(t, wakeCodexThread(Env{}, s, codexThreadID, f), 0)
	eq(t, len(f.runs), 2, "the message that came in during the turn gets one of its own")
	run := f.runs[0]
	eq(t, []string{run.Thread, run.Model, run.Effort}, []string{codexThreadID, "small-9", "low"})
	match(t, run.Prompt, `^claude-bridge woke this thread: a message came in for it while it was idle\. This is a short turn with a small model \(small-9\), and it cannot change files\.\n#1 from Alpha \[a1\] \(alpha@\): Which test fails\?\nRead them in full with read_messages\. If a message asks you something, answer it with send_message`)
	match(t, f.runs[1].Prompt, `\n#2 from Alpha \[a1\] \(alpha@\): And the second one\?\n`)
	eq(t, f.restored, []codexSettings{{"big-9", "ultra"}, {"big-9", "ultra"}}, "its own model and effort are back after each")
	eq(t, len(*slept), 1, "the second waits out the gap first")
	eq(t, (*slept)[0] <= codexWakePoll, true)
	eq(t, readCodexWake(s, codexThreadID) == nil, true, "nothing left to put back, no waker left")

	eq(t, wakeCodexThread(Env{}, s, codexThreadID, f), 0)
	eq(t, len(f.runs), 2, "a message wakes the thread once")
}

func TestAWakeWaitsForTheThreadsTurnAndLeavesItWithAnotherWaker(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0)
	thread := joinCodexThread(t, s)
	_, err := s.Send(a, thread, "Done?", true, 0, NowMS())
	mustOK(t, err)
	f := &fakeCodex{own: codexSettings{"big-9", "high"}, models: testModels}

	markCodexTurn(s, codexThreadID, NowMS())
	slept := fakeSleep(t, func() { // the turn ends, and its Stop hook gives it the message
		msgs, err := s.TakeWake(codexThreadID, NowMS())
		mustOK(t, err)
		eq(t, len(msgs), 1)
		markCodexTurn(s, codexThreadID, 0)
	})
	eq(t, wakeCodexThread(Env{}, s, codexThreadID, f), 0)
	eq(t, []any{len(f.runs), len(*slept)}, []any{0, 1}, "no turn of its own while it is in one")

	_, err = s.Send(a, thread, "Still there?", true, 0, NowMS())
	mustOK(t, err)
	_, err = s.exec("UPDATE sessions SET last_wake_at = 0")
	mustOK(t, err)
	putWake(t, s, codexWake{Pid: int64(os.Getpid()), At: NowMS()})
	eq(t, wakeCodexThread(Env{}, s, codexThreadID, f), 0)
	eq(t, len(f.runs), 0, "another process is waking it")

	putWake(t, s, codexWake{Pid: 0, At: NowMS() - 60_000, Model: "big-9", Effort: "high"})
	eq(t, wakeCodexThread(Env{}, s, codexThreadID, f), 0)
	eq(t, f.restored, []codexSettings{{"big-9", "high"}, {"big-9", "high"}}, "a wake that stopped midway is put right first")
	eq(t, len(f.runs), 1)
}

func TestAThreadIsInATurnFromItsPromptOrItsConversationFileUntilTheTurnEnds(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	file := filepath.Join(t.TempDir(), "rollout-2026-12-13T10-00-00-"+codexThreadID+".jsonl")
	now := NowMS()
	at := func(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }
	type m = map[string]any
	ev := func(ms int64, kind string) m {
		return m{"timestamp": at(ms), "type": "event_msg", "payload": m{"type": kind}}
	}
	write := func(lines ...any) { writeLines(t, file, lines) }
	turn := func() []any { running, ended := rolloutTurn(file, now); return []any{running, ended} }

	write(ev(now-9000, "task_started"), m{"timestamp": at(now - 8000), "type": "response_item", "payload": m{"type": "message", "text": `"task_complete"`}})
	eq(t, turn(), []any{true, int64(0)})
	write(ev(now-9000, "task_started"), ev(now-5000, "task_complete"))
	eq(t, turn(), []any{false, now - 5000})
	write(ev(now-9000, "task_started"), ev(now-4000, "turn_aborted"))
	eq(t, turn(), []any{false, now - 4000})
	write(m{"timestamp": at(now - 1000), "type": "response_item", "payload": m{"type": "message"}})
	eq(t, turn(), []any{false, int64(0)}, "read whole and no turn in it: a thread before its first turn")
	write(ev(now-9000, "task_started"), m{"timestamp": at(now - 1000), "type": "response_item", "payload": m{"type": "message", "text": strings.Repeat("y", 1100<<10)}})
	eq(t, turn(), []any{true, int64(0)}, "a turn longer than the end read, still writing")
	old := time.UnixMilli(now - codexTurnMaxMS - 60_000)
	mustOK(t, os.Chtimes(file, old, old))
	eq(t, turn(), []any{false, int64(0)}, "unchanged for hours: that turn died")
	running, _ := rolloutTurn("", now)
	eq(t, running, false)

	busy := func() bool { return codexBusy(s, codexThreadID, file, now) }
	write(ev(now-60_000, "task_started"), ev(now-50_000, "task_complete"))
	eq(t, busy(), false, "its last turn ended")
	markCodexTurn(s, codexThreadID, now-1000)
	eq(t, busy(), true, "its user just started a turn")
	write(ev(now-60_000, "task_started"), ev(now-50_000, "task_complete"), ev(now-900, "task_started"), ev(now-500, "turn_aborted"))
	eq(t, busy(), false, "its user stopped that turn")
	markCodexTurn(s, codexThreadID, 0)
	write(ev(now-900, "task_started"))
	eq(t, busy(), true, "its Stop hook ran, but the turn goes on")
}

func TestATurnRunsOnlyWhileTheCodexThatStartedItRuns(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	file := filepath.Join(t.TempDir(), "rollout-2026-12-13T10-00-00-"+codexThreadID+".jsonl")
	now := NowMS()
	const minute = 60_000
	at := func(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }
	ev := func(ms int64, kind string) map[string]any {
		return map[string]any{"timestamp": at(ms), "type": "event_msg", "payload": map[string]any{"type": kind}}
	}
	writeLines(t, file, []any{ev(now-60*minute, "task_started"), ev(now-50*minute, "task_complete"), ev(now-40*minute, "task_started")})
	running, ended := rolloutTurn(file, now)
	eq(t, []any{running, ended}, []any{true, now - 50*minute}, "a turn runs, and the one before it ended")
	busy := func() bool { return codexBusy(s, codexThreadID, file, now) }
	mark := func(v codexTurn) {
		data, _ := json.Marshal(v)
		mustOK(t, s.SetMeta(codexTurnKey(codexThreadID), string(data)))
	}
	defer func(old func() bool) { codexRunning = old }(codexRunning)
	me := int64(os.Getpid())
	started := processStarted(me)

	mark(codexTurn{At: now - 40*minute - 1000, Pid: me, Started: started})
	eq(t, busy(), true, "a long turn, and the Codex its hooks saw start it still runs")
	mark(codexTurn{At: now - 40*minute - 1000, Pid: me, Started: started - minute})
	eq(t, busy(), false, "a later process got that id: the turn's Codex is gone")
	mark(codexTurn{At: now - 40*minute - 1000, Pid: 1 << 30, Started: started})
	eq(t, busy(), false, "Codex was closed in the middle of the turn")

	mark(codexTurn{At: now - 60*minute - 1000, Pid: 1 << 30})
	eq(t, busy(), true, "the mark is an older turn's: a Codex runs on this computer")
	codexRunning = func() bool { return false }
	eq(t, busy(), false, "and none runs")

	mustOK(t, s.SetMeta(codexTurnKey(codexThreadID), strconv.FormatInt(now-1000, 10)))
	eq(t, readCodexTurn(s, codexThreadID), codexTurn{At: now - 1000}, "an older bridge's mark is the time alone")
	eq(t, busy(), false)
	codexRunning = func() bool { return true }
	eq(t, busy(), true)
	markCodexTurn(s, codexThreadID, 0)
	eq(t, readCodexTurn(s, codexThreadID), codexTurn{}, "its Stop hook ran")
}

func TestTheCodexThatRunsAHookIsFoundAmongItsParents(t *testing.T) {
	list := []procInfo{
		{Pid: 40, Parent: 30, Name: "claude-bridge.exe"},
		{Pid: 30, Parent: 20, Name: "cmd.exe"},
		{Pid: 20, Parent: 10, Name: "codex.exe"},
		{Pid: 10, Parent: 1, Name: "ChatGPT.exe"},
		{Pid: 50, Parent: 50, Name: "loop.exe"},
	}
	eq(t, ancestorOf(30, list, isCodexProgram), int64(20), "through a shell")
	eq(t, ancestorOf(20, list, isCodexProgram), int64(20))
	eq(t, ancestorOf(10, list, isCodexProgram), int64(0), "the app above it runs no turn")
	eq(t, ancestorOf(50, list, isCodexProgram), int64(0), "a process that is its own parent")
	eq(t, ancestorOf(99, list, isCodexProgram), int64(0))
	for name, want := range map[string]bool{
		"codex.exe": true, "Codex.EXE": true, `C:\Program Files\WindowsApps\OpenAI.Codex_1.0.0.0_x64__x\app\resources\codex.exe`: true,
		"/usr/local/bin/codex": true, "codex-x86_64-pc-windows-msvc.exe": true, "codex-aarch64-apple-darwin": true,
		"codex-windows-sandbox-service.exe": false, "codex-command-runner.exe": false, "ChatGPT.exe": false, "node.exe": false, "": false,
	} {
		eq(t, isCodexProgram(name), want, name)
	}

	list, ok := processes()
	eq(t, ok, true)
	parent := int64(0)
	for _, p := range list {
		if p.Pid == int64(os.Getpid()) {
			parent = p.Parent
		}
	}
	eq(t, parent, int64(os.Getppid()), "this process is listed with its parent")
	me := int64(os.Getpid())
	started := processStarted(me)
	eq(t, []any{started != 0, processStarted(me) == started}, []any{true, true}, "a start time reads the same every time")
	eq(t, []any{sameProcess(me, started), sameProcess(me, started-60_000), sameProcess(me, 0), sameProcess(1<<30, 0)}, []any{true, false, true, false})
}

func TestATurnWhoseCodexWasClosedLeavesTheThreadIdle(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	codexHome, file := writeCodexHome(t)
	main, _ := fakeRepoWithWorktree(t)
	codex := filepath.Join(t.TempDir(), "codex"+filepath.Ext(os.Args[0]))
	data, err := os.ReadFile(os.Args[0])
	mustOK(t, err)
	mustOK(t, os.WriteFile(codex, data, 0o755))
	input, _ := json.Marshal(codexInput("UserPromptSubmit", main, map[string]any{"prompt": "go on", "turn_id": "t2"}))

	cmd := exec.Command(codex, "-test.run=^$") // plays Codex: runs the hook, then the turn
	env := withEnv(h.env, "CODEX_HOME", codexHome)
	env = withEnv(withEnv(env, "BRIDGE_TEST_MODE", "codex-parent"), "BRIDGE_TEST_HOOK", "codex")
	cmd.Env = cleanEnv(withEnv(env, "BRIDGE_TEST_BIN", os.Args[0]))
	cmd.Stdin = bytes.NewReader(input)
	mustOK(t, cmd.Start())
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	var turn codexTurn
	for end := time.Now().Add(30 * time.Second); turn.At == 0 && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		turn = readCodexTurn(h.s, codexThreadID)
	}
	eq(t, []any{turn.Pid, turn.Started != 0}, []any{int64(cmd.Process.Pid), true}, "the turn's Codex is the program that ran its hook")
	busy := func() bool { return codexBusy(h.s, codexThreadID, file, NowMS()) }
	eq(t, busy(), true)
	mustOK(t, cmd.Process.Kill())
	cmd.Wait()
	eq(t, busy(), false, "Codex was closed in the middle of the turn: the thread is idle")
}

func TestAMessageToACodexThreadWakesItOrSaysWhyNot(t *testing.T) {
	home := t.TempDir()
	codexHome, _ := writeCodexHome(t)
	s := openTest(t, filepath.Join(home, "bridge.db"))
	defer s.Close()
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0)
	joinCodexThread(t, s)
	var started []string
	spawnCodexWake = func(key string) error { started = append(started, key); return nil }
	t.Setenv("PATH", t.TempDir()) // no codex there
	env := Env{"CLAUDE_BRIDGE_HOME": home, "CODEX_HOME": codexHome}
	send := func(env Env, args map[string]any) string {
		t.Helper()
		b := &Bridge{env: env, Store: s, via: "mcp", Self: inputOf(a)}
		r := b.Call("send_message", args)
		eq(t, r.IsError, false)
		return r.Content[0]["text"].(string)
	}
	type m = map[string]any

	match(t, send(env, m{"to": "55aa01", "text": "One?"}), `It is an idle Codex thread the bridge cannot wake: the bridge does not know yet where Codex is installed \(it learns when a Codex thread starts\)\. It gets the message with its user's next message\.$`)
	mustOK(t, s.SetMeta(codexProgramMetaKey, os.Args[0]))
	match(t, send(env, m{"to": "55aa01", "text": "Two?"}), `^Sent to Codex forum work \[55aa01\] \(codex\), message #2\. It is a Codex thread that was idle: the bridge starts a short turn in it, with a small model, to read and answer it\.$`)
	eq(t, started, []string{codexThreadID})

	putWake(t, s, codexWake{Pid: int64(os.Getpid()), At: NowMS()})
	match(t, send(env, m{"to": "55aa01", "text": "Three?"}), `the bridge is waking already: it gets this message in that turn, or right after it\.$`)
	putWake(t, s, codexWake{})
	markCodexTurn(s, codexThreadID, NowMS())
	match(t, send(env, m{"to": "55aa01", "text": "Four?"}), `It is a Codex thread in a turn: it gets the message at the end of the turn\.$`)
	eq(t, len(started), 2, "a wake waits for that turn's end, in case its hooks do not run")
	markCodexTurn(s, codexThreadID, 0)
	match(t, send(env, m{"to": "55aa01", "text": "News", "wake": false}), `It is a Codex thread: it sees the message with its user's next message, or when it checks its messages\.$`)
	match(t, send(withEnv(env, CodexWakeEnv, "off"), m{"to": "55aa01", "text": "Five?"}), `cannot wake: waking Codex threads is off \(CLAUDE_BRIDGE_CODEX_WAKE=off\)`)
	match(t, send(Env{"CLAUDE_BRIDGE_HOME": home, "CODEX_HOME": t.TempDir()}, m{"to": "55aa01", "text": "Six?"}), `cannot wake: its conversation is not on this computer`)
	for i := 0; i < 4; i++ {
		send(env, m{"to": "55aa01", "text": "note", "wake": false})
	}
	_, err := s.exec("UPDATE receipts SET woke_at = ? - message_id * 1000 WHERE session_key = ?", NowMS(), codexThreadID)
	mustOK(t, err)
	match(t, send(env, m{"to": "55aa01", "text": "Seven?"}), `cannot wake: it was woken 1\d times in the last hour, the most the bridge allows a Codex thread`)
	eq(t, len(started), 2)
}

func TestCodexHooksMarkTheTurnAndWakeLaterForAMessageThatCameTooSoon(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	codexHome, file := writeCodexHome(t)
	env := withEnv(h.env, "CODEX_HOME", codexHome)
	main, _ := fakeRepoWithWorktree(t)
	type m = map[string]any
	busy := func() bool { return codexBusy(h.s, codexThreadID, file, NowMS()) }

	hook(t, "codex", codexInput("UserPromptSubmit", main, m{"prompt": "go on", "turn_id": "t1"}), env).wait(t)
	eq(t, busy(), true)
	hook(t, "codex", codexInput("Stop", main, m{"stop_hook_active": false, "turn_id": "t1", "agent_id": "helper"}), env).wait(t)
	eq(t, busy(), true, "a sub-agent's end is not its thread's")
	r := hook(t, "codex", codexInput("Stop", main, m{"stop_hook_active": false, "turn_id": "t1"}), env).wait(t)
	eq(t, []any{r.code, r.stdout, busy()}, []any{0, "", false}, "the turn ended")

	mustOK(t, h.s.SetMeta(codexProgramMetaKey, os.Args[0]))
	row, _ := h.s.Session(codexThreadID)
	_, err := h.s.Send(h.a, row, "Still there?", true, 0, NowMS())
	mustOK(t, err)
	_, err = h.s.exec("UPDATE sessions SET last_wake_at = ? WHERE key = ?", NowMS(), codexThreadID)
	mustOK(t, err)
	hook(t, "codex", codexInput("UserPromptSubmit", main, m{"prompt": "next", "turn_id": "t2"}), env).wait(t)
	r = hook(t, "codex", codexInput("Stop", main, m{"stop_hook_active": false, "turn_id": "t2"}), env).wait(t)
	eq(t, r.stdout, "", "too soon after the last wake-up for this turn")
	_, err = os.Stat(filepath.Join(h.home, "codex-wake-"+codexThreadID))
	mustOK(t, err) // a wake process takes the message once the gap is over

	hook(t, "codex", codexInput("UserPromptSubmit", main, m{"prompt": "more", "turn_id": "t3"}), env).wait(t)
	hook(t, "codex", codexInput("SessionEnd", main, m{"reason": "exit"}), env).wait(t)
	eq(t, busy(), false, "a thread that ended is in no turn")
}

// The Codex a wake starts runs one turn and ends: the thread stays on the
// bridge with its claims. Only the end of the user's own Codex closes it.
func TestTheEndOfAWakesOwnCodexRunLeavesTheThreadOpen(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	main, _ := fakeRepoWithWorktree(t)
	env := withEnv(h.env, "CODEX_HOME", t.TempDir())
	type m = map[string]any
	hook(t, "codex", codexInput("SessionStart", main, m{"source": "startup"}), env).wait(t)
	row, _ := h.s.Session(codexThreadID)
	_, err := h.s.Claim(row, []Resource{mustRes(t)(TaskResource("codex task"))}, "", 0, NowMS())
	mustOK(t, err)
	open := func() bool { r, _ := h.s.Session(codexThreadID); return r.ClosedAt == 0 }

	hook(t, "codex", codexInput("SessionEnd", main, m{"reason": "exit"}), withEnv(env, codexWakeRunEnv, "1")).wait(t)
	eq(t, open(), true, "a wake's own run ended")
	putWake(t, h.s, codexWake{Pid: int64(os.Getpid()), Started: processStarted(int64(os.Getpid())), At: NowMS()})
	hook(t, "codex", codexInput("SessionEnd", main, m{"reason": "exit"}), env).wait(t)
	eq(t, open(), true, "a wake is running for the thread")
	held, _ := h.s.ListClaims(NowMS())
	eq(t, claimLabels(held), []string{"codex task"})

	mustOK(t, h.s.SetMeta(codexWakeKey(codexThreadID), ""))
	hook(t, "codex", codexInput("SessionEnd", main, m{"reason": "exit"}), env).wait(t)
	eq(t, open(), false, "the user's own Codex ended")
}

func TestCodexsAppServerAnswerIsFoundPastNotificationsAndItsOwnRequests(t *testing.T) {
	clientIn, serverOut := io.Pipe()
	serverIn, clientOut := io.Pipe()
	go func() {
		r := bufio.NewReader(serverIn)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req map[string]any
			json.Unmarshal(line, &req)
			id := req["id"]
			switch req["method"] {
			case "initialize":
				fmt.Fprintf(serverOut, `{"id":%v,"result":{"userAgent":"stand-in"}}`+"\n", id)
			case "thread/resume":
				fmt.Fprint(serverOut, `{"method":"thread/started","params":{}}`+"\n")
				fmt.Fprintf(serverOut, `{"id":%v,"method":"item/tool/requestUserInput","params":{}}`+"\n", id)
				fmt.Fprintf(serverOut, `{"id":%v,"result":{"model":"big-9","reasoningEffort":"ultra"}}`+"\n", id)
			case "model/list":
				fmt.Fprintf(serverOut, `{"id":%v,"error":{"code":-32600,"message":"not now"}}`+"\n", id)
			}
		}
	}()
	c := newRPCConn(clientOut, clientIn)
	mustOK(t, c.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "t"}}, nil))
	mustOK(t, c.notify("initialized"))
	var res threadSettings
	mustOK(t, c.call("thread/resume", map[string]any{"threadId": codexThreadID}, &res))
	eq(t, res, threadSettings{"big-9", "ultra"})
	mustFail(t, c.call("model/list", nil, nil), `^Codex: not now$`)
	clientOut.Close()
}

func TestAWakeTurnThatNeverStartedKeepsItsMessagesAndTheThreadsDefaultEffortComesBack(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	codexHome, file := writeCodexHome(t)
	env := Env{"CODEX_HOME": codexHome}
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0)
	thread := joinCodexThread(t, s)
	_, err := s.Send(a, thread, "Which test fails?", true, 0, NowMS())
	mustOK(t, err)
	models := append([]codexModel(nil), testModels...)
	models[0].Default = "high"
	f := &fakeCodex{own: codexSettings{"big-9", ""}, models: models, runErr: errs("codex refused")}
	eq(t, wakeCodexThread(env, s, codexThreadID, f), 1)
	eq(t, len(f.runs), 1)
	eq(t, f.restored, []codexSettings{{"big-9", "high"}}, "a thread on its model's default gets that back, not the wake's low")
	eq(t, s.HasWake(codexThreadID), true, "its turn never started: the message waits for the next wake-up")

	_, err = s.exec("UPDATE sessions SET last_wake_at = 0")
	mustOK(t, err)
	f.onRun = func() { // this time the turn starts, then Codex fails
		out, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o644)
		mustOK(t, err)
		out.WriteString(`{"type":"event_msg","payload":{"type":"task_started"}}` + "\n")
		out.Close()
	}
	eq(t, wakeCodexThread(env, s, codexThreadID, f), 1)
	eq(t, s.HasWake(codexThreadID), false, "a turn that started read the message")
}

func TestCodexsModelListGivesEachModelsDefaultEffort(t *testing.T) {
	models, err := parseCodexModels(json.RawMessage(`{"data":[
		{"id":"m1","model":"m1","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high"}],"defaultReasoningEffort":"high"},
		{"id":"m2","model":"m2","supportedReasoningEfforts":["low"],"defaultReasoningEffort":{"reasoningEffort":"medium"}},
		{"id":"m3","model":"m3"}]}`))
	mustOK(t, err)
	eq(t, []string{models[0].Default, models[1].Default, models[2].Default}, []string{"high", "medium", ""})
	eq(t, defaultEffort(models, "m2"), "medium")
	eq(t, defaultEffort(models, "other"), "")
}

func TestASubAgentsEndLeavesItsThreadsMessagesForTheThread(t *testing.T) {
	h := setupHooks(t)
	defer h.s.Close()
	codexHome, _ := writeCodexHome(t)
	env := withEnv(h.env, "CODEX_HOME", codexHome)
	main, _ := fakeRepoWithWorktree(t)
	type m = map[string]any
	hook(t, "codex", codexInput("UserPromptSubmit", main, m{"prompt": "go on", "turn_id": "t1"}), env).wait(t)
	row, _ := h.s.Session(codexThreadID)
	_, err := h.s.Send(h.a, row, "Still there?", true, 0, NowMS())
	mustOK(t, err)
	r := hook(t, "codex", codexInput("Stop", main, m{"stop_hook_active": false, "turn_id": "t1", "agent_id": "helper"}), env).wait(t)
	eq(t, []any{r.code, r.stdout, h.s.HasWake(codexThreadID)}, []any{0, "", true}, "a sub-agent's end leaves the thread's messages")
	r = hook(t, "codex", codexInput("Stop", main, m{"stop_hook_active": false, "turn_id": "t1"}), env).wait(t)
	match(t, r.stdout, `"decision":"block"[\s\S]*Still there\?`)
}
