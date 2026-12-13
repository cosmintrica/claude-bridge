//go:build windows

package bridge

import (
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
	createNoWindow                 = 0x08000000
	createNewProcessGroup          = 0x00000200
	createBreakawayFromJob         = 0x01000000
)

var queryFullProcessImageName = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW")

// IsAlive tells whether a process still runs, as Node's process.kill(pid, 0)
// does on Windows: a process we may not open still counts as running.
func IsAlive(pid int64) bool {
	if pid <= 1 {
		return false
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return err == syscall.ERROR_ACCESS_DENIED
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}

// processStarted is when a process started (unix ms), or 0 when that cannot be
// read: with its id, it tells a process from a later one given the same id.
func processStarted(pid int64) int64 {
	if pid <= 0 {
		return 0
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(h)
	var created, exited, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0
	}
	return created.Nanoseconds() / 1e6
}

// processes is every running process; false when they cannot be listed.
func processes() ([]procInfo, bool) {
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, false
	}
	defer syscall.CloseHandle(snap)
	var out []procInfo
	e := syscall.ProcessEntry32{Size: uint32(unsafe.Sizeof(syscall.ProcessEntry32{}))}
	for err = syscall.Process32First(snap, &e); err == nil; err = syscall.Process32Next(snap, &e) {
		out = append(out, procInfo{Pid: int64(e.ProcessID), Parent: int64(e.ParentProcessID), Name: syscall.UTF16ToString(e.ExeFile[:])})
	}
	return out, len(out) > 0
}

// hideWindow keeps a child process (git) from opening a console window.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// processPath is the program a process runs, or "".
func processPath(pid int64) string {
	if pid <= 0 {
		return ""
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if r, _, _ := queryFullProcessImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// startDetached starts a program that outlives this process, without a
// window: out of this process's job when the job allows it.
func startDetached(build func() *exec.Cmd) error {
	cmd := build()
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | createNewProcessGroup | createBreakawayFromJob}
	if err := cmd.Start(); err != nil {
		cmd = build()
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | createNewProcessGroup}
		if err := cmd.Start(); err != nil {
			return err
		}
	}
	return cmd.Process.Release()
}
