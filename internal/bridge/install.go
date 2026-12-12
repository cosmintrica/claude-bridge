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
// A path with a space has to be quoted, which PowerShell does not run; the hooks
// then simply do nothing.
func HookCommand(p Paths, mode string) string {
	bin := p.Binary
	if strings.ContainsAny(bin, " \t") {
		bin = `"` + bin + `"`
	}
	return bin + " hook " + mode + "; exit $LASTEXITCODE"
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
	entry := func(matcher string) *OMap {
		hook := omap("type", "command", "command", CodexHookCommand(p), "timeout", json.Number("15"))
		if matcher == "" {
			return omap("hooks", []any{hook})
		}
		return omap("matcher", matcher, "hooks", []any{hook})
	}
	return omap(
		// At start, resume, clear and compact: who am I, who else works, handoffs.
		"SessionStart", entry(""),
		// When the user writes: mention unread messages.
		"UserPromptSubmit", entry(""),
		// Before a file edit: refuse files another active session claimed. Before a bridge tool: tell it the thread.
		"PreToolUse", entry(`^(apply_patch|Edit|Write)$|^mcp__claude.bridge__`),
		// At the end of a turn: a direct message continues the turn.
		"Stop", entry(""),
		// When the thread ends: it leaves the bridge and its claims end.
		"SessionEnd", entry(""),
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
	v, err := ParseOrdered(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	m, ok := v.(*OMap)
	if !ok {
		return nil, fmt.Errorf("%s does not hold a JSON object", file)
	}
	return m, nil
}

func writeAtomic(file string, data []byte) error {
	tmp := file + ".claude-bridge.tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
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
	tmp := dst + ".new"
	if err := copyFile(src, tmp); err != nil {
		return err
	}
	old := filepath.Join(dir, "old")
	if _, err := os.Stat(dst); err == nil {
		if err := os.MkdirAll(old, 0o755); err != nil {
			return err
		}
		aside := filepath.Join(old, fmt.Sprintf("%d-%s", time.Now().UnixMilli(), filepath.Base(dst)))
		if err := os.Rename(dst, aside); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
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
		a, _ := fileSHA(file)
		b, _ := fileSHA(to)
		if a == "" || a != b {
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
		return claudeCLI(env, all...)
	}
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

const (
	codexBlockStart = `# >>> claude-bridge (written by "claude-bridge setup"; "claude-bridge setup remove" takes it out)`
	codexBlockEnd   = "# <<< claude-bridge"
)

var (
	reCodexBridgeTable = regexp.MustCompile(`(?m)^[ \t]*\[[ \t]*mcp_servers[ \t]*\.[ \t]*("claude-bridge"|'claude-bridge'|claude-bridge)[ \t]*\]`)
	reMcpServersLine   = regexp.MustCompile(`(?m)^[ \t]*mcp_servers[ \t]*=`)
)

func tomlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// codexBlock is the bridge's MCP server in Codex's config.toml, between two
// marks setup finds again.
func codexBlock(p Paths, eol string) string {
	return strings.Join([]string{
		codexBlockStart,
		"[mcp_servers.claude-bridge]",
		"command = " + tomlString(p.Binary),
		`args = ["serve", "--codex"]`,
		codexBlockEnd,
	}, eol) + eol
}

// codexBlockSpan is where the bridge's block is: from its first line to the
// end of its last, or -1.
func codexBlockSpan(text string) (int, int) {
	start := strings.Index(text, codexBlockStart)
	if start < 0 {
		return -1, -1
	}
	n := strings.Index(text[start:], codexBlockEnd)
	if n < 0 {
		return -1, -1
	}
	end := start + n + len(codexBlockEnd)
	if strings.HasPrefix(text[end:], "\r\n") {
		end += 2
	} else if strings.HasPrefix(text[end:], "\n") {
		end++
	}
	return start, end
}

// WithoutCodexBlock is config.toml without the bridge's block and the blank
// line setup put before it. Everything else stays as it was.
func WithoutCodexBlock(text string) string {
	start, end := codexBlockSpan(text)
	if start < 0 {
		return text
	}
	before := text[:start]
	if strings.HasSuffix(before, "\r\n\r\n") {
		before = before[:len(before)-2]
	} else if strings.HasSuffix(before, "\n\n") {
		before = before[:len(before)-1]
	}
	return before + text[end:]
}

// WithCodexBlock is config.toml with the bridge's MCP server, at the end.
// A claude-bridge entry setup did not write is left alone, with an error.
func WithCodexBlock(text string, p Paths) (string, error) {
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	want := codexBlock(p, eol)
	if start, end := codexBlockSpan(text); start >= 0 && text[start:end] == want {
		return text, nil
	}
	rest := WithoutCodexBlock(text)
	if reCodexBridgeTable.MatchString(rest) {
		return "", fmt.Errorf("its config.toml already has an MCP server named claude-bridge that setup did not write; take it out, then run setup again")
	}
	if reMcpServersLine.MatchString(rest) {
		return "", fmt.Errorf(`its config.toml sets mcp_servers on one line; add [mcp_servers.claude-bridge] with command = %s and args = ["serve", "--codex"] by hand`, tomlString(p.Binary))
	}
	if rest != "" && !strings.HasSuffix(rest, "\n") {
		rest += eol
	}
	if rest != "" {
		rest += eol
	}
	return rest + want, nil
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
	if !install {
		c.wantConfig = WithoutCodexBlock(c.config)
		c.wantHooks = cloneJSON(c.hooks).(*OMap)
		dropBridgeHooks(c.wantHooks)
		return c, nil
	}
	want, err := WithCodexBlock(c.config, p)
	if err != nil {
		c.problem = err.Error()
		return c, nil
	}
	c.wantConfig, c.wantHooks = want, withHooks(c.hooks, CodexHooks(p))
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
	wantSettings := WithoutBridge(settings)
	if action == "install" {
		wantMcp = McpEntry(p)
		wantSettings = WithBridge(settings, p)
	}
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
