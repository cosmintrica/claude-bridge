//go:build windows

package bridge

import (
	"strings"
	"syscall"
	"unsafe"
)

var getFinalPathNameByHandle = syscall.NewLazyDLL("kernel32.dll").NewProc("GetFinalPathNameByHandleW")

// finalPath is where a file or folder that exists really is: junctions,
// symbolic links, subst drives and 8.3 short names followed. Go's own
// filepath.EvalSymlinks leaves junctions as they are since Go 1.23.
func finalPath(p string) (string, bool) {
	name, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return "", false
	}
	// No access is asked for; FILE_FLAG_BACKUP_SEMANTICS opens folders too.
	h, err := syscall.CreateFile(name, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", false
	}
	defer syscall.CloseHandle(h)
	buf := make([]uint16, 512)
	for {
		n, _, _ := getFinalPathNameByHandle.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
		if n == 0 {
			return "", false
		}
		if int(n) < len(buf) {
			s := syscall.UTF16ToString(buf[:n])
			switch {
			case strings.HasPrefix(s, `\\?\UNC\`):
				s = `\\` + s[len(`\\?\UNC\`):]
			case strings.HasPrefix(s, `\\?\`):
				s = s[len(`\\?\`):]
			}
			return s, true
		}
		buf = make([]uint16, n) // n is the room it needs
	}
}

// shortPath is a path's 8.3 form ("C:\Users\JOHNSM~1"), which needs no quotes
// in any shell; "" when the volume keeps no short names or the path is missing.
func shortPath(p string) string {
	long, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 512)
	n, err := syscall.GetShortPathName(long, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) >= len(buf) {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}
