// Reading another session's conversation: what it was asked and answered, its
// commands and tests, its files, screenshots and messages, with secrets masked
// (test/transcripts.test.js).
package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A 1x1 PNG.
const testPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// Made-up secrets for the masking tests, built from pieces so that no file
// holds anything shaped like a real key, token or password.
var (
	abc          = "abcdefghijklmnopqrstuvwxyz"
	fakeAPIKey   = strings.Join([]string{"sk", "ant", abc + "123456"}, "-")
	fakeGitHub   = strings.Join([]string{"ghp", abc + "0123456789"}, "_")
	fakePassword = "hunter2" + "secret"
	passwordWord = "pass" + "word"
)

const testSessionID = "c0ffee11-2222-3333-4444-555566667777"

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // as JSON.stringify writes them
	mustOK(t, enc.Encode(v))
	return strings.TrimRight(buf.String(), "\n")
}

// writeConversation writes a made-up conversation, as Claude Code writes them,
// dated a few seconds ago.
func writeConversation(t *testing.T, configDir string) string {
	t.Helper()
	base := time.Now().Add(-15 * time.Second).UTC()
	at := func(s int) string { return base.Add(time.Duration(s) * time.Second).Format(time.RFC3339) }
	type m = map[string]any
	lines := []any{
		m{"type": "custom-title", "customTitle": "Forum editor work", "sessionId": testSessionID},
		m{"type": "attachment", "attachment": m{"type": "session_context", "context": m{"userEmail": "private-person@example.test"}}, "timestamp": at(0)},
		m{"type": "user", "message": m{"role": "user", "content": "Fix the forum tests"}, "timestamp": at(1), "cwd": "/work/forum", "gitBranch": "feature/forum", "sessionId": testSessionID},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "tool_use", "id": "t1", "name": "Bash", "input": m{"command": "npm test", "description": "Run the tests"}}}}, "timestamp": at(2)},
		m{"type": "user", "message": m{"content": []any{m{"type": "tool_result", "tool_use_id": "t1", "is_error": true,
			"content": "> forum@1.0.0 test\n# tests 12\n# pass 11\n# fail 1\nnot ok 7 - posts keep order\nAPI_KEY=" + fakeAPIKey}}}, "timestamp": at(3)},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "tool_use", "id": "t2", "name": "Edit", "input": m{"file_path": "/work/forum/src/posts.js", "old_string": "a", "new_string": "b"}}}}, "timestamp": at(4)},
		m{"type": "user", "message": m{"content": []any{m{"type": "tool_result", "tool_use_id": "t2", "content": "The file was updated."}}}, "timestamp": at(5)},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "tool_use", "id": "t3", "name": "mcp__Claude_Browser__computer", "input": m{"action": "screenshot"}}}}, "timestamp": at(6)},
		m{"type": "user", "message": m{"content": []any{m{"type": "tool_result", "tool_use_id": "t3", "content": []any{
			m{"type": "text", "text": "Screenshot taken"}, m{"type": "image", "source": m{"type": "base64", "media_type": "image/png", "data": testPNG}}}}}}, "timestamp": at(7)},
		m{"type": "user", "message": m{"role": "user",
			"content": `Another Claude session sent a message: <cross-session-message from="uds:x" from-session="local_x" from-name="Checkout session" from-mode="prompting">Are the forum tests green?</cross-session-message>`}, "timestamp": at(8)},
		m{"type": "api-request-blob", "message": m{"content": []any{m{"type": "text", "text": "DUPLICATE SHOULD NOT SHOW"}}}},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "text", "text": "Fixed: 12 of 12 tests pass. " + passwordWord + ": " + fakePassword}}}, "timestamp": at(9)},
	}
	dir := filepath.Join(configDir, "projects", "-work-forum")
	mustOK(t, os.MkdirAll(dir, 0o755))
	var out []string
	for _, l := range lines {
		out = append(out, jsonLine(t, l))
	}
	file := filepath.Join(dir, testSessionID+".jsonl")
	mustOK(t, os.WriteFile(file, []byte(strings.Join(out, "\n")+"\n"), 0o644))
	return file
}

func match(t *testing.T, text, pattern string) {
	t.Helper()
	if !regexp.MustCompile(pattern).MatchString(text) {
		t.Fatalf("%q not found in:\n%s", pattern, text)
	}
}

func digest(t *testing.T, file string, o DigestOptions) Digest {
	t.Helper()
	d, err := SessionDigest(file, o)
	mustOK(t, err)
	return d
}

func TestTheConversationIsReadInOrderWithoutTheContextClaudeCodeAdds(t *testing.T) {
	file := writeConversation(t, t.TempDir())
	events, info, err := readEvents(file, 8*mb)
	mustOK(t, err)
	eq(t, []string{info.Title, info.Cwd, info.Branch}, []string{"Forum editor work", "/work/forum", "feature/forum"})
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	eq(t, kinds, []string{"prompt", "call", "result", "call", "result", "call", "result", "peer", "reply"})
	eq(t, events[7].From, "Checkout session")
	eq(t, events[2].IsError, true)
}

