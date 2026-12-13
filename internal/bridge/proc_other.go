//go:build !windows

package bridge

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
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

// startDetached starts a program that outlives this process, in a session of its own.
func startDetached(build func() *exec.Cmd) error {
	cmd := build()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
