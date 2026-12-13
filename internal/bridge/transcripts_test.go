// Reading another session's conversation: what it was asked and answered, its
// commands and tests, its files, screenshots and messages, with secrets masked
// (test/transcripts.test.js).
package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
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

func TestMaskingCatchesMoreKindsOfSecretsAndStillLeavesOrdinaryText(t *testing.T) {
	keyName := "RSA " + "PRIVATE KEY"
	basic := "dXNl" + "cjpw" + "YXNz"
	for _, c := range []struct{ in, want string }{
		{"key " + "sk" + "_live_" + abc, "key [key hidden]"},
		{"sk" + "_" + abc + "0123456789", "[key hidden]"},
		{"whsec" + "_" + abc, "[token hidden]"},
		{"postgres://app:" + fakePassword + "@db.local/x", "postgres://app:[hidden]@db.local/x"},
		{"Authorization: Basic " + basic, "Authorization: Basic [hidden]"},
		{"curl -s -u admin:" + fakePassword + " https://x.test", "curl -s -u admin:[hidden] https://x.test"},
		{"mysql --" + passwordWord + " " + fakePassword + " db", "mysql --" + passwordWord + " [hidden] db"},
		{"STRIPE_SECRET" + "_KEY=" + abc, "STRIPE_SECRET_KEY=[hidden]"},
		{`{\"` + passwordWord + `\":\"` + fakePassword + `\"}`, `{\"` + passwordWord + `\":\"[hidden]\"}`},
		{"-----BEGIN " + keyName + "-----\nMIIEabc\ndef", "[private key hidden]"},
	} {
		eq(t, Mask(c.in), c.want, c.in)
	}
	for _, plain := range []string{"Basic understanding of tokens: 3", "token_count: 12", "https://example.com/path@v2",
		"git push -u origin main", "the " + passwordWord + " field is empty", "sk_live is a prefix"} {
		eq(t, Mask(plain), plain)
	}
}

func TestMaskingCatchesCookiesQuotedPasswordsCommandLinesAndWebhooks(t *testing.T) {
	pw := "Hunter2" + "Pass"
	quoted := "correct " + "horse battery"
	sid := "9f8e7d6c" + "5b4a3928" + "1706f5e4"
	aws := "wJalrXUtnFEMI/K7MDENG/" + "bPxRfiCYEXAMPLEKEY"
	slack := "https://hooks.slack.com/services/" + "T0000/B0000/" + "XXXXXXXXXXXX"
	keyName := "PRIVATE " + "KEY"
	for _, c := range []struct{ in, want string }{
		{"Set-Cookie: sid=" + sid + "; Path=/", "Set-Cookie: [hidden]"},
		{"curl -H 'Cookie: sessionid=" + sid + "' https://x.test", "curl -H 'Cookie: [hidden]' https://x.test"},
		{"postgres://admin:ab/cd+" + pw + "@host/app", "postgres://admin:[hidden]@host/app"},
		{"mongodb+srv://admin:p@ss" + pw + "@cluster.test/db", "mongodb+srv://admin:[hidden]@cluster.test/db"},
		{passwordWord + `: "` + quoted + `"`, passwordWord + `: "[hidden]"`},
		{`{"client_` + `secret": "` + quoted + `"}`, `{"client_secret": "[hidden]"}`},
		{"client_" + "secret = '" + quoted + "'", "client_secret = '[hidden]'"},
		{passwordWord + ` := "` + pw + `"`, passwordWord + ` := "[hidden]"`},
		{passwordWord + "=Ab1!", passwordWord + "=[hidden]"},
		{"x-api-" + "key: 12345", "x-api-key: [hidden]"},
		{"Authorization: Bearer " + "abc123" + "xyz", "Authorization: Bearer [hidden]"},
		{"Authorization: token " + "ghp_" + "short", "Authorization: token [hidden]"},
		{`"Authorization": "Bearer ` + "abc123" + `xyz"`, `"Authorization": "Bearer [hidden]"`},
		{"Authorization: " + "abcdef" + "1234567890", "Authorization: [hidden]"},
		{"Authorization: Bearer " + "eyJ" + "hbGciOiJIUzI1" + ".eyJzdWIiOiIx" + ".SflKxwRJSMeK", "Authorization: Bearer [token hidden]"},
		{"mysql -u root -p" + pw + " shop", "mysql -u root -p[hidden] shop"},
		{"sshpass -p '" + pw + "' ssh me@host", "sshpass -p '[hidden]' ssh me@host"},
		{"aws configure set aws_secret_" + "access_key " + aws, "aws configure set aws_secret_access_key [hidden]"},
		{"curl -X POST " + slack, "curl -X POST [webhook hidden]"},
		{"PIN: " + "4821", "PIN: [hidden]"},
		{`"private_` + `key": "-----BEGIN ` + keyName + `-----\nMIIE\n-----END ` + keyName + `-----\n"`, `"private_key": "[hidden]"`},
	} {
		eq(t, Mask(c.in), c.want, c.in)
	}
	for _, plain := range []string{"redis://localhost:6379/0", "git show 3f2a1b9c4d5e6f708192a3b4c5d6e7f8091a2b3c",
		"id aaaaaaaa-1111-4222-8333-444444444444", "mkdir -p src/components", "mysql -h db -P 3306 -u app -p",
		"the cookie banner", "tokens: 1234", "pin: the map", "Authorization: Bearer [hidden]",
		// Code and prose seen in real conversations: names like token, short values.
		"let token = null;", "fn frame_posted(token: u64) -> bool", "'privateAccount': False, 'secret': False",
		`{"pagingToken":null,"items":[]}`, "Fixed the login (cookie: the consent banner)"} {
		eq(t, Mask(plain), plain)
	}
}

