package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test binary also plays the processes Claude Code starts: a writer for
// the concurrency test, the MCP server, a hook, a busy program.
func TestMain(m *testing.M) {
	// No test starts a real wake process for a Codex thread: one that would
	// start shows as a file in the bridge's folder.
	spawnCodexWake = func(key string) error {
		if home := os.Getenv("CLAUDE_BRIDGE_HOME"); home != "" && strings.HasPrefix(home, os.TempDir()) {
			return os.WriteFile(filepath.Join(home, "codex-wake-"+key), nil, 0o644)
		}
		return errors.New("the tests start no wake process")
	}
	// Whether Codex runs on this computer changes no test: a Codex counts as
	// running unless a test says otherwise.
	codexRunning = func() bool { return true }
	if os.Getenv("BRIDGE_TEST_WRITER") != "" {
		os.Exit(runWriter())
	}
	switch os.Getenv("BRIDGE_TEST_MODE") {
	case "serve":
		os.Exit(Serve(OSEnv(), os.Stdin, os.Stdout, os.Stderr))
	case "serve-codex":
		os.Exit(ServeCodex(OSEnv(), os.Stdin, os.Stdout, os.Stderr))
	case "hook":
		os.Exit(RunHook(os.Getenv("BRIDGE_TEST_HOOK"), OSEnv(), os.Stdin, os.Stdout, os.Stderr))
	case "sleep":
		time.Sleep(20 * time.Second)
		os.Exit(0)
	case "fake-claude": // plays the claude command: removes the entry, then refuses to add it
		os.Exit(fakeClaude(os.Args[1:]))
	case "codex-parent": // plays Codex: runs a hook, then stays, as the process running the turn
		child := exec.Command(os.Getenv("BRIDGE_TEST_BIN"), "-test.run=^$")
		child.Env = append(os.Environ(), "BRIDGE_TEST_MODE=hook")
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		child.Run()
		time.Sleep(20 * time.Second)
		os.Exit(0)
	}
	// The tests and the processes they start never read this computer's own Codex.
	os.Setenv("CODEX_HOME", filepath.Join(os.TempDir(), "claude-bridge-tests-no-codex"))
	os.Exit(m.Run())
}

var reSessionVars = regexp.MustCompile(`(?i)^(CLAUDE|ANTHROPIC|MCP_|BRIDGE_TEST_)`)

// cleanEnv is this process's environment without the real session's own variables.
func cleanEnv(extra map[string]string) []string {
	var out []string
	for _, kv := range os.Environ() {
		if !reSessionVars.MatchString(kv) {
			out = append(out, kv)
		}
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

// runWriter joins, sends messages to the receiver, then races for the same
// task claim, and prints what it got.
func runWriter() int {
	file := os.Getenv("BRIDGE_TEST_FILE")
	count, _ := strconv.Atoi(os.Getenv("BRIDGE_TEST_COUNT"))
	index := os.Getenv("BRIDGE_TEST_INDEX")
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	s, err := OpenStore(file)
	if err != nil {
		return fail(err)
	}
	defer s.Close()
	me, err := s.UpsertSession(SessionInput{Key: "local_writer-" + index, Name: "Writer " + index, Account: "w" + index + "@"}, NowMS())
	if err != nil {
		return fail(err)
	}
	receiver, err := s.Session("local_receiver")
	if err != nil {
		return fail(err)
	}
	sent := 0
	for i := 0; i < count; i++ {
		if _, err := s.Send(me, receiver, fmt.Sprintf("message %d from writer %s", i, index), true, 0, NowMS()); err != nil {
			return fail(err)
		}
		if _, err := s.WriteNote(NoteWrite{Name: "log", Text: fmt.Sprintf("writer %s line %d", index, i), Mode: "append", By: me.Name}, NowMS()); err != nil {
			return fail(err)
		}
		sent++
	}
	task, _ := TaskResource("the race")
	r, err := s.Claim(me, []Resource{task}, "", 0, NowMS())
	if err != nil {
		return fail(err)
	}
	json.NewEncoder(os.Stdout).Encode(map[string]any{"sent": sent, "claimed": r.OK})
	return 0
}

func tempDB(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "bridge.db")
}

func openTest(t *testing.T, file string) *Store {
	t.Helper()
	s, err := OpenStore(file)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// join registers a session as its bridge process would. Names and accounts are stand-ins.
func join(t *testing.T, s *Store, key, name, account string, now int64, edit ...func(*SessionInput)) *Session {
	t.Helper()
	if account == "" {
		account = "alpha@"
	}
	if now == 0 {
		now = NowMS()
	}
	in := SessionInput{Key: key, Name: name, Account: account, Entrypoint: "claude-desktop", Cwd: os.TempDir(), Project: "demo"}
	for _, f := range edit {
		f(&in)
	}
	row, err := s.UpsertSession(in, now)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// fakeRepoWithWorktree makes a tiny git layout: a main checkout and one worktree of it.
func fakeRepoWithWorktree(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	main := filepath.Join(base, "repo")
	wt := filepath.Join(base, "repo-worktree")
	mustOK(t, os.MkdirAll(filepath.Join(main, ".git", "worktrees", "wt1"), 0o755))
	mustOK(t, os.WriteFile(filepath.Join(main, ".git", "worktrees", "wt1", "commondir"), []byte("../..\n"), 0o644))
	mustOK(t, os.MkdirAll(filepath.Join(main, "src"), 0o755))
	mustOK(t, os.MkdirAll(filepath.Join(wt, "src"), 0o755))
	mustOK(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(main, ".git", "worktrees", "wt1")+"\n"), 0o644))
	return main, wt
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func eq(t *testing.T, got, want any, msg ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v\n got: %#v\nwant: %#v", msg, got, want)
	}
}

func mustFail(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error matching %q, got none", pattern)
	}
	if !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Fatalf("error %q does not match %q", err.Error(), pattern)
	}
}

// mustRes(t)(PathResource(...)) fails the test when making the resource fails.
func mustRes(t *testing.T) func(Resource, error) Resource {
	return func(r Resource, err error) Resource {
		t.Helper()
		mustOK(t, err)
		return r
	}
}
