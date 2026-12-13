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
