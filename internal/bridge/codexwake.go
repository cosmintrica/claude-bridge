// Waking an idle Codex thread. Codex starts a turn only for its own user, so
// when a direct message comes in for a thread, the bridge starts one itself:
// "codex exec resume" runs a short turn in the thread with a small model,
// read-only, in which the thread reads the message and answers it.
//
// Codex keeps the model and reasoning effort of a thread's last turn for its
// next one, so the bridge reads the thread's own before that turn (from a
// "codex app-server" of its own) and puts them back after it.
//
// The sender starts "claude-bridge codex-wake <thread>" in the background and
// goes on. That process waits while the thread is in a turn (its Stop hook
// gives it the message then) and out the gap between wake-ups, takes the
// messages, runs the turn and puts the settings back; again while messages
// keep coming, at most codexWakesPerHour times an hour. One runs for a thread
// at a time. A thread is never given a turn while it is in one.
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
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// CodexWakeEnv: "off" keeps the bridge from waking Codex threads; a model
	// name is the model their short turn uses.
	CodexWakeEnv              = "CLAUDE_BRIDGE_CODEX_WAKE"
	codexWakeRunEnv           = "CLAUDE_BRIDGE_CODEX_WAKE_RUN" // set in the Codex a wake starts
	codexWakesPerHour         = 10
	codexWakeTurnLimit        = 10 * time.Minute
	codexWakePoll             = 5 * time.Second
	codexWakeWaitMS     int64 = 2 * 3600_000 // the longest a wake waits for a turn to end
	codexWakeStaleMS    int64 = 20 * 60_000
	codexTurnMaxMS      int64 = 6 * 3600_000 // a turn its file shows still running, unchanged this long, has died
	codexRPCLimit             = 90 * time.Second
	codexProgramMetaKey       = "codex_program"
)

func codexTurnKey(key string) string { return "codex_turn:" + key }
func codexWakeKey(key string) string { return "codex_wake:" + key }

// codexTurn is what a thread's hooks saw of its turn: when its user started it
// (unix ms; 0 once its Stop hook ran), and the Codex process running it, with
// that process's start time.
type codexTurn struct {
	At      int64 `json:"at"`
	Pid     int64 `json:"pid,omitempty"`
	Started int64 `json:"started,omitempty"`
}

// markCodexTurn notes when a thread's user started a turn, and the Codex
// process that runs it (the hook's own); at is 0 when its hooks say it ended.
func markCodexTurn(store *Store, key string, at int64) {
	t := codexTurn{At: at}
	if at != 0 {
		if t.Pid = codexAncestor(); t.Pid != 0 {
			t.Started = processStarted(t.Pid)
		}
	}
	data, _ := json.Marshal(t)
	store.SetMeta(codexTurnKey(key), string(data))
}

// readCodexTurn reads the mark; an older bridge wrote the time alone.
func readCodexTurn(store *Store, key string) codexTurn {
	v, _ := store.Meta(codexTurnKey(key))
	var t codexTurn
	if json.Unmarshal([]byte(v), &t) != nil {
		t = codexTurn{}
		t.At, _ = strconv.ParseInt(v, 10, 64)
	}
	return t
}

// codexBusy: the thread is in a turn, and must not be given one. Its prompt
// hook says when a turn started; its conversation file says whether a turn
// runs, also one its hooks did not see (one stopped midway, or hooks that do
// not run). A turn runs only inside a Codex process: when Codex is closed or
// stops midway, the turn's end never comes to its file, and the thread is idle.
func codexBusy(store *Store, key, file string, now int64) bool {
	running, endedAt := rolloutTurn(file, now)
	t := readCodexTurn(store, key)
	if t.At != 0 && now-t.At < CodexLiveMS && endedAt < t.At {
		running = true // its user started a turn that its file has not ended
	}
	if !running {
		return false
	}
	if t.Pid != 0 && t.At > endedAt { // its hooks saw this turn start, in this process
		return sameProcess(t.Pid, t.Started)
	}
	return codexRunning()
}

