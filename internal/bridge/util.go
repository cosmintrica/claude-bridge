package bridge

import (
	"os"
	"strings"
	"time"
)

// Env is the environment a bridge process works from. Tests pass their own.
type Env map[string]string

// OSEnv is this process's environment.
func OSEnv() Env {
	e := Env{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			e[kv[:i]] = kv[i+1:]
		}
	}
	return e
}

// List is the environment as KEY=value lines, for a child process.
func (e Env) List() []string {
	out := make([]string, 0, len(e))
	for k, v := range e {
		out = append(out, k+"="+v)
	}
	return out
}

// NowMS is the time in milliseconds, as the Node version's Date.now().
func NowMS() int64 { return time.Now().UnixMilli() }

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "."
}

// The Node version's text rules, kept so limits and messages match it:
// JavaScript's \s and trim(), and lengths counted in UTF-16 units.

func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func jsTrim(s string) string { return strings.TrimFunc(s, isJSSpace) }

func jsTrimEnd(s string) string { return strings.TrimRightFunc(s, isJSSpace) }

// collapseWS turns every run of white space into one space, like replace(/\s+/g, ' ').
func collapseWS(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		if isJSSpace(r) {
			if !in {
				b.WriteByte(' ')
				in = true
			}
			continue
		}
		in = false
		b.WriteRune(r)
	}
	return b.String()
}

// jsLen is the length JavaScript reports for a string.
func jsLen(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// jsSlice keeps the first max UTF-16 units, never splitting a character.
func jsSlice(s string, max int) string {
	n := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if n+w > max {
			return s[:i]
		}
		n += w
	}
	return s
}

// nullStr and nullInt store an empty value as NULL, as the Node version stores null.
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