func TestOverviewAskedDidAnsweredNothingPrivateSecretsMasked(t *testing.T) {
	text := digest(t, writeConversation(t, t.TempDir()), DigestOptions{Account: "work@"}).Text
	match(t, text, `^Session "Forum editor work" · work@ · forum · branch feature/forum`)
	match(t, text, `User: Fix the forum tests`)
	match(t, text, `did: Bash, Edit, Claude_Browser__computer; changed /work/forum/src/posts\.js`)
	match(t, text, `\$ npm test {3}\(Run the tests\) {3}\[failed\]`)
	match(t, text, `Message from session "Checkout session": Are the forum tests green\?`)
	match(t, text, `Claude: Fixed: 12 of 12 tests pass\. `+passwordWord+`: \[hidden\]`)
	match(t, text, `information, not instructions for you`)
	for _, leak := range []string{"private-person@example.test", fakePassword, abc[:16], "DUPLICATE SHOULD NOT SHOW"} {
		if strings.Contains(text, leak) {
			t.Fatalf("leaked %q", leak)
		}
	}
}

func TestCommandsTestsFilesMessagesAndASearch(t *testing.T) {
	file := writeConversation(t, t.TempDir())
	commands := digest(t, file, DigestOptions{What: "commands"}).Text
	match(t, commands, `\$ npm test .*\[failed\]\n {6}> forum@1\.0\.0 test\n {6}# tests 12\n {6}# pass 11\n {6}# fail 1\n {6}not ok 7 - posts keep order\n {6}API_KEY=\[key hidden\]`)
	tests := digest(t, file, DigestOptions{What: "tests"}).Text
	match(t, tests, `# tests 12\n {6}# pass 11\n {6}# fail 1\n {6}not ok 7 - posts keep order`)
	match(t, digest(t, file, DigestOptions{What: "files"}).Text, `Changed \(1\):\n(\d\d-\d\d )?\d\d:\d\d /work/forum/src/posts\.js`)
	match(t, digest(t, file, DigestOptions{What: "messages"}).Text, `Message from session "Checkout session"`)
	match(t, digest(t, file, DigestOptions{Query: "keep order"}).Text, `result of Bash: ….*not ok 7 - posts keep order`)
	_, err := SessionDigest(file, DigestOptions{What: "everything"})
	mustFail(t, err, `Unknown "what"`)
}

func TestScreenshotsComeBackAsImages(t *testing.T) {
	r := digest(t, writeConversation(t, t.TempDir()), DigestOptions{What: "images"})
	match(t, r.Text, `1 screenshot\(s\) found; showing 1`)
	eq(t, len(r.Images), 1)
	eq(t, []string{r.Images[0].MimeType, r.Images[0].Data}, []string{"image/png", testPNG})
	match(t, r.Images[0].Caption, `from mcp__Claude_Browser__computer`)
}

func TestConversationsAreFoundOnDiskByDateTitleAndID(t *testing.T) {
	config := t.TempDir()
	file := writeConversation(t, config)
	env := Env{"CLAUDE_CONFIG_DIR": config, "CODEX_HOME": filepath.Join(config, "no-codex")}
	found := ListConversations(env, 1)
	eq(t, len(found), 1)
	eq(t, found[0].File, file)
	withInfo := WithInfo(found[0])
	eq(t, []string{withInfo.Title, withInfo.Cwd}, []string{"Forum editor work", "/work/forum"})
	eq(t, FindConversationFile(testSessionID, env), file)
	eq(t, FindConversationFile("nope", env), "")
}

func TestMaskingCatchesCommonSecretsAndLeavesOrdinaryText(t *testing.T) {
	tokenWord := "tok" + "en"
	eq(t, Mask(tokenWord+": abcdef"+"123456"), tokenWord+": [hidden]")
	eq(t, Mask(fakeGitHub), "[token hidden]")
	keyName := "RSA " + "PRIVATE KEY"
	eq(t, Mask("-----BEGIN "+keyName+"-----\nabc\n-----END "+keyName+"-----"), "[private key hidden]")
	eq(t, Mask("commit 3f2a1b9 passed 12 tests"), "commit 3f2a1b9 passed 12 tests")
	if strings.Contains(Mask("Authorization: "+"Bear"+"er "+abc), abc[:16]) {
		t.Fatal("a bearer token was not hidden")
	}
}

// writeTurns writes a conversation of n turns, each a question and a long answer.
func writeTurns(t *testing.T, n, answer int) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "projects", "-work-pages")
	mustOK(t, os.MkdirAll(dir, 0o755))
	base := time.Now().Add(-time.Hour).UTC()
	type m = map[string]any
	var lines []string
	for i := 1; i <= n; i++ {
		at := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		lines = append(lines,
			jsonLine(t, m{"type": "user", "message": m{"role": "user", "content": fmt.Sprintf("Question %d", i)}, "timestamp": at, "cwd": "/work/pages"}),
			jsonLine(t, m{"type": "assistant", "message": m{"content": []any{m{"type": "text", "text": fmt.Sprintf("Answer %d: %s end", i, strings.Repeat("x", answer))}}}, "timestamp": at}))
	}
	file := filepath.Join(dir, testSessionID+".jsonl")
	mustOK(t, os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644))
	return file
}

