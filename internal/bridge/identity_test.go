// How a bridge process works out which session it serves (test/identity.test.js).
package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func configWith(t *testing.T, record map[string]any, cliEmail string) string {
	t.Helper()
	dir := t.TempDir()
	mustOK(t, os.Mkdir(filepath.Join(dir, "sessions"), 0o755))
	if record != nil {
		data, _ := json.Marshal(record)
		pid := strconv.FormatInt(int64(record["pid"].(int)), 10)
		mustOK(t, os.WriteFile(filepath.Join(dir, "sessions", pid+".json"), data, 0o644))
	}
	if cliEmail != "" {
		data, _ := json.Marshal(map[string]any{"oauthAccount": map[string]any{"emailAddress": cliEmail}})
		mustOK(t, os.WriteFile(filepath.Join(dir, ".claude.json"), data, 0o644))
	}
	return dir
}

func TestADesktopSessionRecordIDAsKeyNameAndFolderFromTheRecordAccountFromTheApp(t *testing.T) {
	work := t.TempDir()
	dir := configWith(t, map[string]any{"pid": 4242, "sessionId": "cli-1", "hostSessionId": "local_abcdef12-0000", "name": "Forum editor", "cwd": work, "status": "busy"}, "terminal@example.test")
	self := DetectSelf(Env{"CLAUDE_CONFIG_DIR": dir, "CLAUDE_CODE_ENTRYPOINT": "claude-desktop", "CLAUDE_CODE_USER_EMAIL": "work@example.test", "CLAUDE_CODE_SESSION_ID": "cli-1"}, 4242, Hint{})
	eq(t, []any{self.Key, self.Short, self.SessionID, self.Name, self.Account, self.Cwd, self.Pid},
		[]any{"local_abcdef12-0000", "abcdef", "cli-1", "Forum editor", "work@", work, int64(4242)})
}

func TestADesktopSessionWithoutTheEmailIsUnknownNeverTheTerminalsAccount(t *testing.T) {
	dir := configWith(t, map[string]any{"pid": 7, "sessionId": "s", "hostSessionId": "local_1234567"}, "terminal@example.test")
	eq(t, DetectSelf(Env{"CLAUDE_CONFIG_DIR": dir, "CLAUDE_CODE_ENTRYPOINT": "claude-desktop"}, 7, Hint{}).Account, "unknown")
}

func TestATerminalSessionItsSessionIDAsKeyTheCLISignInAsAccount(t *testing.T) {
	dir := configWith(t, map[string]any{"pid": 99, "sessionId": "c0ffee00-1111", "name": "probe", "cwd": t.TempDir()}, "terminal@example.test")
	self := DetectSelf(Env{"CLAUDE_CONFIG_DIR": dir, "CLAUDE_CODE_ENTRYPOINT": "cli"}, 99, Hint{})
	eq(t, []string{self.Key, self.Short, self.Account, self.Entrypoint}, []string{"c0ffee00-1111", "c0ffee", "terminal@", "cli"})
}

// A Claude window started from a session's shell hands that session's
// CLAUDE_PID to all of its own sessions; the 11-13 bug showed its name on them.
func TestAClaudePidInheritedFromAnotherSessionGivesNeitherItsNameNorItsPid(t *testing.T) {
	work := t.TempDir()
	dir := t.TempDir()
	mustOK(t, os.Mkdir(filepath.Join(dir, "sessions"), 0o755))
	write := func(rec map[string]any) {
		data, _ := json.Marshal(rec)
		mustOK(t, os.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(rec["pid"].(int))+".json"), data, 0o644))
	}
	write(map[string]any{"pid": 5001, "sessionId": "other-sid", "hostSessionId": "local_0ther000-0000", "name": "Another window's session", "cwd": work})
	write(map[string]any{"pid": os.Getpid(), "sessionId": "mine-sid", "hostSessionId": "local_m1ne0000-0000", "name": "My own session", "cwd": work})
	env := Env{"CLAUDE_CONFIG_DIR": dir, "CLAUDE_CODE_ENTRYPOINT": "claude-desktop", "CLAUDE_CODE_USER_EMAIL": "work@example.test",
		"CLAUDE_PID": "5001", "CLAUDE_CODE_HOST_SESSION_ID": "local_m1ne0000-0000", "CLAUDE_CODE_SESSION_ID": "mine-sid"}
	self := DetectSelf(env, 1, Hint{})
	eq(t, []any{self.Key, self.Name, self.Pid}, []any{"local_m1ne0000-0000", "My own session", int64(os.Getpid())}, "the MCP server")
	self = DetectSelf(env, 1, Hint{SessionID: "mine-sid"})
	eq(t, []any{self.Name, self.Pid}, []any{"My own session", int64(os.Getpid())}, "a hook")
	env["CLAUDE_CODE_HOST_SESSION_ID"], env["CLAUDE_CODE_SESSION_ID"] = "local_g0ne0000-0000", "gone-sid"
	eq(t, DetectSelf(env, 1, Hint{}).Name, "", "no record of its own: no name rather than another session's")
}

func TestAHookWhoseParentIsAShellFindsItsSessionByTheIDInItsInput(t *testing.T) {
	work := t.TempDir()
	dir := configWith(t, map[string]any{"pid": os.Getpid(), "sessionId": "sid-hook", "hostSessionId": "local_feedbeef-0000", "name": "Hooked", "cwd": work}, "")
	self := DetectSelf(Env{"CLAUDE_CONFIG_DIR": dir, "CLAUDE_CODE_ENTRYPOINT": "claude-desktop", "CLAUDE_CODE_USER_EMAIL": "work@example.test"}, 1, Hint{SessionID: "sid-hook"})
	eq(t, []any{self.Key, self.Name, self.Pid, self.Cwd}, []any{"local_feedbeef-0000", "Hooked", int64(os.Getpid()), work})
}
