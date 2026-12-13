//go:build !windows

package bridge

import "path/filepath"

// finalPath is where a file or folder that exists really is, links followed.
func finalPath(p string) (string, bool) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	abs, err := filepath.Abs(real)
	return abs, err == nil
}

// shortPath: only Windows has 8.3 names.
func shortPath(string) string { return "" }