// The listing reads the end of a conversation; a last line longer than that
// look (a big tool result) left the conversation without its folder.
func TestAConversationEndingInOneHugeLineKeepsItsFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "projects", "-work-big")
	mustOK(t, os.MkdirAll(dir, 0o755))
	type m = map[string]any
	at := time.Now().UTC().Format(time.RFC3339)
	lines := []string{
		jsonLine(t, m{"type": "user", "message": m{"role": "user", "content": "Read the big log"}, "timestamp": at, "cwd": "/work/big", "gitBranch": "main"}),
		jsonLine(t, m{"type": "user", "message": m{"role": "user", "content": []any{m{"type": "tool_result", "tool_use_id": "x", "content": strings.Repeat("log line\n", 40_000)}}}, "timestamp": at}),
	}
	file := filepath.Join(dir, testSessionID+".jsonl")
	mustOK(t, os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644))
	q := quickInfo(file)
	eq(t, []string{q.Cwd, q.Branch}, []string{"/work/big", "main"})
}

func writeLinesFile(t *testing.T, lines []any) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "projects", "-work-pages")
	mustOK(t, os.MkdirAll(dir, 0o755))
	var out []string
	for _, l := range lines {
		out = append(out, jsonLine(t, l))
	}
	file := filepath.Join(dir, testSessionID+".jsonl")
	mustOK(t, os.WriteFile(file, []byte(strings.Join(out, "\n")+"\n"), 0o644))
	return file
}

func TestASearchNeverShowsASecretThatItsWindowCutsFromItsName(t *testing.T) {
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	type m = map[string]any
	// The window starts 120 characters before the words found: here, right where the value starts.
	text := "config " + passwordWord + "=" + fakePassword + " " + strings.Repeat("x", 105) + " NEEDLE here"
	file := writeLinesFile(t, []any{
		m{"type": "user", "message": m{"role": "user", "content": "Check the config"}, "timestamp": at},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "text", "text": text}}}, "timestamp": at},
	})
	found := digest(t, file, DigestOptions{Query: "needle", Limit: 5}).Text
	match(t, found, `NEEDLE here`)
	notMatch(t, found, fakePassword)
	notMatch(t, digest(t, file, DigestOptions{Query: fakePassword[:7], Limit: 5}).Text, fakePassword)
}

