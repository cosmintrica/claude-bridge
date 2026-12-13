// What the setup writes into Claude Code's settings: added once, removed
// cleanly, nothing else touched (test/install.test.js), plus the setup itself
// in a folder of its own.
package bridge

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func parsed(t *testing.T, text string) *OMap {
	t.Helper()
	v, err := ParseOrdered([]byte(text))
	mustOK(t, err)
	return v.(*OMap)
}

const theirsJSON = `{"permissions":{"allow":["Bash(git status)","mcp__other"],"additionalDirectories":["/x"]},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo their own stop hook"}]}]},"model":"opus"}`

func path(t *testing.T, v any, keys ...any) any {
	t.Helper()
	for _, k := range keys {
		switch key := k.(type) {
		case string:
			m, ok := v.(*OMap)
			if !ok {
				t.Fatalf("not an object at %v", key)
			}
			v, _ = m.Get(key)
		case int:
			list, ok := v.([]any)
			if !ok || key >= len(list) {
				t.Fatalf("no item %d", key)
			}
			v = list[key]
		}
	}
	return v
}

func TestInstallAddsFourHooksAndOnePermissionOnceNextToWhatIsThere(t *testing.T) {
	p := PathsFor("/home/someone/.claude-bridge", "claude-bridge")
	theirs := parsed(t, theirsJSON)
	once := WithBridge(theirs, p)
	twice := WithBridge(once, p)
	eq(t, CompactJSON(twice), CompactJSON(once), "running it again changes nothing")
	eq(t, path(t, once, "model"), "opus")
	eq(t, CompactJSON(path(t, once, "permissions", "allow")), `["Bash(git status)","mcp__other","`+Permission+`"]`)
	hooks := path(t, once, "hooks").(*OMap).Keys()
	sort.Strings(hooks)
	eq(t, hooks, []string{"PreToolUse", "SessionStart", "Stop", "UserPromptSubmit"})
	eq(t, len(path(t, once, "hooks", "Stop").([]any)), 2, "their own Stop hook stays")
	eq(t, path(t, once, "hooks", "Stop", 0, "hooks", 0, "command"), "echo their own stop hook")
	eq(t, []any{path(t, once, "hooks", "Stop", 1, "hooks", 0, "asyncRewake"), path(t, once, "hooks", "Stop", 1, "hooks", 0, "command")},
		[]any{true, "/home/someone/.claude-bridge/bin/claude-bridge hook stop; exit $LASTEXITCODE"})
	match(t, path(t, once, "hooks", "Stop", 1, "hooks", 0, "rewakeSummary").(string), `^claude-bridge: `)
	eq(t, path(t, once, "hooks", "PreToolUse", 0, "matcher"), "Edit|Write|MultiEdit|NotebookEdit")
	match(t, path(t, once, "hooks", "SessionStart", 0, "hooks", 0, "command").(string), `claude-bridge hook start; exit \$LASTEXITCODE$`)
}

func TestRemoveGivesBackExactlyTheSettingsFromBeforeAlsoFromTheNodeVersion(t *testing.T) {
	p := PathsFor("/home/someone/.claude-bridge", "claude-bridge")
	theirs := parsed(t, theirsJSON)
	eq(t, CompactJSON(WithoutBridge(WithBridge(theirs, p))), theirsJSON)
	eq(t, CompactJSON(WithoutBridge(WithBridge(NewOMap(), p))), "{}")
	eq(t, CompactJSON(WithoutBridge(theirs)), theirsJSON, "nothing to remove")
	for _, older := range []string{
		"node --disable-warning=ExperimentalWarning C:/x/claude-bridge/src/hook.js stop; exit $LASTEXITCODE",                  // the first Node version
		"node --disable-warning=ExperimentalWarning C:/Users/someone/.claude-bridge/bin/hook.mjs stop; exit $LASTEXITCODE",    // the Node launchers
		`node --disable-warning=ExperimentalWarning "C:/Users/some one/.claude-bridge/bin/hook.mjs" stop; exit $LASTEXITCODE`, // a quoted one
	} {
		s := parsed(t, theirsJSON)
		stop := path(t, s, "hooks").(*OMap)
		list, _ := stop.Get("Stop")
		stop.Set("Stop", append(list.([]any), omap("hooks", []any{omap("type", "command", "command", older, "asyncRewake", true)})))
		eq(t, CompactJSON(WithoutBridge(s)), theirsJSON, "the Node version's hooks are found too: "+older)
		eq(t, len(path(t, WithBridge(s, p), "hooks", "Stop").([]any)), 2, "an update replaces them instead of adding a second set")
	}
}

