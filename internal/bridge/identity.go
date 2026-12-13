// Who is this bridge process talking for? Claude Code starts one bridge
// process per session and passes its own details in the environment; the
// session's record in ~/.claude/sessions/<pid>.json adds the name and state.
// Hooks also pass the session id, folder and transcript on stdin.
package bridge

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func ClaudeConfigDir(env Env) string {
	if d := env["CLAUDE_CONFIG_DIR"]; d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".claude")
}

// SessionRecord is Claude Code's own record of a running session: name,
// folder, busy or idle. Only the .json files are read, never anything else in
// that folder.
type SessionRecord struct {
	Pid           int64  `json:"pid"`
	SessionID     string `json:"sessionId"`
	HostSessionID string `json:"hostSessionId"`
	Name          string `json:"name"`
	Cwd           string `json:"cwd"`
	Entrypoint    string `json:"entrypoint"`
	Status        string `json:"status"`
}

func ReadSessionRecord(pid int64, env Env) *SessionRecord {
	if pid <= 0 {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(ClaudeConfigDir(env), "sessions", strconv.FormatInt(pid, 10)+".json"))
	if err != nil {
		return nil
	}
	var rec SessionRecord
	if json.Unmarshal(data, &rec) != nil {
		return nil
	}
	return &rec
}

var reRecordName = regexp.MustCompile(`^\d+\.json$`)

func RunningSessionRecords(env Env) []SessionRecord {
	entries, err := os.ReadDir(filepath.Join(ClaudeConfigDir(env), "sessions"))
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if reRecordName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []SessionRecord
	for _, n := range names {
		pid, _ := strconv.ParseInt(strings.TrimSuffix(n, ".json"), 10, 64)
		rec := ReadSessionRecord(pid, env)
		if rec == nil || !IsAlive(rec.Pid) {
			continue
		}
		// A session that ended without removing its record (a crash) leaves
		// its id to a later program, which started after the record was written.
		if info, err := os.Stat(filepath.Join(ClaudeConfigDir(env), "sessions", n)); err == nil && !startedBy(rec.Pid, info.ModTime().UnixMilli()) {
			continue
		}
		out = append(out, *rec)
	}
	return out
}

// AccountLabel is the account's e-mail without the domain, e.g. "work@".
// Claude Desktop passes it to its sessions; a terminal session falls back to
// the CLI's own sign-in (a Desktop session never does: that sign-in may be
// another account).
func AccountLabel(env Env, entrypoint string) string {
	email := env["CLAUDE_CODE_USER_EMAIL"]
	if email == "" && entrypoint != "claude-desktop" {
		file := filepath.Join(homeDir(), ".claude.json")
		if d := env["CLAUDE_CONFIG_DIR"]; d != "" {
			file = filepath.Join(d, ".claude.json")
		}
		if data, err := os.ReadFile(file); err == nil {
			var cfg struct {
				OauthAccount struct {
					EmailAddress string `json:"emailAddress"`
				} `json:"oauthAccount"`
			}
			if json.Unmarshal(data, &cfg) == nil {
				email = cfg.OauthAccount.EmailAddress
			}
		}
	}
	if email == "" {
		return "unknown"
	}
	return strings.SplitN(email, "@", 2)[0] + "@"
}

func ProjectLabel(cwd string) string {
	if cwd == "" {
		return ""
	}
	repo := FindRepo(cwd)
	if repo == nil {
		return folderName(cwd)
	}
	main := folderName(repo.Main)
	if repo.Root == repo.Main {
		return main
	}
	return strings.TrimRight(main, `\/`) + "/" + folderName(repo.Root)
}

// folderName is the last name in a folder's path, for labels; a drive's own
// folder is the drive ("D:\"), not "\".
func folderName(p string) string {
	base := filepath.Base(p)
	if base == "." || strings.Trim(base, `\/`) == "" {
		if v := filepath.VolumeName(p); v != "" {
			return v + string(filepath.Separator)
		}
	}
	return base
}

func EntrypointLabel(entrypoint string) string {
	switch entrypoint {
	case "claude-desktop":
		return "Desktop"
	case "cli":
		return "terminal"
	case "sdk-cli":
		return "terminal (headless)"
	case CodexEntrypoint:
		return "Codex"
	case "":
		return "?"
	}
	return entrypoint
}

var reNotAlnumDash = regexp.MustCompile(`[^a-zA-Z0-9]`)

// TranscriptPathFor: Claude Code keeps a conversation in ~/.claude/projects/
// <folder with every other character as "-">/<session id>.jsonl.
func TranscriptPathFor(cwd, sessionID string, env Env) string {
	if cwd == "" || sessionID == "" {
		return ""
	}
	file := filepath.Join(ClaudeConfigDir(env), "projects", reNotAlnumDash.ReplaceAllString(cwd, "-"), sessionID+".jsonl")
	if _, err := os.Stat(file); err != nil {
		return ""
	}
	return file
}