func TestTextClaudeCodeAddsIsNotTheUsersAndSubAgentsAndPeersKeepTheirNames(t *testing.T) {
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	type m = map[string]any
	file := writeLinesFile(t, []any{
		m{"type": "user", "message": m{"role": "user", "content": "Real question"}, "timestamp": at},
		m{"type": "user", "isMeta": true, "message": m{"role": "user", "content": []any{m{"type": "text", "text": "[Image: original 2580x1140, displayed at 2576x1138.]"}}}, "timestamp": at},
		m{"type": "user", "isMeta": true, "message": m{"role": "user", "content": "<local-command-caveat>Caveat: not the user</local-command-caveat>"}, "timestamp": at},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "text", "text": "First answer"}}}, "timestamp": at},
		m{"type": "user", "isMeta": true, "message": m{"role": "user", "content": "Another Claude session sent a message:\n<cross-session-message from=\"local_abc\" name=\"Peer work\">\nHello there\n</cross-session-message>"}, "timestamp": at},
		m{"type": "user", "isMeta": true, "message": m{"role": "user", "content": "Another Claude session sent a message:\n<agent-message from=\"a123\">\n[Subagent hand-back] Words about authority. The report follows:\n  Found 3 bugs.\n</agent-message>"}, "timestamp": at},
		m{"type": "user", "isCompactSummary": true, "isVisibleInTranscriptOnly": true, "message": m{"role": "user", "content": "This session is being continued from a previous conversation. SUMMARYTEXT"}, "timestamp": at},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "text", "text": "Done."}}}, "timestamp": at},
		m{"type": "attachment", "attachment": m{"type": "queued_command", "prompt": "<agent-message from=\"a9\">\n[Subagent hand-back] Words. The report follows:\n  Queued report.\n</agent-message>"}, "timestamp": at},
		m{"type": "user", "message": m{"role": "user", "content": "<task-notification>\n<task-id>abc123</task-id>\n<tool-use-id>toolu_9</tool-use-id>\n<output-file>C:/x/y.output</output-file>\n<status>completed</status>\n<summary>Agent \"Review\" finished</summary>\n<result>All good.</result>\n</task-notification>"}, "timestamp": at},
	})
	view := digest(t, file, DigestOptions{}).Text
	match(t, view, `Notice: A sub-agent reported back: Queued report\.`)
	match(t, view, `Notice: Agent "Review" finished: All good\.`)
	notMatch(t, view, `toolu_9|y\.output|abc123`)
	match(t, view, `User: Real question\n[^\n]*Claude: First answer`)
	match(t, view, `Message from session "Peer work": Hello there`)
	match(t, view, `Notice: A sub-agent reported back: Found 3 bugs\.`)
	match(t, view, `Notice: The conversation was compacted here`)
	notMatch(t, view, `Image: original|Caveat|SUMMARYTEXT|authority`)
	match(t, digest(t, file, DigestOptions{What: "messages"}).Text, `Message from session "Peer work": Hello there`)
}

func TestFullShowsACommandsWholeOutput(t *testing.T) {
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	type m = map[string]any
	var out []string
	for i := 1; i <= 20; i++ {
		out = append(out, fmt.Sprintf("line %d", i))
	}
	file := writeLinesFile(t, []any{
		m{"type": "user", "message": m{"role": "user", "content": "Build it"}, "timestamp": at},
		m{"type": "assistant", "message": m{"content": []any{m{"type": "tool_use", "id": "b1", "name": "Bash", "input": m{"command": "make"}}}}, "timestamp": at},
		m{"type": "user", "message": m{"content": []any{m{"type": "tool_result", "tool_use_id": "b1", "content": strings.Join(out, "\n")}}}, "timestamp": at},
	})
	short := digest(t, file, DigestOptions{What: "commands"}).Text
	match(t, short, `line 20`)
	notMatch(t, short, `line 1\n`)
	match(t, digest(t, file, DigestOptions{What: "commands", Full: true}).Text, `\$ make\n\s+line 1\n[\s\S]*line 20`)
}