// reversedDeep turns every object's keys around, as a program that writes the
// file in its own order might.
func reversedDeep(v any) any {
	switch x := v.(type) {
	case *OMap:
		r := NewOMap()
		keys := x.Keys()
		for i := len(keys) - 1; i >= 0; i-- {
			val, _ := x.Get(keys[i])
			r.Set(keys[i], reversedDeep(val))
		}
		return r
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = reversedDeep(e)
		}
		return out
	}
	return v
}

// Claude Code writes its settings again in its own key order; an update then
// has nothing to change (11-13: 0.4.1's update rewrote them for the order alone).
func TestAnUpdateLeavesTheBridgeHooksAloneWhenClaudeReorderedTheFile(t *testing.T) {
	p := PathsFor("/home/someone/.claude-bridge", "claude-bridge")
	reordered := reversedDeep(WithBridge(parsed(t, theirsJSON), p)).(*OMap)
	eq(t, CompactJSON(WithBridge(reordered, p)), CompactJSON(reordered), "nothing to change, so nothing moves")
	eq(t, sameJSON(reordered, WithBridge(parsed(t, theirsJSON), p)), true, "the same settings, key order aside")
}

func TestCommandsCarryNoQuotesSoPowerShellGitBashAndShReadThemAlike(t *testing.T) {
	w := PathsFor(`C:\Users\someone\.claude-bridge`, "claude-bridge.exe")
	eq(t, HookCommand(w, "guard"), "C:/Users/someone/.claude-bridge/bin/claude-bridge.exe hook guard; exit $LASTEXITCODE")
	eq(t, CompactJSON(McpEntry(w)), `{"type":"stdio","command":"C:/Users/someone/.claude-bridge/bin/claude-bridge.exe","args":["serve"],"env":{}}`)
	theirs := parsed(t, theirsJSON)
	eq(t, CompactJSON(WithoutBridge(WithBridge(theirs, w))), theirsJSON, "and they are still found for removal")
	spaced := PathsFor(`C:\Users\some one\.claude-bridge`, "claude-bridge.exe")
	eq(t, HookCommand(spaced, "stop"), `"C:/Users/some one/.claude-bridge/bin/claude-bridge.exe" hook stop; exit $LASTEXITCODE`)
	eq(t, CompactJSON(WithoutBridge(WithBridge(theirs, spaced))), theirsJSON, "a quoted path is found too")
}

// Claude Code may run the hooks through PowerShell, which takes a quoted path for
// text: "C:/Users/some one/..." hook stop failed there with a ParserError.
func TestAHookPathWithASpaceRunsInPowerShellByItsShortName(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PowerShell runs the hooks on Windows")
	}
	home := filepath.Join(t.TempDir(), "some one", ".claude-bridge")
	p := PathsFor(home, "claude-bridge.exe")
	bin := filepath.FromSlash(p.Binary)
	mustOK(t, os.MkdirAll(filepath.Dir(bin), 0o755))
	if s := shortPath(filepath.Dir(home)); s == "" || strings.Contains(s, " ") {
		t.Skip("this disk keeps no short names")
	}
	self, err := os.ReadFile(os.Args[0])
	mustOK(t, err)
	mustOK(t, os.WriteFile(bin, self, 0o755))
	run := func(command string) (int, string) {
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command)
		cmd.Env = cleanEnv(map[string]string{"BRIDGE_TEST_MODE": "hook", "BRIDGE_TEST_HOOK": "guard", "CLAUDE_BRIDGE_HOME": t.TempDir()})
		cmd.Stdin = strings.NewReader(`{"session_id":"x","tool_input":{"file_path":"a.txt"}}`)
		out, _ := cmd.CombinedOutput()
		return cmd.ProcessState.ExitCode(), string(out)
	}
	command := HookCommand(p, "guard")
	notMatch(t, command, `some one|"`)
	match(t, command, `^\S+~\d/\.claude-bridge/bin/claude-bridge\.exe hook guard; exit \$LASTEXITCODE$`)
	code, out := run(command)
	eq(t, code, 0, out)
	code, out = run(`"` + p.Binary + `" hook guard; exit $LASTEXITCODE`)
	eq(t, code != 0, true, "quoted, as before: "+out)
}