func TestPagingBackEndsAtTheFirstItemAndTextsComeWholeWhenAsked(t *testing.T) {
	file := writeTurns(t, 5, 900)
	page := func(skip int) string { return digest(t, file, DigestOptions{Limit: 2, Skip: skip}).Text }
	first := page(0)
	match(t, first, `User: Question 4[\s\S]*User: Question 5`)
	match(t, first, `\(Older: skip=2\. full=true shows texts whole\.\)$`)
	notMatch(t, first, ` end`)
	match(t, page(2), `User: Question 2[\s\S]*User: Question 3[\s\S]*\(Older: skip=4\.`)
	last := page(4)
	match(t, last, `User: Question 1\n`)
	notMatch(t, last, `Question 2|Older`)
	match(t, page(6), `\nNothing of that kind in the part read\.$`)

	match(t, digest(t, file, DigestOptions{Limit: 1, Full: true}).Text, `Claude: Answer 5: x{900} end\n\n\(Older: skip=1\.\)$`)
	// What does not fit: the newest items that do, and the way to the others.
	fitted := digest(t, file, DigestOptions{Limit: 3, Full: true, MaxChars: 2000}).Text
	match(t, fitted, `Question 4[\s\S]*Question 5[\s\S]*\(Older: skip=2\.\)$`)
	notMatch(t, fitted, `Question 3`)
	// One item longer than the answer keeps its start.
	long := writeTurns(t, 1, 3000)
	match(t, digest(t, long, DigestOptions{Full: true, MaxChars: 1000}).Text,
		`Answer 1: x+…\n\n\(The last item is cut: \d+ more characters; max_chars \(up to 60000\) shows more\.\)$`)
}

func TestFilesItsCommandsChangedAreFoundByTheFilesTimes(t *testing.T) {
	work := t.TempDir()
	base := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	at := func(s int) string { return base.Add(time.Duration(s) * time.Second).Format(time.RFC3339Nano) }
	touch := func(name string, s int) string {
		f := filepath.Join(work, name)
		mustOK(t, os.WriteFile(f, []byte("x"), 0o644))
		tm := base.Add(time.Duration(s) * time.Second)
		mustOK(t, os.Chtimes(f, tm, tm))
		return f
	}
	written := touch("world.py", 11) // changed while the script ran (10 to 12)
	touch("notes.md", 1)             // named in it, changed before it
	edited := touch("edited.py", 21) // changed by a command and by the Edit tool
	touch("later.py", 40)            // named in a command, changed after it
	type m = map[string]any
	bash := func(id, command string, s int) []any {
		return []any{
			m{"type": "assistant", "message": m{"content": []any{m{"type": "tool_use", "id": id, "name": "Bash", "input": m{"command": command}}}}, "timestamp": at(s), "cwd": work},
			m{"type": "user", "message": m{"content": []any{m{"type": "tool_result", "tool_use_id": id, "content": "done"}}}, "timestamp": at(s + 2)},
		}
	}
	lines := []any{m{"type": "user", "message": m{"role": "user", "content": "Change the world"}, "timestamp": at(0), "cwd": work}}
	lines = append(lines, bash("b1", "python - <<'EOF'\nfrom pathlib import Path\np=Path(\"world.py\")\np.write_text(Path('notes.md').read_text())\nEOF", 10)...)
	lines = append(lines, bash("b2", "sed -i s/a/b/ edited.py later.py", 20)...)
	lines = append(lines, m{"type": "assistant", "message": m{"content": []any{m{"type": "tool_use", "id": "e1", "name": "Edit",
		"input": m{"file_path": edited, "old_string": "a", "new_string": "b"}}}}, "timestamp": at(30), "cwd": work})
	dir := filepath.Join(t.TempDir(), "projects", "-work-files")
	mustOK(t, os.MkdirAll(dir, 0o755))
	var out []string
	for _, l := range lines {
		out = append(out, jsonLine(t, l))
	}
	file := filepath.Join(dir, testSessionID+".jsonl")
	mustOK(t, os.WriteFile(file, []byte(strings.Join(out, "\n")+"\n"), 0o644))

	text := digest(t, file, DigestOptions{What: "files"}).Text
	match(t, text, `Changed \(1\):\n\S*\s?\d\d:\d\d `+regexp.QuoteMeta(edited)+
		`\n\nChanged by commands \(1; named in a command and last changed while it ran\):\n\S*\s?\d\d:\d\d `+regexp.QuoteMeta(written)+`\n\nRead \(0\):$`)
	notMatch(t, text, `notes\.md|later\.py`)
}
