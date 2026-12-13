package bridge

import (
	"os"
	"path/filepath"
	"strings"
)

// procInfo is a running process: its id, its parent's, and its program's name.
type procInfo struct {
	Pid, Parent int64
	Name        string
}

// sameProcess: the process that had this id and start time still runs, not
// a later one given the same id. A start time of 0 (not known) checks the id alone.
func sameProcess(pid, started int64) bool {
	if !IsAlive(pid) {
		return false
	}
	if started == 0 {
		return true
	}
	now := processStarted(pid)
	return now == 0 || (now-started < 2000 && started-now < 2000)
}

// startedBy: the process with this id started by the time at (unix ms), when
// a file it wrote was last changed; a process that started later got the id
// of the one that wrote it.
func startedBy(pid, at int64) bool {
	started := processStarted(pid)
	return started == 0 || started <= at+2000
}

// isBridgeProcess: the process runs the bridge's program (this one, or an
// older copy an update put aside); true when its program cannot be read.
func isBridgeProcess(pid int64) bool {
	path := processPath(pid)
	if path == "" {
		return true
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(path, `\`, "/")))
	self, _ := os.Executable()
	return strings.Contains(base, "claude-bridge") || (self != "" && strings.EqualFold(base, filepath.Base(self)))
}

// isCodexProgram: the name is Codex's own program (the app's and the command
// line's), not one of its helpers.
func isCodexProgram(name string) bool {
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(name, `\`, "/"))), ".exe")
	return base == "codex" || strings.HasPrefix(base, "codex-x86_64") || strings.HasPrefix(base, "codex-aarch64")
}

// isClaudeProgram: the name is Claude Code's program.
func isClaudeProgram(name string) bool {
	return strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(name, `\`, "/"))), ".exe") == "claude"
}

// sessionProcess is the Claude Code program this process runs under: its
// parent, or the nearest of the parent's own parents (a hook runs through
// shells); the parent itself when none of them is Claude Code.
func sessionProcess(ppid int64) int64 {
	if isClaudeProgram(processPath(ppid)) {
		return ppid
	}
	list, _ := processes()
	if p := ancestorOf(ppid, list, isClaudeProgram); p != 0 {
		return p
	}
	return ppid
}

// codexAncestor is the Codex program that started this process, directly or
// through a shell: for a hook, the one running its thread's turn; 0 when none.
func codexAncestor() int64 {
	parent := int64(os.Getppid())
	if isCodexProgram(processPath(parent)) {
		return parent
	}
	list, _ := processes()
	return ancestorOf(parent, list, isCodexProgram)
}

// ancestorOf is the nearest of pid and its parents (four at most) whose
// program's name matches; 0 when none does.
func ancestorOf(pid int64, list []procInfo, match func(name string) bool) int64 {
	byPid := make(map[int64]procInfo, len(list))
	for _, p := range list {
		byPid[p.Pid] = p
	}
	for range 4 {
		p, ok := byPid[pid]
		if !ok {
			return 0
		}
		if match(p.Name) {
			return p.Pid
		}
		if p.Parent <= 0 || p.Parent == pid {
			return 0
		}
		pid = p.Parent
	}
	return 0
}

// codexRunning: a Codex program runs on this computer; true when the
// processes cannot be listed. A thread's turn runs only inside one.
var codexRunning = func() bool {
	list, ok := processes()
	if !ok {
		return true
	}
	for _, p := range list {
		if isCodexProgram(p.Name) {
			return true
		}
	}
	return false
}