// rolloutTurn reads the end of a thread's conversation file: whether a turn
// runs, and when the last turn ended (unix ms), also when a later one runs.
func rolloutTurn(file string, now int64) (running bool, endedAt int64) {
	if file == "" {
		return false, 0
	}
	f, err := os.Open(file)
	if err != nil {
		return false, 0
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || now-fi.ModTime().UnixMilli() >= codexTurnMaxMS {
		return false, 0
	}
	off := max(fi.Size()-1<<20, 0)
	buf := make([]byte, fi.Size()-off)
	n, _ := f.ReadAt(buf, off)
	buf = buf[:n]
	if off > 0 {
		buf = buf[bytes.IndexByte(buf, '\n')+1:]
	}
	seen := false
	for _, line := range bytes.Split(buf, []byte{'\n'}) {
		if !bytes.Contains(line, []byte(`"task_`)) && !bytes.Contains(line, []byte(`"turn_aborted"`)) {
			continue
		}
		var ev struct {
			Timestamp string `json:"timestamp"`
			Type      string `json:"type"`
			Payload   struct {
				Type string `json:"type"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.Type != "event_msg" {
			continue
		}
		switch ev.Payload.Type {
		case "task_started":
			seen, running = true, true
		case "task_complete", "turn_aborted":
			seen, running, endedAt = true, false, 0
			if t, err := time.Parse(time.RFC3339Nano, ev.Timestamp); err == nil {
				endedAt = t.UnixMilli()
			}
		}
	}
	if !seen {
		return off > 0, 0 // read whole and no turn in it: none runs; read in part: a turn longer than the part read
	}
	return running, endedAt
}

// codexWake is the process waking a thread, and the thread's own model and
// effort while its short turn runs, to put back after it.
type codexWake struct {
	Pid     int64  `json:"pid"`
	Started int64  `json:"started,omitempty"` // the process's start time: its id may go to another later
	At      int64  `json:"at"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

func readCodexWake(store *Store, key string) *codexWake {
	v, _ := store.Meta(codexWakeKey(key))
	var w codexWake
	if v == "" || json.Unmarshal([]byte(v), &w) != nil {
		return nil
	}
	return &w
}

func (w *codexWake) running(now int64) bool {
	return w != nil && w.Pid != 0 && now-w.At < codexWakeStaleMS && sameProcess(w.Pid, w.Started)
}

// codexWakeLock makes one process at a time the waker of a thread.
type codexWakeLock struct {
	store *Store
	key   string
	held  string // what this process last wrote
	w     codexWake
}

// claimCodexWake takes the lock unless a live process holds it. A waker that
// stopped midway is replaced, and what it had to put back comes with it.
func claimCodexWake(store *Store, key string, pid, now int64) (*codexWakeLock, *codexWake) {
	old, err := store.Meta(codexWakeKey(key))
	if err != nil {
		return nil, nil
	}
	var prev *codexWake
	if old != "" {
		var w codexWake
		if json.Unmarshal([]byte(old), &w) == nil {
			if w.running(now) {
				return nil, nil
			}
			prev = &w
		}
	}
	l := &codexWakeLock{store: store, key: key, w: codexWake{Pid: pid, Started: processStarted(pid)}}
	if !l.swap(old, now) {
		return nil, nil
	}
	return l, prev
}

// put writes the lock again with the time; false when another process took it.
func (l *codexWakeLock) put(now int64) bool { return l.swap(l.held, now) }

func (l *codexWakeLock) swap(old string, now int64) bool {
	l.w.At = now
	data, _ := json.Marshal(l.w)
	if ok, err := l.store.SwapMeta(codexWakeKey(l.key), old, string(data)); !ok || err != nil {
		return false
	}
	l.held = string(data)
	return true
}

func (l *codexWakeLock) release() { l.store.SwapMeta(codexWakeKey(l.key), l.held, "") }

// ---- the sender's side ----

// codexWhen tells the sender when a Codex thread gets the message, and starts
// waking the thread.
func (b *Bridge) codexWhen(target *Session, wake bool) string {
	if !wake {
		return "It is a Codex thread: it sees the message with its user's next message, or when it checks its messages."
	}
	now := NowMS()
	file := findCodexRollout(b.env, firstNonEmpty(target.SessionID, target.Key))
	busy := codexBusy(b.Store, target.Key, file, now)
	waking := readCodexWake(b.Store, target.Key).running(now)
	why := ""
	if !waking {
		if why = codexCannotWake(b.env, b.Store, file, target.Key, now); why == "" {
			if err := spawnCodexWake(target.Key); err != nil {
				why = "the bridge could not start it (" + err.Error() + ")"
			}
		}
	}
	switch {
	case busy:
		return "It is a Codex thread in a turn: it gets the message at the end of the turn."
	case waking:
		return "It is a Codex thread the bridge is waking already: it gets this message in that turn, or right after it."
	case why != "":
		return "It is an idle Codex thread the bridge cannot wake: " + why + ". It gets the message with its user's next message."
	}
	return "It is a Codex thread that was idle: the bridge starts a short turn in it, with a small model, to read and answer it."
}

// codexCannotWake says why a Codex thread is not woken, or "" when it can be.
func codexCannotWake(env Env, store *Store, file, key string, now int64) string {
	if strings.EqualFold(jsTrim(env[CodexWakeEnv]), "off") {
		return "waking Codex threads is off (" + CodexWakeEnv + "=off)"
	}
	if codexProgram(store) == "" {
		return "the bridge does not know yet where Codex is installed (it learns when a Codex thread starts)"
	}
	if file == "" {
		return "its conversation is not on this computer"
	}
	if n, _ := store.WakesSince(key, now-3600_000); n >= codexWakesPerHour {
		return fmt.Sprintf("it was woken %d times in the last hour, the most the bridge allows a Codex thread", n)
	}
	return ""
}

// spawnCodexWake starts "claude-bridge codex-wake <thread>" in the background;
// it outlives the process that starts it.
var spawnCodexWake = func(key string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return startDetached(func() *exec.Cmd {
		cmd := exec.Command(self, "codex-wake", key)
		cmd.Dir = homeDir()
		return cmd
	})
}

// noteCodexProgram remembers the Codex program that started this process (the
// bridge's server or hook), for wake turns: Codex's app keeps it off the PATH.
func noteCodexProgram(store *Store) {
	p := processPath(int64(os.Getppid()))
	if p == "" || !strings.HasPrefix(strings.ToLower(filepath.Base(p)), "codex") {
		return
	}
	if old, _ := store.Meta(codexProgramMetaKey); old != p {
		store.SetMeta(codexProgramMetaKey, p)
	}
}

// codexProgram is the Codex program for wake turns: the one last seen running
// the bridge, else "codex" on the PATH; "" when there is none.
func codexProgram(store *Store) string {
	if p, _ := store.Meta(codexProgramMetaKey); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p, err := exec.LookPath("codex")
	if err != nil || (runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(p), ".exe")) {
		return ""
	}
	return p
}

// ---- the wake process ----

// RunCodexWake is "claude-bridge codex-wake <thread>", which a sender starts.
func RunCodexWake(env Env, args []string) int {
	if len(args) != 1 {
		return 2
	}
	store, err := OpenStore(DBPath(env))
	if err != nil {
		return 1
	}
	defer store.Close()
	bin := codexProgram(store)
	if bin == "" {
		return 1
	}
	return wakeCodexThread(env, store, args[0], &codexCLI{bin: bin})
}

var codexWakeSleep = time.Sleep

// wakeCodexThread gives an idle Codex thread a short turn for the messages
// waiting to wake it, and again while more come.
func wakeCodexThread(env Env, store *Store, key string, c codexClient) int {
	row, err := store.Session(key)
	if err != nil || row == nil || row.Entrypoint != CodexEntrypoint {
		return 0
	}
	file := findCodexRollout(env, firstNonEmpty(row.SessionID, key))
	deadline := NowMS() + codexWakeWaitMS
	for {
		lock, prev := claimCodexWake(store, key, int64(os.Getpid()), NowMS())
		if lock == nil {
			return 0 // another process is waking it
		}
		ran, code := wakeRound(env, store, row, file, c, lock, prev, deadline)
		if !ran || code != 0 || !store.HasWake(key) {
			return code
		}
	}
}

// wakeRound waits until the thread is idle, runs one short turn in it for the
// messages waiting, and puts back its own settings; ran says a turn ran.
func wakeRound(env Env, store *Store, row *Session, file string, c codexClient, lock *codexWakeLock, prev *codexWake, deadline int64) (ran bool, code int) {
	key := row.Key
	keep := false
	defer func() {
		if !keep {
			lock.release()
		}
	}()
	if prev != nil && prev.Model != "" { // a wake that stopped before it put the thread's settings back
		if err := c.Restore(key, codexSettings{prev.Model, prev.Effort}); err != nil {
			lock.w.Model, lock.w.Effort = prev.Model, prev.Effort
			keep = lock.put(NowMS())
			return false, 1
		}
	}
	for {
		if !codexWaitIdle(store, key, file, lock, deadline) {
			return false, 0
		}
		own, models, err := c.Look(key)
		if err != nil || own.Model == "" {
			return false, 1
		}
		if own.Effort == "" { // the thread runs on its model's default: put that back, not the wake's "low"
			own.Effort = defaultEffort(models, own.Model)
		}
		now := NowMS()
		if codexBusy(store, key, file, now) {
			continue // its user started a turn meanwhile
		}
		if n, _ := store.WakesSince(key, now-3600_000); n >= codexWakesPerHour || !lock.put(now) {
			return false, 0
		}
		msgs, err := store.TakeWake(key, now)
		if err != nil || len(msgs) == 0 {
			return false, 0
		}
		model, effort := codexWakeModel(env, models)
		if model == "" {
			model, effort = own.Model, "low"
		}
		lock.w.Model, lock.w.Effort = own.Model, own.Effort
		lock.put(NowMS())
		before := fileSize(file)
		runErr := c.Run(key, row.Cwd, model, effort, codexWakePrompt(msgs, model))
		if runErr != nil && file != "" && fileSize(file) == before {
			// Its turn never started (Codex refused or failed at once): the
			// messages wait for the next wake-up instead of being spent.
			ids := make([]int64, len(msgs))
			for i, m := range msgs {
				ids[i] = m.ID
			}
			store.Unwake(key, ids)
		}
		if err := c.Restore(key, own); err != nil {
			keep = true // the next wake of this thread puts them back first
			return true, 1
		}
		if runErr != nil {
			return true, 1
		}
		return true, 0
	}
}

// codexWaitIdle waits until the thread is out of its turn and the gap since
// its last wake-up is over; false when nothing waits to wake it any more (its
// Stop hook gave it the messages), the wait is too long or the lock is lost.
func codexWaitIdle(store *Store, key, file string, lock *codexWakeLock, deadline int64) bool {
	for {
		now := NowMS()
		if !store.HasWake(key) || now >= deadline || !lock.put(now) {
			return false
		}
		gap := int64(0)
		if row, err := store.Session(key); err == nil && row != nil && row.LastWakeAt != 0 {
			gap = row.LastWakeAt + WakeGapMS - now
		}
		if gap <= 0 && !codexBusy(store, key, file, now) {
			return true
		}
		pause := codexWakePoll
		if gap > 0 && gap < pause.Milliseconds() {
			pause = time.Duration(gap) * time.Millisecond
		}
		codexWakeSleep(pause)
	}
}

// codexWakePrompt is the short turn's prompt; the thread's user sees it in the thread.
func codexWakePrompt(msgs []Message, model string) string {
	return "claude-bridge woke this thread: a message came in for it while it was idle. This is a short turn with a small model (" + model + "), and it cannot change files.\n" +
		messageList(msgs) + "\n" +
		"Read them in full with read_messages. If a message asks you something, answer it with send_message (reply_to its number), briefly, from what you know or can read. If it asks for work, do not start it here: say in one line what it asks, for your user, and end the turn. Never send thanks or acknowledgements."
}

var (
	reSmallModelWords = regexp.MustCompile(`(?i)\b(affordable|cheap|easier|simpler|lightweight|small)\b`)
	reSmallModelName  = regexp.MustCompile(`(?i)(mini|nano|luna|lite|small)`)
	reOldModel        = regexp.MustCompile(`(?i)\b(legacy|previous generation|deprecated)\b`)
)

// codexWakeModel is the model and effort of a short turn: CLAUDE_BRIDGE_CODEX_WAKE
// when it names a model, else the newest small model Codex offers, never a
// legacy one; "" when Codex offers none.
func codexWakeModel(env Env, models []codexModel) (string, string) {
	if want := jsTrim(env[CodexWakeEnv]); want != "" && !strings.EqualFold(want, "off") {
		for _, m := range models {
			if m.ID == want || m.Model == want {
				return want, lowestEffort(m.Efforts)
			}
		}
		return want, "low"
	}
	var best codexModel
	bestScore := 0
	for _, m := range models {
		if m.Hidden {
			continue
		}
		score := 0
		if reSmallModelWords.MatchString(m.Description) {
			score += 2
		}
		if reSmallModelName.MatchString(m.ID) {
			score += 2
		}
		if reOldModel.MatchString(m.Description) {
			score -= 3
		}
		if score > bestScore {
			best, bestScore = m, score
		}
	}
	if bestScore == 0 {
		return "", ""
	}
	return firstNonEmpty(best.ID, best.Model), lowestEffort(best.Efforts)
}

// defaultEffort is a model's own default reasoning effort, from Codex's model list.
func defaultEffort(models []codexModel, model string) string {
	for _, m := range models {
		if m.ID == model || m.Model == model {
			return m.Default
		}
	}
	return ""
}

func fileSize(file string) int64 {
	if fi, err := os.Stat(file); err == nil {
		return fi.Size()
	}
	return -1
}

// lowestEffort is "low" when the model has it, else its cheapest.
func lowestEffort(efforts []string) string {
	for _, want := range []string{"low", "minimal", "medium"} {
		for _, e := range efforts {
			if e == want {
				return e
			}
		}
	}
	return ""
}

// ---- talking to Codex ----

type codexSettings struct{ Model, Effort string }

type codexModel struct {
	ID, Model, Description string
	Default                string // its default reasoning effort
	Hidden                 bool
	Efforts                []string
}

// codexClient is what a wake needs from Codex.
type codexClient interface {
	Look(thread string) (codexSettings, []codexModel, error) // what the thread's next turn would use, and the models
	Run(thread, cwd, model, effort, prompt string) error     // one turn
	Restore(thread string, own codexSettings) error
}

// codexCLI talks to Codex through its program: "codex app-server" reads and
// sets a thread's settings, "codex exec resume" runs the turn.
type codexCLI struct{ bin string }

type threadSettings struct {
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
}

func (c *codexCLI) Look(thread string) (codexSettings, []codexModel, error) {
	srv, err := startAppServer(c.bin)
	if err != nil {
		return codexSettings{}, nil, err
	}
	defer srv.close()
	var res threadSettings
	if err := srv.call("thread/resume", map[string]any{"threadId": thread, "excludeTurns": true}, &res); err != nil {
		return codexSettings{}, nil, err
	}
	srv.call("thread/unsubscribe", map[string]any{"threadId": thread}, nil)
	var raw json.RawMessage
	if err := srv.call("model/list", map[string]any{}, &raw); err != nil {
		return codexSettings{}, nil, err
	}
	models, err := parseCodexModels(raw)
	return codexSettings{res.Model, res.ReasoningEffort}, models, err
}

// parseCodexModels reads Codex's model list; an effort is a name or {"reasoningEffort": name}.
func parseCodexModels(raw json.RawMessage) ([]codexModel, error) {
	var res struct {
		Data []struct {
			ID          string            `json:"id"`
			Model       string            `json:"model"`
			Description string            `json:"description"`
			Hidden      bool              `json:"hidden"`
			Efforts     []json.RawMessage `json:"supportedReasoningEfforts"`
			Default     json.RawMessage   `json:"defaultReasoningEffort"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	var out []codexModel
	for _, d := range res.Data {
		m := codexModel{ID: d.ID, Model: d.Model, Description: d.Description, Hidden: d.Hidden}
		var def struct {
			ReasoningEffort string `json:"reasoningEffort"`
		}
		if json.Unmarshal(d.Default, &m.Default) != nil && json.Unmarshal(d.Default, &def) == nil {
			m.Default = def.ReasoningEffort
		}
		for _, raw := range d.Efforts {
			var name string
			var obj struct {
				ReasoningEffort string `json:"reasoningEffort"`
			}
			if json.Unmarshal(raw, &name) == nil {
				m.Efforts = append(m.Efforts, name)
			} else if json.Unmarshal(raw, &obj) == nil && obj.ReasoningEffort != "" {
				m.Efforts = append(m.Efforts, obj.ReasoningEffort)
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (c *codexCLI) Restore(thread string, own codexSettings) error {
	srv, err := startAppServer(c.bin)
	if err != nil {
		return err
	}
	defer srv.close()
	params := map[string]any{"threadId": thread, "excludeTurns": true, "model": own.Model}
	if own.Effort != "" {
		params["config"] = map[string]any{"model_reasoning_effort": own.Effort}
	}
	var res threadSettings
	if err := srv.call("thread/resume", params, &res); err != nil {
		return err
	}
	srv.call("thread/unsubscribe", map[string]any{"threadId": thread}, nil)
	if res.Model != own.Model {
		return errs("Codex kept " + res.Model + " for the thread")
	}
	return nil
}

func (c *codexCLI) Run(thread, cwd, model, effort, prompt string) error {
	args := []string{"exec", "resume", "--skip-git-repo-check", "-m", model, "-c", `sandbox_mode="read-only"`}
	if effort != "" {
		args = append(args, "-c", `model_reasoning_effort="`+effort+`"`)
	}
	cmd := exec.Command(c.bin, append(args, thread, "-")...)
	cmd.Dir = homeDir()
	if fi, err := os.Stat(cwd); cwd != "" && err == nil && fi.IsDir() {
		cmd.Dir = cwd
	}
	cmd.Env = append(codexEnv(), codexWakeRunEnv+"=1")
	cmd.Stdin = strings.NewReader(prompt)
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	timer := time.AfterFunc(codexWakeTurnLimit, func() { cmd.Process.Kill() })
	defer timer.Stop()
	return cmd.Wait()
}

var reNotForCodex = regexp.MustCompile(`(?i)^(CLAUDE|ANTHROPIC|MCP_)`)

// codexEnv is this process's environment for Codex, without the variables of
// the Claude session that may have started it; the bridge's own stay.
func codexEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !reNotForCodex.MatchString(kv) || strings.HasPrefix(strings.ToUpper(kv), "CLAUDE_BRIDGE_") {
			out = append(out, kv)
		}
	}
	return out
}

// appServer is a "codex app-server" of the bridge's own, on stdio.
type appServer struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	conn  *rpcConn
	timer *time.Timer
}

func startAppServer(bin string) (*appServer, error) {
	cmd := exec.Command(bin, "app-server")
	cmd.Dir = homeDir()
	cmd.Env = append(codexEnv(), codexWakeRunEnv+"=1")
	hideWindow(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	a := &appServer{cmd: cmd, in: in, conn: newRPCConn(in, out)}
	a.timer = time.AfterFunc(codexRPCLimit, func() { cmd.Process.Kill() })
	err = a.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "claude-bridge", "version": Version}}, nil)
	if err == nil {
		err = a.conn.notify("initialized")
	}
	if err != nil {
		a.close()
		return nil, err
	}
	return a, nil
}

func (a *appServer) call(method string, params, out any) error {
	return a.conn.call(method, params, out)
}

func (a *appServer) close() {
	a.in.Close()
	done := make(chan struct{})
	go func() { a.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		a.cmd.Process.Kill()
		<-done
	}
	a.timer.Stop()
}

// rpcConn is JSON-RPC over lines, as Codex's app server speaks it.
type rpcConn struct {
	w    io.Writer
	r    *bufio.Reader
	next int64
}

func newRPCConn(w io.Writer, r io.Reader) *rpcConn {
	return &rpcConn{w: w, r: bufio.NewReaderSize(r, 1<<20)}
}

func (c *rpcConn) send(msg map[string]any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = c.w.Write(append(data, '\n'))
	return err
}

func (c *rpcConn) notify(method string) error {
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method})
}

// call sends a request and reads until its answer; the server's notifications
// and its own requests on the way are passed over.
func (c *rpcConn) call(method string, params, out any) error {
	c.next++
	id := c.next
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if err := c.send(msg); err != nil {
		return err
	}
	want := strconv.FormatInt(id, 10)
	for {
		line, err := c.r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &m) == nil && m.Method == "" && string(m.ID) == want {
				if m.Error != nil {
					return errs("Codex: " + m.Error.Message)
				}
				if out != nil && len(m.Result) > 0 {
					return json.Unmarshal(m.Result, out)
				}
				return nil
			}
		}
		if err != nil {
			return err
		}
	}
}
