// What `claude-bridge setup` writes, and the setup itself. The pieces it
// writes are plain functions, so the tests can check them without touching
// real files.
//
// Layout in the bridge's home (~/.claude-bridge):
//
//	bin/claude-bridge(.exe)   the program; Claude's settings point at it
//	bin/old/                  earlier copies that running sessions may still use
//
// An update puts the new program in place (a running copy is first moved to
// bin/old, which Windows allows), so Claude's settings are written only once.
// A session keeps the server it started with; hooks use the new program at once.
package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	Name       = "claude-bridge"
	Permission = "mcp__claude-bridge"
)

// Paths are written with forward slashes, which every shell and Claude Code read alike.
type Paths struct{ Home, Binary string }

func fwd(p string) string { return strings.ReplaceAll(p, `\`, "/") }

func PathsFor(home, binaryName string) Paths {
	return Paths{Home: fwd(home), Binary: fwd(filepath.Join(home, "bin", binaryName))}
}

func InstallPaths(home string) Paths { return PathsFor(home, BinaryName()) }

func McpEntry(p Paths) *OMap {
	return omap("type", "stdio", "command", p.Binary, "args", []any{"serve"}, "env", NewOMap())
}

// HookCommand: Claude Code runs a hook through Git Bash, PowerShell or sh,
// depending on the version and the computer. A command without quotes reads
// the same in all of them. "exit $LASTEXITCODE" keeps the program's exit code:
// PowerShell would turn the 2 that wakes a session into 1, while in Bash and sh
// the unset variable leaves a plain "exit", which keeps the last command's code too.
// A path with a space is written in its short form (C:/Users/JOHNSM~1/...), which
// has none. Quoted, PowerShell would not run it (a quoted path is text there, and
// every hook would fail); that is the last resort, for disks without short names.
func HookCommand(p Paths, mode string) string {
	bin := p.Binary
	if strings.ContainsAny(bin, " \t") {
		if short := withoutSpaces(bin); short != "" {
			bin = short
		} else {
			bin = `"` + bin + `"`
		}
	}
	return bin + " hook " + mode + "; exit $LASTEXITCODE"
}

// withoutSpaces is p with its folders up to the last one with a space in their
// short form; "" when the disk keeps no short names (or outside Windows).
func withoutSpaces(p string) string {
	long := filepath.FromSlash(p)
	i := strings.LastIndexAny(long, " \t")
	prefix, rest := long, ""
	if end := strings.IndexAny(long[i:], `\/`); end >= 0 {
		prefix, rest = long[:i+end], long[i+end:]
	}
	short := shortPath(prefix)
	if short == "" || strings.ContainsAny(short, " \t") {
		return ""
	}
	return fwd(short + rest)
}

func BridgeHooks(p Paths) *OMap {
	entry := func(mode string) *OMap {
		return omap("type", "command", "command", HookCommand(p, mode), "timeout", json.Number("15"))
	}
	return omap(
		// At start, resume, clear and compact: who am I, who else works, handoffs.
		"SessionStart", omap("hooks", []any{entry("start")}),
		// When the user writes: mention unread messages.
		"UserPromptSubmit", omap("hooks", []any{entry("prompt")}),
		// Before a file edit: refuse files another active session claimed.
		"PreToolUse", omap("matcher", "Edit|Write|MultiEdit|NotebookEdit", "hooks", []any{entry("guard")}),
		// After every turn: wait in the background; a direct message wakes the session (exit code 2).
		// rewakeMessage and rewakeSummary replace Claude Code's default "Stop hook blocking error" label.
		"Stop", omap("hooks", []any{omap(
			"type", "command",
			"command", HookCommand(p, "stop"),
			"asyncRewake", true,
			"rewakeMessage", "claude-bridge woke this session:",
			"rewakeSummary", "claude-bridge: a message from another session",
			"timeout", json.Number("43200"),
		)}),
	)
}

// CodexHookCommand: Codex runs a hook through cmd.exe on Windows (sh elsewhere),
// so the program's path is written the way this computer writes it.
func CodexHookCommand(p Paths) string {
	bin := filepath.FromSlash(p.Binary)
	if strings.ContainsAny(bin, " \t") {
		bin = `"` + bin + `"`
	}
	return bin + " hook codex"
}

// CodexHooks is what the bridge puts in Codex's hooks.json: one command for
// every event; the program reads the event from its input.
func CodexHooks(p Paths) *OMap {
	entry := func(matcher, timeout string) *OMap {
		hook := omap("type", "command", "command", CodexHookCommand(p), "timeout", json.Number(timeout))
		if matcher == "" {
			return omap("hooks", []any{hook})
		}
		return omap("matcher", matcher, "hooks", []any{hook})
	}
	return omap(
		// At start, resume, clear and compact: who am I, who else works, handoffs.
		"SessionStart", entry("", "15"),
		// When the user writes: mention unread messages.
		"UserPromptSubmit", entry("", "15"),
		// Before a file edit: refuse files another active session claimed. Before a bridge tool: tell it the thread.
		"PreToolUse", entry(`^(apply_patch|Edit|Write)$|^mcp__claude.bridge__`, "15"),
		// At the end of a turn: a direct message continues the turn.
		"Stop", entry("", "15"),
		// When the thread ends: it leaves the bridge and its claims end. Codex allows this one 3 seconds.
		"SessionEnd", entry("", "3"),
	)
}

var (
	reBridgeWord = regexp.MustCompile(`(?i)claude-bridge`)
	reNodeHook   = regexp.MustCompile(`hook\.m?js"? (start|stop|prompt|guard)\b`)
	reGoHook     = regexp.MustCompile(`(?i)claude-bridge(\.exe)?"? hook (start|stop|prompt|guard|codex)\b`)
)

// isBridgeHook finds this program's hooks and those of the Node version, so an
// update replaces them and a removal takes them all out.
func isBridgeHook(h any) bool {
	m, ok := h.(*OMap)
	if !ok {
		return false
	}
	v, _ := m.Get("command")
	c, ok := v.(string)
	return ok && reBridgeWord.MatchString(c) && (reNodeHook.MatchString(c) || reGoHook.MatchString(c))
}

// withoutBridgeHooks is an event's entries without the bridge's hooks; an
// entry left with no hooks goes too. The entries are changed in place.
func withoutBridgeHooks(entries []any) []any {
	var kept []any
	for _, e := range entries {
		em, isObj := e.(*OMap)
		var list []any
		if isObj {
			hv, _ := em.Get("hooks")
			list, isObj = hv.([]any)
		}
		if !isObj {
			kept = append(kept, e)
			continue
		}
		var rest []any
		for _, h := range list {
			if !isBridgeHook(h) {
				rest = append(rest, h)
			}
		}
		if len(rest) == 0 {
			continue
		}
		em.Set("hooks", rest)
		kept = append(kept, em)
	}
	return kept
}

// bridgeEntryInPlace: the event already holds the bridge's entry, once, as it
// should be (key order aside).
func bridgeEntryInPlace(entries []any, want *OMap) bool {
	found := 0
	same := false
	for _, e := range entries {
		em, ok := e.(*OMap)
		if !ok {
			continue
		}
		hv, _ := em.Get("hooks")
		list, _ := hv.([]any)
		for _, h := range list {
			if isBridgeHook(h) {
				found++
				same = len(list) == 1 && sameJSON(em, want)
			}
		}
	}
	return found == 1 && same
}

// dropBridgeHooks takes every claude-bridge hook out of s["hooks"]; an event,
// or the hooks object, left empty goes too.
func dropBridgeHooks(s *OMap) {
	v, ok := s.Get("hooks")
	if !ok {
		return
	}
	hooks, ok := v.(*OMap)
	if !ok {
		return
	}
	for _, event := range hooks.Keys() {
		ev, _ := hooks.Get(event)
		entries, ok := ev.([]any)
		if !ok {
			continue
		}
		if kept := withoutBridgeHooks(entries); len(kept) > 0 {
			hooks.Set(event, kept)
		} else {
			hooks.Delete(event)
		}
	}
	if hooks.Len() == 0 {
		s.Delete("hooks")
	}
}

// WithoutBridge is the settings without any claude-bridge hook or permission.
// Everything else stays as it was.
func WithoutBridge(settings *OMap) *OMap {
	s := cloneJSON(settings).(*OMap)
	dropBridgeHooks(s)
	if v, ok := s.Get("permissions"); ok {
		if perms, ok := v.(*OMap); ok {
			if av, ok := perms.Get("allow"); ok {
				if allow, ok := av.([]any); ok {
					var rest []any
					for _, x := range allow {
						if x != Permission {
							rest = append(rest, x)
						}
					}
					if len(rest) > 0 {
						perms.Set("allow", rest)
					} else {
						perms.Delete("allow")
					}
					if perms.Len() == 0 {
						s.Delete("permissions")
					}
				}
			}
		}
	}
	return s
}

// WithBridge is the settings with the bridge's hooks and permission, changed
// as little as possible: what is already right stays where it is, so a file
// Claude Code wrote again in its own key order needs no change at all.
func WithBridge(settings *OMap, p Paths) *OMap {
	s := withHooks(settings, BridgeHooks(p))
	perms, _ := getOMap(s, "permissions")
	if perms == nil {
		perms = NewOMap()
		s.Set("permissions", perms)
	}
	v, _ := perms.Get("allow")
	allow, _ := v.([]any)
	for _, x := range allow {
		if x == Permission {
			return s
		}
	}
	perms.Set("allow", append(allow, Permission))
	return s
}

// withHooks is a copy of settings whose "hooks" hold the bridge's entry for
// each event of want, in place of any earlier bridge hook; bridge hooks under
// other events go.
func withHooks(settings *OMap, want *OMap) *OMap {
	s := cloneJSON(settings).(*OMap)
	hooks, _ := getOMap(s, "hooks")
	if hooks == nil {
		hooks = NewOMap()
		s.Set("hooks", hooks)
	}
	for _, event := range hooks.Keys() {
		if _, ours := want.Get(event); ours {
			continue
		}
		// A bridge hook under an event the bridge no longer uses goes.
		ev, _ := hooks.Get(event)
		if entries, ok := ev.([]any); ok {
			if kept := withoutBridgeHooks(entries); len(kept) > 0 {
				hooks.Set(event, kept)
			} else {
				hooks.Delete(event)
			}
		}
	}
	for _, event := range want.Keys() {
		w, _ := want.Get(event)
		entry := w.(*OMap)
		ev, _ := hooks.Get(event)
		entries, _ := ev.([]any)
		if bridgeEntryInPlace(entries, entry) {
			continue
		}
		hooks.Set(event, append(withoutBridgeHooks(entries), entry))
	}
	return s
}

func getOMap(m *OMap, k string) (*OMap, bool) {
	v, ok := m.Get(k)
	if !ok {
		return nil, false
	}
	o, ok := v.(*OMap)
	return o, ok
}

// sameJSON compares by meaning: the order of an object's keys does not count
// (Claude Code writes its settings in its own order), the order of a list does.
func sameJSON(a, b any) bool { return canonicalJSON(a) == canonicalJSON(b) }

func canonicalJSON(v any) string {
	var buf bytes.Buffer
	writeCanonical(&buf, v)
	return buf.String()
}

func writeCanonical(buf *bytes.Buffer, v any) {
	switch x := v.(type) {
	case *OMap:
		keys := x.Keys()
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeJSONValue(buf, k)
			buf.WriteByte(':')
			val, _ := x.Get(k)
			writeCanonical(buf, val)
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeCanonical(buf, e)
		}
		buf.WriteByte(']')
	default:
		writeJSONValue(buf, x)
	}
}