func TestSettingsFilesKeepTheirIndentLineEndingsAndKeyOrder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	original := "{\r\n\t\"zeta\": 1,\r\n\t\"alpha\": {\r\n\t\t\"b\": [],\r\n\t\t\"a\": \"<&>\"\r\n\t}\r\n}\r\n"
	mustOK(t, os.WriteFile(file, []byte(original), 0o644))
	s, err := readOrdered(file)
	mustOK(t, err)
	mustOK(t, writeJSONLike(file, s))
	again, _ := os.ReadFile(file)
	eq(t, string(again), original)
}

func TestAnUpdateMovesAProgramThatIsRunningAside(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "bin", BinaryName())
	mustOK(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	mustOK(t, copyFile(os.Args[0], dst))
	busy := exec.Command(dst, "-test.run=^$")
	busy.Env = cleanEnv(map[string]string{"BRIDGE_TEST_MODE": "sleep"})
	mustOK(t, busy.Start())
	defer func() {
		busy.Process.Kill()
		busy.Wait()
	}()
	time.Sleep(300 * time.Millisecond)
	next := filepath.Join(dir, "next")
	mustOK(t, os.WriteFile(next, []byte("the next version"), 0o755))
	mustOK(t, installBinary(next, dst))
	got, _ := os.ReadFile(dst)
	eq(t, string(got), "the next version")
	old, _ := os.ReadDir(filepath.Join(dir, "bin", "old"))
	if runtime.GOOS == "windows" {
		eq(t, len(old), 1, "the running copy waits in bin/old until it is free")
	}
}

func TestSetupInstallsOverTheNodeVersionAndRemovesCleanly(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".claude-bridge") // the hooks are known by this name in their path
	config := t.TempDir()
	env := Env{"CLAUDE_BRIDGE_HOME": home, "CLAUDE_CONFIG_DIR": config, "CLAUDE_BRIDGE_NO_CLI": "1", "CODEX_HOME": filepath.Join(config, "no-codex")}
	nodeHook := func(mode string) string {
		return "node --disable-warning=ExperimentalWarning " + fwd(home) + "/bin/hook.mjs " + mode + "; exit $LASTEXITCODE"
	}
	settings := `{
  "model": "opus",
  "hooks": {
    "SessionStart": [{"hooks": [{"type": "command", "command": "` + nodeHook("start") + `", "timeout": 15}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "echo their own"}]}, {"hooks": [{"type": "command", "command": "` + nodeHook("stop") + `", "asyncRewake": true}]}]
  },
  "permissions": {"allow": ["Bash(ls)", "mcp__claude-bridge"]}
}
`
	mustOK(t, os.WriteFile(filepath.Join(config, "settings.json"), []byte(settings), 0o644))
	global := `{"numStartups": 3, "mcpServers": {"other": {"type": "stdio", "command": "x"}, "claude-bridge": {"type": "stdio", "command": "node", "args": ["` + fwd(home) + `/bin/server.mjs"], "env": {}}}}`
	mustOK(t, os.WriteFile(filepath.Join(config, ".claude.json"), []byte(global), 0o644))

	var out strings.Builder
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	p := InstallPaths(home)
	got, _ := readOrdered(filepath.Join(config, "settings.json"))
	eq(t, path(t, got, "model"), "opus")
	eq(t, len(path(t, got, "hooks", "Stop").([]any)), 2, "their own Stop hook and the bridge's")
	eq(t, path(t, got, "hooks", "Stop", 0, "hooks", 0, "command"), "echo their own")
	eq(t, path(t, got, "hooks", "Stop", 1, "hooks", 0, "command"), HookCommand(p, "stop"))
	eq(t, len(path(t, got, "hooks", "SessionStart").([]any)), 1, "the Node hook was replaced, not doubled")
	eq(t, CompactJSON(path(t, got, "permissions", "allow")), `["Bash(ls)","mcp__claude-bridge"]`)
	g, _ := readOrdered(filepath.Join(config, ".claude.json"))
	eq(t, CompactJSON(path(t, g, "mcpServers", "claude-bridge")), CompactJSON(McpEntry(p)))
	eq(t, path(t, g, "numStartups"), path(t, parsed(t, global), "numStartups"), "the rest of the file stays")
	same, _ := sameContent(os.Args[0], filepath.FromSlash(p.Binary))
	eq(t, same, true, "the program is in place")
	backups, _ := os.ReadDir(filepath.Join(home, "backups"))
	eq(t, len(backups), 1, "one backup of Claude's settings")

	// Claude Code writes the file again in its own key order: the next update leaves it alone.
	settingsFile := filepath.Join(config, "settings.json")
	mustOK(t, writeJSONLike(settingsFile, reversedDeep(got).(*OMap)))
	before, _ := os.ReadFile(settingsFile)
	out.Reset()
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	match(t, out.String(), `program: already current`)
	match(t, out.String(), `settings\.json: no change`)
	after, _ := os.ReadFile(settingsFile)
	eq(t, string(after), string(before), "the file is not written again")
	backups, _ = os.ReadDir(filepath.Join(home, "backups"))
	eq(t, len(backups), 1, "nothing to change: no new backup")

	out.Reset()
	eq(t, Setup([]string{"remove", "--apply"}, env, &out), 0, out.String())
	got, _ = readOrdered(settingsFile)
	eq(t, sameJSON(got, parsed(t, `{"model":"opus","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo their own"}]}]},"permissions":{"allow":["Bash(ls)"]}}`)), true, CompactJSON(got))
	g, _ = readOrdered(filepath.Join(config, ".claude.json"))
	eq(t, CompactJSON(path(t, g, "mcpServers")), `{"other":{"type":"stdio","command":"x"}}`)
}