func TestABareIDNeverPicksARunningSessionAndAHugeSkipIsSafe(t *testing.T) {
	config := t.TempDir()
	writeConversation(t, config)
	mustOK(t, os.MkdirAll(filepath.Join(config, "sessions"), 0o755))
	pid := os.Getpid()
	data, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": testSessionID, "name": "Running work", "cwd": "/work/forum"})
	mustOK(t, os.WriteFile(filepath.Join(config, "sessions", fmt.Sprintf("%d.json", pid)), data, 0o644))
	s := openTest(t, tempDB(t))
	defer s.Close()
	b := &Bridge{env: Env{"CLAUDE_CONFIG_DIR": config}, Store: s, via: "mcp"}
	if ref, err := b.conversationFor("Running work"); err != nil || !strings.HasSuffix(ref.file, testSessionID+".jsonl") {
		t.Fatalf("the running session by its name: %v %v", ref, err)
	}
	if ref, err := b.conversationFor("[deadbeef]"); err == nil {
		t.Fatalf("a bare unknown [id] found %s", ref.file)
	}
	for _, skip := range []any{1e30, float64(1 << 62), "9223372036854775807"} {
		r := b.Call("read_session", map[string]any{"session": "Running work", "skip": skip})
		match(t, r.Content[0]["text"].(string), `Nothing of that kind in the part read`)
	}
	for v, want := range map[any]bool{true: true, "true": true, "1": true, 1.0: true, false: false, "false": false, "": false, nil: false} {
		eq(t, boolArg(v), want, fmt.Sprint(v))
	}
}

// linkDir makes link point to the folder target: a symbolic link or, on
// Windows without the right to make one, a junction.
func linkDir(t *testing.T, link, target string) {
	t.Helper()
	if os.Symlink(target, link) == nil {
		return
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
		if err == nil {
			return
		}
		t.Logf("mklink: %s", out)
	}
	t.Skip("this computer makes no folder links")
}

func TestAMovedProjectsConversationsAreFoundOnceAndTheNewestCopyIsRead(t *testing.T) {
	config := t.TempDir()
	env := Env{"CLAUDE_CONFIG_DIR": config, "CODEX_HOME": t.TempDir()}
	root := filepath.Join(config, "projects")
	moved := filepath.Join(t.TempDir(), "on-another-drive")
	mustOK(t, os.MkdirAll(moved, 0o755))
	mustOK(t, os.MkdirAll(root, 0o755))
	linkDir(t, filepath.Join(root, "C--work-app"), moved) // the project's folder moved, a link left in its place
	linkDir(t, filepath.Join(root, "F--app"), moved)      // and a second link to it
	line := func(text string) string {
		data, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}, "timestamp": "2026-12-13T08:00:00Z", "cwd": "/work/app"})
		return string(data) + "\n"
	}
	linked := "aaaaaaaa-1111-2222-3333-444444444444"
	mustOK(t, os.WriteFile(filepath.Join(moved, linked+".jsonl"), []byte(line("In the moved folder")), 0o644))
	copied := "bbbbbbbb-1111-2222-3333-444444444444"
	for i, dir := range []string{"C--old-place", "F--new-place"} {
		file := filepath.Join(root, dir, copied+".jsonl")
		mustOK(t, os.MkdirAll(filepath.Dir(file), 0o755))
		mustOK(t, os.WriteFile(file, []byte(line("Before the move")+strings.Repeat(line("After the move"), i)), 0o644))
		when := time.Now().Add(time.Duration(i-2) * time.Hour)
		mustOK(t, os.Chtimes(file, when, when))
	}

	var ids []string
	for _, c := range ListConversations(env, 60) {
		ids = append(ids, c.SessionID[:8])
	}
	sort.Strings(ids)
	eq(t, ids, []string{"aaaaaaaa", "bbbbbbbb"}, "each conversation once, the one behind the links too")
	eq(t, filepath.Base(filepath.Dir(FindConversationFile(copied, env))), "F--new-place", "of two copies, the newest")
	eq(t, FindConversationFile(linked, env) != "", true, "found through a link")

	s := openTest(t, tempDB(t))
	defer s.Close()
	b := &Bridge{env: env, Store: s, via: "mcp"}
	for id, want := range map[string]string{"aaaaaaaa": "In the moved folder", "bbbbbbbb": "After the move"} {
		r := b.Call("read_session", map[string]any{"session": id})
		eq(t, r.IsError, false, id)
		match(t, r.Content[0]["text"].(string), regexp.QuoteMeta(want))
	}
}