// ---- the setup itself ----

func globalConfigPath(env Env) string {
	if d := env["CLAUDE_CONFIG_DIR"]; d != "" {
		return filepath.Join(d, ".claude.json")
	}
	return filepath.Join(homeDir(), ".claude.json")
}

func readOrdered(file string) (*OMap, error) {
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return NewOMap(), nil
	}
	if err != nil {
		return nil, err
	}
	v, err := ParseOrdered(bytes.TrimPrefix(data, utf8BOM))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	m, ok := v.(*OMap)
	if !ok {
		return nil, fmt.Errorf("%s does not hold a JSON object", file)
	}
	return m, nil
}

var utf8BOM = []byte("\ufeff")

// writeAtomic replaces a file through a copy of its own beside it, so a
// reader never sees half of it. A link is followed to the file it names, and
// the file keeps its permissions.
func writeAtomic(file string, data []byte) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Lstat(file); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if target, err := filepath.EvalSymlinks(file); err == nil {
				file = target
			}
		}
		if fi, err := os.Stat(file); err == nil {
			mode = fi.Mode().Perm()
		}
	}
	tmp := fmt.Sprintf("%s.claude-bridge-%d.tmp", file, os.Getpid())
	if err := os.WriteFile(tmp, data, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := renameRetry(tmp, file); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// renameRetry: on Windows a file another program has open for a moment (an
// antivirus scan, an editor, Claude Code reading its settings) cannot be
// replaced until it lets go.
func renameRetry(from, to string) error {
	var err error
	for i := 0; i < 6; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(time.Duration(50<<i) * time.Millisecond)
	}
	return err
}

