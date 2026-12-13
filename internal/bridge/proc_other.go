//go:build !windows

package bridge

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// IsAlive tells whether a process still runs; one we may not signal still counts.
func IsAlive(pid int64) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(int(pid), 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func hideWindow(cmd *exec.Cmd) {}

// processPath is the program a process runs, or "".
func processPath(pid int64) string {
	if pid <= 0 {
		return ""
	}
	if p, err := os.Readlink("/proc/" + strconv.FormatInt(pid, 10) + "/exe"); err == nil {
		return p
	}
	out, err := exec.Command("ps", "-p", strconv.FormatInt(pid, 10), "-o", "comm=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// processStarted is when a process started (unix ms), or 0 when that cannot
// be read: with its id, it tells a process from a later one given the same id.
func processStarted(pid int64) int64 {
	if pid <= 0 {
		return 0
	}
	if data, err := os.ReadFile("/proc/" + strconv.FormatInt(pid, 10) + "/stat"); err == nil {
		s := string(data)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			return 0
		}
		f := strings.Fields(s[i+1:])
		boot := linuxBootTime()
		if len(f) <= 19 || boot == 0 {
			return 0
		}
		ticks, _ := strconv.ParseInt(f[19], 10, 64) // field 22: clock ticks after boot, 100 a second
		return boot*1000 + ticks*10
	}
	cmd := exec.Command("ps", "-p", strconv.FormatInt(pid, 10), "-o", "lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(string(out)), " "), time.Local)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// linuxBootTime is when Linux started (unix seconds), or 0. Read once: Linux
// moves it when the clock is set, and the same process must keep the same
// start time for as long as this program watches it.
var linuxBootTime = sync.OnceValue(func() int64 {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			return n
		}
	}
	return 0
})

// processes is every running process; false when they cannot be listed.
func processes() ([]procInfo, bool) {
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil, false
	}
	var list []procInfo
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.ParseInt(f[0], 10, 64)
		parent, err2 := strconv.ParseInt(f[1], 10, 64)
		if err1 == nil && err2 == nil {
			list = append(list, procInfo{Pid: pid, Parent: parent, Name: strings.Join(f[2:], " ")})
		}
	}
	return list, len(list) > 0
}

// startDetached starts a program that outlives this process, in a session of its own.
func startDetached(build func() *exec.Cmd) error {
	cmd := build()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