// Newer Claude Code keeps each sub-agent's work in its own file beside the
// conversation; the files view counts it, with the sub-agent's task in brackets.
func TestTheFilesViewCountsTheWorkOfClaudesSubAgents(t *testing.T) {
	file := writeConversation(t, t.TempDir())
	dir := filepath.Join(strings.TrimSuffix(file, ".jsonl"), "subagents")
	mustOK(t, os.MkdirAll(dir, 0o755))
	at := time.Now().Add(-5 * time.Second).UTC().Format(time.RFC3339)
	type m = map[string]any
	lines := []string{
		jsonLine(t, m{"type": "user", "isSidechain": true, "agentId": "a1b2c3", "message": m{"role": "user", "content": "Fix the styles"}, "timestamp": at, "cwd": "/work/forum"}),
		jsonLine(t, m{"type": "assistant", "isSidechain": true, "agentId": "a1b2c3", "message": m{"content": []any{
			m{"type": "tool_use", "id": "s1", "name": "Write", "input": m{"file_path": "/work/forum/src/style.css", "content": "x"}}}}, "timestamp": at}),
	}
	mustOK(t, os.WriteFile(filepath.Join(dir, "agent-a1b2c3.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644))
	mustOK(t, os.WriteFile(filepath.Join(dir, "agent-a1b2c3.meta.json"), []byte(`{"agentType":"general-purpose","description":"Fix the styles"}`), 0o644))
	text := digest(t, file, DigestOptions{What: "files"}).Text
	match(t, text, `With the work of its 1 sub-agent \(names in brackets\)\.`)
	match(t, text, `Changed \(2\):\n(\d\d-\d\d )?\d\d:\d\d /work/forum/src/style\.css \[sub-agent Fix the styles\]\n(\d\d-\d\d )?\d\d:\d\d /work/forum/src/posts\.js\n`)
}

// read_session reads at most readWindow of a conversation's end, whatever it looks for.
func TestScreenshotsOlderThanTheReadWindowAreNotRead(t *testing.T) {
	file := writeConversation(t, t.TempDir())
	type m = map[string]any
	var later []string
	for range 40 { // later work, after the screenshot
		later = append(later, jsonLine(t, m{"type": "assistant", "message": m{"content": []any{m{"type": "text", "text": strings.Repeat("later work ", 20)}}},
			"timestamp": time.Now().UTC().Format(time.RFC3339)}))
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	mustOK(t, err)
	_, err = f.WriteString(strings.Join(later, "\n") + "\n")
	f.Close()
	mustOK(t, err)
	defer func(was int64) { readWindow = was }(readWindow)
	readWindow = 4096
	r := digest(t, file, DigestOptions{What: "images"})
	eq(t, len(r.Images), 0)
	match(t, r.Text, `No screenshots in the part read\.`)
	readWindow = mb
	eq(t, len(digest(t, file, DigestOptions{What: "images"}).Images), 1, "a window that reaches it")
}