// fakeClaude plays "claude": "mcp remove" takes the entry out, "mcp add" fails
// after a running session wrote settings.json, and the rest succeeds.
func fakeClaude(args []string) int {
	if len(args) < 2 || args[0] != "mcp" {
		return 0
	}
	switch args[1] {
	case "remove":
		if os.WriteFile(os.Getenv("BRIDGE_TEST_GLOBAL"), []byte(`{"mcpServers": {}}`), 0o644) != nil {
			return 1
		}
	case "add":
		file := os.Getenv("BRIDGE_TEST_SETTINGS")
		settings, err := readOrdered(file)
		if err != nil {
			return 1
		}
		settings.Set("theme", "dark")
		writeJSONLike(file, settings)
		return 1
	}
	return 0
}

func TestSetupKeepsTheBridgeWhenClaudeRefusesTheAddAndASessionsSettingsChange(t *testing.T) {
	bin := t.TempDir()
	self, err := os.ReadFile(os.Args[0])
	mustOK(t, err)
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	mustOK(t, os.WriteFile(filepath.Join(bin, name), self, 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if found, err := exec.LookPath("claude"); err != nil || filepath.Dir(found) != bin {
		t.Fatalf("the real claude command would run: %q %v", found, err) // never let a test touch the real settings
	}
	home := filepath.Join(t.TempDir(), ".claude-bridge")
	config := t.TempDir()
	settingsFile, global := filepath.Join(config, "settings.json"), filepath.Join(config, ".claude.json")
	mustOK(t, os.WriteFile(settingsFile, []byte(`{"model": "opus"}`), 0o644))
	mustOK(t, os.WriteFile(global, []byte(`{"mcpServers": {"claude-bridge": {"type": "stdio", "command": "old", "args": ["serve"], "env": {}}}}`), 0o644))
	env := Env{"CLAUDE_BRIDGE_HOME": home, "CLAUDE_CONFIG_DIR": config, "CODEX_HOME": filepath.Join(config, "no-codex"), "PATH": os.Getenv("PATH"),
		"BRIDGE_TEST_MODE": "fake-claude", "BRIDGE_TEST_GLOBAL": global, "BRIDGE_TEST_SETTINGS": settingsFile}
	var out strings.Builder
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	p := InstallPaths(home)
	g, _ := readOrdered(global)
	eq(t, CompactJSON(path(t, g, "mcpServers", "claude-bridge")), CompactJSON(McpEntry(p)), "claude mcp add failed: the entry is written directly")
	got, _ := readOrdered(settingsFile)
	eq(t, path(t, got, "theme"), "dark", "what a session wrote meanwhile stays")
	eq(t, path(t, got, "hooks", "Stop", 0, "hooks", 0, "command"), HookCommand(p, "stop"))
}

func TestTheDoctorJudgesEachHookAsSetupWritesItAndNamesAnUnreadableSettingsFile(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".claude-bridge")
	config := t.TempDir()
	env := Env{"CLAUDE_BRIDGE_HOME": home, "CLAUDE_CONFIG_DIR": config, "CLAUDE_BRIDGE_NO_CLI": "1", "CODEX_HOME": filepath.Join(config, "no-codex")}
	var out strings.Builder
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	match(t, Doctor(env), `OK +hook Stop\n`)
	match(t, Doctor(env), `OK +hook PreToolUse\n`)
	file := filepath.Join(config, "settings.json")
	settings, err := readOrdered(file)
	mustOK(t, err)
	stop := path(t, settings, "hooks", "Stop", 0, "hooks", 0).(*OMap)
	stop.Delete("asyncRewake") // the same command, but it would never wake the session
	guard := path(t, settings, "hooks", "PreToolUse", 0).(*OMap)
	guard.Set("matcher", "Bash")
	mustOK(t, writeJSONLike(file, settings))
	doctor := Doctor(env)
	match(t, doctor, `FIX +hook Stop\n`)
	match(t, doctor, `FIX +hook PreToolUse\n`)
	match(t, doctor, `OK +hook SessionStart\n`)

	mustOK(t, os.WriteFile(file, []byte(`{"hooks": `), 0o644))
	doctor = Doctor(env)
	match(t, doctor, `FIX +Claude's settings, with the bridge's hooks and permission: .*settings\.json`)
	notMatch(t, doctor, `hook Stop`)
}

func TestFilesSavedWithAByteOrderMarkAreReadAndKeepIt(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".claude-bridge")
	config, codex := t.TempDir(), t.TempDir()
	env := Env{"CLAUDE_BRIDGE_HOME": home, "CLAUDE_CONFIG_DIR": config, "CLAUDE_BRIDGE_NO_CLI": "1", "CODEX_HOME": codex}
	bom := "\ufeff"
	mustOK(t, os.WriteFile(filepath.Join(config, "settings.json"), []byte(bom+"{\r\n  \"model\": \"opus\"\r\n}\r\n"), 0o644))
	// Setup's own entry, saved again by an editor that adds the mark.
	entry := bom + strings.Join(codexEntryLines(InstallPaths(home)), "\n") + "\n"
	mustOK(t, os.WriteFile(filepath.Join(codex, "config.toml"), []byte(entry), 0o644))

	var out strings.Builder
	eq(t, Setup([]string{"--apply"}, env, &out), 0, out.String())
	notMatch(t, out.String(), `did not write|by hand`)
	settings, _ := os.ReadFile(filepath.Join(config, "settings.json"))
	eq(t, strings.HasPrefix(string(settings), bom+"{\r\n"), true, "the mark and the line endings stay")
	got, err := readOrdered(filepath.Join(config, "settings.json"))
	mustOK(t, err)
	eq(t, path(t, got, "model"), "opus")
	toml, _ := os.ReadFile(filepath.Join(codex, "config.toml"))
	eq(t, string(toml), entry, "its own table is found under the mark: nothing to change, no second table")
}

// JavaScript writes half of an emoji (from cut text) as \ud83d, which a Go
// string would turn into U+FFFD: such strings are written back as they were.
func TestHalfAnEmojiInASettingsFileIsWrittenBackAsItWas(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".claude.json")
	original := "{\n  \"cut\": \"start of a prompt \\ud83d\",\n  \"end\": \"\\ude00 rest\",\n  \"list\": [\n    \"a whole one 😀 stays\",\n    \"tab\\t\\\\ud83d is text\"\n  ]\n}\n"
	mustOK(t, os.WriteFile(file, []byte(original), 0o644))
	s, err := readOrdered(file)
	mustOK(t, err)
	cut, _ := s.Get("cut")
	eq(t, CompactJSON(cut), `"start of a prompt \ud83d"`)
	list, _ := s.Get("list")
	eq(t, list.([]any)[1], "tab\t\\ud83d is text", "a backslash before u is text")
	mustOK(t, writeJSONLike(file, s))
	again, _ := os.ReadFile(file)
	eq(t, string(again), original)
}