var reIndent = regexp.MustCompile(`\n( +|\t)"`)

// writeJSONLike writes JSON with the file's own indentation and line endings.
func writeJSONLike(file string, data *OMap) error {
	old, err := os.ReadFile(file)
	if err != nil {
		old = []byte("{\n  \"x\": 1\n}\n")
	}
	indent := "  "
	if m := reIndent.FindSubmatch(old); m != nil {
		indent = string(m[1])
	}
	eol := "\n"
	if bytes.Contains(old, []byte("\r\n")) {
		eol = "\r\n"
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(CompactJSON(data)), "", indent); err != nil {
		return err
	}
	text := strings.ReplaceAll(pretty.String(), "\n", eol) + eol
	if bytes.HasPrefix(old, utf8BOM) {
		text = string(utf8BOM) + text
	}
	return writeAtomic(file, []byte(text))
}

func fileSHA(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func sameContent(a, b string) (bool, error) {
	ha, err := fileSHA(a)
	if err != nil {
		return false, err
	}
	hb, err := fileSHA(b)
	if err != nil {
		return false, err
	}
	return ha == hb, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// installBinary puts the program in place. A copy that running sessions use
// cannot be overwritten on Windows, but it can be moved aside.
func installBinary(src, dst string) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.new", dst, os.Getpid()) // two setups at once never share it
	if err := copyFile(src, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	old := filepath.Join(dir, "old")
	aside := ""
	if _, err := os.Stat(dst); err == nil {
		if err := os.MkdirAll(old, 0o755); err != nil {
			os.Remove(tmp)
			return err
		}
		aside = filepath.Join(old, fmt.Sprintf("%d-%s", time.Now().UnixMilli(), filepath.Base(dst)))
		if err := renameRetry(dst, aside); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	if err := renameRetry(tmp, dst); err != nil {
		if aside != "" {
			renameRetry(aside, dst) // the old program goes back, so the sessions' hooks keep working
		}
		os.Remove(tmp)
		return err
	}
	// Copies no session runs any more can go; one still running stays for next time.
	if entries, err := os.ReadDir(old); err == nil {
		for _, e := range entries {
			os.Remove(filepath.Join(old, e.Name()))
		}
	}
	return nil
}

func backupFiles(home, action string, files ...string) (string, error) {
	dir := filepath.Join(home, "backups", time.Now().Format("20060102-150405")+"-before-"+action)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		to := filepath.Join(dir, filepath.Base(file))
		if err := os.WriteFile(to, data, 0o644); err != nil {
			return "", err
		}
		// Checked against what was read: running sessions may rewrite the file meanwhile.
		a := fmt.Sprintf("%x", sha256.Sum256(data))
		b, _ := fileSHA(to)
		if a != b {
			return "", fmt.Errorf("the backup of %s does not match; nothing was changed", file)
		}
	}
	return dir, nil
}

func currentMcp(global string) *OMap {
	j, err := readOrdered(global)
	if err != nil {
		return nil
	}
	servers, _ := getOMap(j, "mcpServers")
	entry, _ := getOMap(servers, Name)
	return entry
}

func mcpMatches(entry, want *OMap) bool {
	if entry == nil || want == nil {
		return false
	}
	c1, _ := entry.Get("command")
	c2, _ := want.Get("command")
	a1, _ := entry.Get("args")
	a2, _ := want.Get("args")
	return c1 == c2 && sameJSON(a1, a2)
}

// claudeCLI runs the claude command with the setup's own environment, so a
// CLAUDE_CONFIG_DIR given to the setup is the one the command changes.
// CLAUDE_BRIDGE_NO_CLI makes the setup write the file directly (the tests use it).
func claudeCLI(env Env, args ...string) error {
	if env["CLAUDE_BRIDGE_NO_CLI"] != "" {
		return fmt.Errorf("the claude command is not used here")
	}
	cmd := exec.Command("claude", args...)
	cmd.Env = env.List()
	hideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("claude %s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// setMcp writes the MCP entry through `claude mcp` when the CLI is there (it
// locks the file that running sessions write too), else directly.
func setMcp(env Env, global string, want *OMap) error {
	viaCLI := claudeCLI(env, "--version") == nil
	if currentMcp(global) != nil {
		if viaCLI {
			if err := claudeCLI(env, "mcp", "remove", "--scope", "user", Name); err != nil {
				return err
			}
		} else {
			j, err := readOrdered(global)
			if err != nil {
				return err
			}
			if servers, _ := getOMap(j, "mcpServers"); servers != nil {
				servers.Delete(Name)
			}
			if err := writeJSONLike(global, j); err != nil {
				return err
			}
		}
	}
	if want == nil {
		return nil
	}
	if viaCLI {
		cmd, _ := want.Get("command")
		args, _ := want.Get("args")
		all := []string{"mcp", "add", "--scope", "user", Name, "--", cmd.(string)}
		for _, a := range args.([]any) {
			all = append(all, a.(string))
		}
		err := claudeCLI(env, all...)
		if err == nil {
			return nil
		}
		// Removed but not added again: the sessions would lose their bridge
		// tools, so the entry goes into the file directly.
		if putMcp(global, want) != nil {
			return err
		}
		return nil
	}
	return putMcp(global, want)
}

func putMcp(global string, want *OMap) error {
	j, err := readOrdered(global)
	if err != nil {
		return err
	}
	servers, _ := getOMap(j, "mcpServers")
	if servers == nil {
		servers = NewOMap()
		j.Set("mcpServers", servers)
	}
	servers.Set(Name, want)
	return writeJSONLike(global, j)
}

// ---- Codex: the MCP server in config.toml, the hooks in hooks.json ----

// The bridge's entry in Codex's config.toml is the [mcp_servers.claude-bridge]
// table with setup's comment line just above it: Codex keeps a comment above a
// table where it is when it writes the file. What Codex adds there later stays:
// keys in the table and its sub-tables (a tool's approval) until the entry
// goes, tables after it (its trust in hooks) always.
const (
	codexMark   = `# claude-bridge: written by "claude-bridge setup"; "claude-bridge setup remove" takes it out`
	codexOldEnd = "# <<< claude-bridge" // the first 0.5.0 build closed the entry with this line
	tomlBridge  = `("claude-bridge"|'claude-bridge'|claude-bridge)`
)

var (
	reTomlHeader     = regexp.MustCompile(`^[ \t]*(\[\[?)([^\[\]]*)\]\]?[ \t]*(#.*)?$`)
	reTomlNothing    = regexp.MustCompile(`^[ \t]*(#.*)?$`)
	reTomlKey        = regexp.MustCompile(`^[ \t]*([A-Za-z0-9_-]+)[ \t]*=`)
	reTomlCommand    = regexp.MustCompile(`^[ \t]*command[ \t]*=[ \t]*("([^"\\]|\\.)*"|'[^']*')[ \t]*(#.*)?$`)
	reTomlArgs       = regexp.MustCompile(`^[ \t]*args[ \t]*=[ \t]*\[[^\[\]]*\][ \t]*(#.*)?$`)
	reMcpServersLine = regexp.MustCompile(`^[ \t]*mcp_servers[ \t]*=`)
	reBridgeDotted   = regexp.MustCompile(`^[ \t]*mcp_servers[ \t]*\.[ \t]*` + tomlBridge + `[ \t]*[.=]`)
	reBridgeKey      = regexp.MustCompile(`^[ \t]*` + tomlBridge + `[ \t]*[.=]`)
)

func tomlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// tomlKeyPath is a dotted key's parts, unquoted.
func tomlKeyPath(s string) []string {
	var parts []string
	var cur strings.Builder
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '.':
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(parts, strings.TrimSpace(cur.String()))
}

// tomlLines is a file's lines, each with its line end.
func tomlLines(text string) []string {
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func bare(line string) string { return strings.TrimRight(line, "\r\n") }

func lineEnd(line string) string { return line[len(bare(line)):] }

func codexEntryLines(p Paths) []string {
	return []string{codexMark, "[mcp_servers.claude-bridge]", "command = " + tomlString(p.Binary), `args = ["serve", "--codex"]`}
}

// codexEntry is where the bridge's MCP server is in config.toml's lines.
type codexEntry struct {
	table, from, end int      // its [mcp_servers.claude-bridge] line, its first line, after its last; -1: none
	marked           bool     // setup's comment is just above the table
	spans            [][2]int // its lines and its sub-tables': [from, to)
	inline, theirs   bool     // mcp_servers set on one line; a claude-bridge server setup did not write
}

func findCodexEntry(lines []string) codexEntry {
	e := codexEntry{table: -1, from: -1, end: -1}
	var path []string // the table a line is in
	for i := range lines {
		l := bare(lines[i])
		m := reTomlHeader.FindStringSubmatch(l)
		if m == nil {
			switch {
			case len(path) == 0 && reMcpServersLine.MatchString(l):
				e.inline = true
			case len(path) == 0 && reBridgeDotted.MatchString(l), len(path) == 1 && path[0] == "mcp_servers" && reBridgeKey.MatchString(l):
				e.theirs = true
			}
			continue
		}
		path = tomlKeyPath(m[2])
		if len(path) < 2 || path[0] != "mcp_servers" || path[1] != "claude-bridge" {
			continue
		}
		// A table runs to the next header; comments and blank lines just
		// before that header are the next table's.
		end := i + 1
		for end < len(lines) && !reTomlHeader.MatchString(bare(lines[end])) {
			end++
		}
		for end > i+1 && reTomlNothing.MatchString(bare(lines[end-1])) {
			end--
		}
		from := i
		if len(path) == 2 {
			if m[1] == "[[" || e.table >= 0 {
				e.theirs = true
				continue
			}
			above := ""
			if i > 0 {
				above = strings.TrimSpace(bare(lines[i-1]))
			}
			e.table, e.end = i, end
			if strings.HasPrefix(above, "#") && strings.Contains(above, "claude-bridge setup") {
				e.marked, from = true, i-1
			} else {
				e.theirs = true
			}
			e.from = from
		}
		e.spans = append(e.spans, [2]int{from, end})
	}
	return e
}

// withoutOldEnd drops the closing line of the first 0.5.0 build, which Codex
// may have moved past tables of its own.
func withoutOldEnd(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.TrimSpace(l) != codexOldEnd {
			out = append(out, l)
		}
	}
	return out
}

// WithoutCodexEntry is config.toml without the bridge's MCP server: its table,
// setup's comment and the table's sub-tables. Everything else stays.
func WithoutCodexEntry(text string) string {
	lines := withoutOldEnd(tomlLines(text))
	e := findCodexEntry(lines)
	if !e.marked {
		return strings.Join(lines, "")
	}
	drop := map[int]bool{}
	for _, s := range e.spans {
		for i := s[0]; i < s[1]; i++ {
			drop[i] = true
		}
	}
	// When nothing follows, the blank lines around the entry go with it.
	rest := false
	for i := e.from; i < len(lines) && !rest; i++ {
		rest = !drop[i] && !reTomlNothing.MatchString(bare(lines[i]))
	}
	if !rest {
		if e.from > 0 && strings.TrimSpace(lines[e.from-1]) == "" {
			drop[e.from-1] = true
		}
		for i := e.from; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "" {
				drop[i] = true
			}
		}
	}
	// Where the entry was, one blank line is enough.
	var out strings.Builder
	gap, blank := false, false
	for i, l := range lines {
		if drop[i] {
			gap = true
			continue
		}
		empty := strings.TrimSpace(l) == ""
		if gap && empty && blank {
			continue
		}
		if !empty {
			gap = false
		}
		blank = empty
		out.WriteString(l)
	}
	return out.String()
}

// WithCodexEntry is config.toml with the bridge's MCP server: at the end, or,
// when setup wrote it before, with its command and arguments made right and
// whatever else is in it kept. A claude-bridge server setup did not write is
// left alone, with an error.
func WithCodexEntry(text string, p Paths) (string, error) {
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	lines := withoutOldEnd(tomlLines(text))
	e := findCodexEntry(lines)
	want := codexEntryLines(p)
	switch {
	case e.inline:
		return "", fmt.Errorf("its config.toml sets mcp_servers on one line; add [mcp_servers.claude-bridge] with command = %s and args = %s by hand", tomlString(p.Binary), want[3][len("args = "):])
	case e.theirs:
		return "", fmt.Errorf("its config.toml already has an MCP server named claude-bridge that setup did not write; take it out, then run setup again")
	case e.table < 0:
		out := strings.Join(lines, "")
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += eol
		}
		if out != "" {
			out += eol
		}
		return out + strings.Join(want, eol) + eol, nil
	}
	lines[e.from] = want[0] + lineEnd(lines[e.from])
	var missing []string
	for _, k := range []struct {
		key, line string
		ok        *regexp.Regexp
	}{{"command", want[2], reTomlCommand}, {"args", want[3], reTomlArgs}} {
		found := false
		for i := e.table + 1; i < e.end && !found; i++ {
			if m := reTomlKey.FindStringSubmatch(bare(lines[i])); m != nil && m[1] == k.key {
				if !k.ok.MatchString(bare(lines[i])) {
					return "", fmt.Errorf("its config.toml has the claude-bridge server's %s written in a way setup does not change; take the server out, then run setup again", k.key)
				}
				lines[i], found = k.line+lineEnd(lines[i]), true
			}
		}
		if !found {
			missing = append(missing, k.line+eol)
		}
	}
	if len(missing) > 0 {
		if lineEnd(lines[e.table]) == "" {
			lines[e.table] += eol
		}
		lines = append(lines[:e.table+1], append(missing, lines[e.table+1:]...)...)
	}
	return strings.Join(lines, ""), nil
}

// codexPlan is what setup changes in Codex, when Codex is on this computer.
type codexPlan struct {
	found                 bool
	problem               string // why Codex is left as it is
	configFile, hooksFile string
	config, wantConfig    string
	hooks, wantHooks      *OMap
}

func (c codexPlan) configChange() bool { return c.found && c.wantConfig != c.config }
func (c codexPlan) hooksChange() bool  { return c.found && !sameJSON(c.hooks, c.wantHooks) }

func planCodex(env Env, p Paths, install bool) (codexPlan, error) {
	home := CodexHome(env)
	c := codexPlan{configFile: filepath.Join(home, "config.toml"), hooksFile: filepath.Join(home, "hooks.json")}
	if st, err := os.Stat(home); err != nil || !st.IsDir() {
		return c, nil
	}
	c.found = true
	data, err := os.ReadFile(c.configFile)
	if err != nil && !os.IsNotExist(err) {
		return c, err
	}
	if c.hooks, err = readOrdered(c.hooksFile); err != nil {
		return c, err
	}
	c.config, c.wantConfig, c.wantHooks = string(data), string(data), c.hooks
	bom := ""
	text := c.config
	if strings.HasPrefix(text, string(utf8BOM)) {
		bom, text = string(utf8BOM), text[len(utf8BOM):]
	}
	if !install {
		c.wantConfig = bom + WithoutCodexEntry(text)
		c.wantHooks = cloneJSON(c.hooks).(*OMap)
		dropBridgeHooks(c.wantHooks)
		return c, nil
	}
	want, err := WithCodexEntry(text, p)
	if err != nil {
		c.problem = err.Error()
		return c, nil
	}
	c.wantConfig, c.wantHooks = bom+want, withHooks(c.hooks, CodexHooks(p))
	return c, nil
}

// Setup installs, updates or removes the bridge.
//
//	claude-bridge setup                  show what would change
//	claude-bridge setup --apply          install, or update to this program
//	claude-bridge setup remove           show what removing would change
//	claude-bridge setup remove --apply   take it out of Claude's (and Codex's) settings
func Setup(args []string, env Env, out io.Writer) int {
	apply, action := false, "install"
	for _, a := range args {
		switch a {
		case "--apply":
			apply = true
		case "remove":
			action = "remove"
		}
	}
	home := BridgeHome(env)
	p := InstallPaths(home)
	global := globalConfigPath(env)
	settingsFile := filepath.Join(ClaudeConfigDir(env), "settings.json")
	fail := func(err error) int {
		fmt.Fprintf(out, "Nothing changed: %v\n", err)
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	settings, err := readOrdered(settingsFile)
	if err != nil {
		return fail(err)
	}
	if _, err := readOrdered(global); err != nil {
		return fail(err)
	}
	var wantMcp *OMap
	if action == "install" {
		wantMcp = McpEntry(p)
	}
	settingsFor := func(settings *OMap) *OMap {
		if action == "install" {
			return WithBridge(settings, p)
		}
		return WithoutBridge(settings)
	}
	wantSettings := settingsFor(settings)
	mcpChange := currentMcp(global) != nil
	if action == "install" {
		mcpChange = !mcpMatches(currentMcp(global), wantMcp)
	}
	settingsChange := !sameJSON(settings, wantSettings)
	codex, err := planCodex(env, p, action == "install")
	if err != nil {
		return fail(err)
	}
	binary := filepath.FromSlash(p.Binary)
	binChange := false
	if action == "install" {
		same, _ := sameContent(self, binary)
		binChange = !same
	}

	if action == "install" {
		fmt.Fprintf(out, "claude-bridge %s for every Claude account on this computer, and Codex:\n", Version)
		if binChange {
			was := "none"
			if _, err := os.Stat(binary); err == nil {
				was = "another version"
			}
			fmt.Fprintf(out, "- program: copy to %s (there now: %s)\n", p.Binary, was)
		} else {
			fmt.Fprintln(out, "- program: already current")
		}
	} else {
		fmt.Fprintln(out, "Remove claude-bridge from Claude's and Codex's settings (its messages and notes stay in its folder):")
	}
	mcpText := "no change"
	if mcpChange {
		mcpText = fmt.Sprintf("MCP server \"%s\" taken out", Name)
		if wantMcp != nil {
			mcpText = fmt.Sprintf("MCP server \"%s\" (user scope) -> %s serve", Name, p.Binary)
		}
	}
	fmt.Fprintf(out, "- %s: %s\n", global, mcpText)
	settingsText := "no change"
	if settingsChange {
		settingsText = "its hooks and permission taken out"
		if action == "install" {
			settingsText = fmt.Sprintf("hooks SessionStart, UserPromptSubmit, PreToolUse (edits), Stop (wake-up) and permission \"%s\"", Permission)
		}
	}
	fmt.Fprintf(out, "- %s: %s\n", settingsFile, settingsText)
	switch {
	case !codex.found:
		fmt.Fprintln(out, "- Codex: not on this computer")
	case codex.problem != "":
		fmt.Fprintf(out, "- Codex: left as it is: %s\n", codex.problem)
	default:
		configText, hooksText := "no change", "no change"
		if codex.configChange() {
			configText = fmt.Sprintf("MCP server \"%s\" taken out", Name)
			if action == "install" {
				configText = fmt.Sprintf("MCP server \"%s\" -> %s serve --codex", Name, p.Binary)
			}
		}
		if codex.hooksChange() {
			hooksText = "its hooks taken out"
			if action == "install" {
				hooksText = "hooks SessionStart, UserPromptSubmit, PreToolUse (edits, bridge tools), Stop (messages), SessionEnd"
			}
		}
		fmt.Fprintf(out, "- %s: %s\n", codex.configFile, configText)
		fmt.Fprintf(out, "- %s: %s\n", codex.hooksFile, hooksText)
	}
	if !apply {
		fmt.Fprintln(out, "\nNothing changed. Run again with --apply to do it.")
		return 0
	}

	if binChange {
		if err := installBinary(self, binary); err != nil {
			return fail(err)
		}
	}
	if mcpChange || settingsChange || codex.configChange() || codex.hooksChange() {
		files := []string{global, settingsFile}
		if codex.found {
			files = append(files, codex.configFile, codex.hooksFile)
		}
		dir, err := backupFiles(home, action, files...)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(out, "Backup of the settings: %s\n", dir)
		if mcpChange {
			if err := setMcp(env, global, wantMcp); err != nil {
				fmt.Fprintf(out, "%v\n", err)
			}
		}
		if settingsChange {
			// Read again: a session may have written the file meanwhile (the
			// claude commands above take seconds); what it wrote stays.
			if fresh, err := readOrdered(settingsFile); err == nil {
				wantSettings = settingsFor(fresh)
			}
			if err := writeJSONLike(settingsFile, wantSettings); err != nil {
				fmt.Fprintf(out, "%v\n", err)
			}
		}
		if codex.configChange() {
			if err := writeAtomic(codex.configFile, []byte(codex.wantConfig)); err != nil {
				fmt.Fprintf(out, "%v\n", err)
			}
		}
		if codex.hooksChange() {
			if err := writeJSONLike(codex.hooksFile, codex.wantHooks); err != nil {
				fmt.Fprintf(out, "%v\n", err)
			}
		}
	}
	after, _ := readOrdered(settingsFile)
	ok := sameJSON(after, wantSettings)
	if action == "install" {
		same, _ := sameContent(self, binary)
		ok = ok && same && mcpMatches(currentMcp(global), wantMcp)
	} else {
		ok = ok && currentMcp(global) == nil
	}
	if codex.found && codex.problem == "" {
		config, _ := os.ReadFile(codex.configFile)
		hooks, _ := readOrdered(codex.hooksFile)
		ok = ok && string(config) == codex.wantConfig && sameJSON(hooks, codex.wantHooks)
	}
	if !ok {
		fmt.Fprintln(out, "Something did not stick: check the files above; the backup is above.")
		return 1
	}
	fmt.Fprintln(out, "Done. New sessions get the bridge tools; hooks use the new program at once.")
	if action == "install" && codex.hooksChange() {
		fmt.Fprintln(out, "Codex asks once to trust new hooks: trust the claude-bridge hooks (in the Codex terminal: /hooks). Threads started after that are on the bridge.")
	}
	return 0
}