type GitInfo struct {
	Branch, Head string
	Dirty        bool
}

// GitState is the branch and commit of a folder, for handoffs. Empty when it is not a repository.
func GitState(cwd string) GitInfo {
	git := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", cwd}, args...)...)
		hideWindow(cmd)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	branch, err1 := git("rev-parse", "--abbrev-ref", "HEAD")
	head, err2 := git("rev-parse", "--short", "HEAD")
	status, err3 := git("status", "--porcelain")
	if err1 != nil || err2 != nil || err3 != nil {
		return GitInfo{}
	}
	return GitInfo{Branch: branch, Head: head, Dirty: status != ""}
}

// Hint is what a hook knows from its input (session id, folder, transcript).
type Hint struct{ SessionID, Cwd, TranscriptPath string }

// recordFits tells whether one of Claude Code's records is this session's own.
func recordFits(rec *SessionRecord, host, sessionID string) bool {
	return rec != nil && ((host != "" && rec.HostSessionID == host) || (sessionID != "" && rec.SessionID == sessionID))
}

// parentRecord is the record of the Claude Code process that started this
// one (as it starts its MCP server): that process is this session, whatever
// the variables it was given say. nil when the parent has no record.
func parentRecord(env Env, ppid int64) *SessionRecord {
	if !isClaudeProgram(processPath(ppid)) {
		return nil // a hook's shell, or the terminal command's
	}
	rec := ReadSessionRecord(ppid, env)
	if rec == nil || rec.Pid != ppid || !IsAlive(ppid) {
		return nil
	}
	// A record a crashed session left belongs to an earlier program with that id.
	info, err := os.Stat(filepath.Join(ClaudeConfigDir(env), "sessions", strconv.FormatInt(ppid, 10)+".json"))
	if err != nil || !startedBy(ppid, info.ModTime().UnixMilli()) {
		return nil
	}
	return rec
}

func DetectSelf(env Env, ppid int64, hint Hint) SessionInput {
	pid, _ := strconv.ParseInt(env["CLAUDE_PID"], 10, 64)
	if pid == 0 {
		pid = ppid
	}
	wantSession := firstNonEmpty(hint.SessionID, env["CLAUDE_CODE_SESSION_ID"])
	wantHost := env["CLAUDE_CODE_HOST_SESSION_ID"]
	// A terminal session's /clear gives it a new session id, which the
	// variables of its MCP server never get: its parent's record has it.
	rec := parentRecord(env, ppid)
	if rec == nil {
		// CLAUDE_PID can belong to another session: a Claude window started from a
		// session's shell hands that session's variables to all of its own sessions.
		// So a record is used only when it is this session's own; otherwise the
		// running sessions' records are searched for it.
		rec = ReadSessionRecord(pid, env)
		if (wantSession != "" || wantHost != "") && !recordFits(rec, wantHost, wantSession) {
			if rec != nil {
				pid = sessionProcess(ppid) // that process is another session's
			}
			rec = nil
			for _, r := range RunningSessionRecords(env) {
				if recordFits(&r, wantHost, wantSession) {
					found := r
					rec = &found
					break
				}
			}
		}
	}
	if rec == nil {
		rec = &SessionRecord{}
	}
	sessionID := firstNonEmpty(hint.SessionID, rec.SessionID, env["CLAUDE_CODE_SESSION_ID"])
	host := firstNonEmpty(env["CLAUDE_CODE_HOST_SESSION_ID"], rec.HostSessionID)
	// Desktop sessions keep their record id (local_...) across restarts.
	key := firstNonEmpty(env["CLAUDE_BRIDGE_SESSION"], host, sessionID, "pid-"+strconv.FormatInt(pid, 10))
	wd, _ := os.Getwd()
	cwd := firstNonEmpty(rec.Cwd, hint.Cwd, wd)
	entrypoint := firstNonEmpty(env["CLAUDE_CODE_ENTRYPOINT"], rec.Entrypoint)
	recPid := rec.Pid
	if recPid == 0 {
		recPid = pid
	}
	return SessionInput{
		Key:            key,
		Short:          ShortID(key),
		SessionID:      sessionID,
		Name:           firstNonEmpty(rec.Name, env["CLAUDE_BRIDGE_NAME"]),
		Account:        AccountLabel(env, entrypoint),
		Entrypoint:     entrypoint,
		Cwd:            cwd,
		Project:        ProjectLabel(cwd),
		Pid:            recPid,
		TranscriptPath: firstNonEmpty(hint.TranscriptPath, TranscriptPathFor(cwd, sessionID, env)),
	}
}
