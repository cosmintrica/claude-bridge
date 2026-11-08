//go:build !windows

package bridge

import (
	"errors"
	"os/exec"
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
