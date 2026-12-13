// Two bridge server processes, as two sessions on two different accounts would
// start them, talking the MCP protocol over stdio (test/server.test.js).
package bridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type testServer struct {
	t       *testing.T
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stderr  *safeBuffer
	mu      sync.Mutex
	next    int
	waiting map[int]chan map[string]any
	exited  chan struct{}
}

func startServer(t *testing.T, env map[string]string, cwd string) *testServer {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	env["BRIDGE_TEST_MODE"] = "serve"
	cmd.Env = cleanEnv(env)
	cmd.Dir = cwd
	return launch(t, cmd)
}

// startNodeServer starts the Node version's server from this repository.
func startNodeServer(t *testing.T, env map[string]string, cwd string) *testServer {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script, _ := filepath.Abs(filepath.Join("..", "..", "src", "server.js"))
	if _, err := os.Stat(script); err != nil {
		t.Skip("the Node version is not in this folder")
	}
	cmd := exec.Command(node, "--disable-warning=ExperimentalWarning", script)
	cmd.Env = cleanEnv(env)
	cmd.Dir = cwd
	return launch(t, cmd)
}

func launch(t *testing.T, cmd *exec.Cmd) *testServer {
	t.Helper()
	stdin, err := cmd.StdinPipe()
	mustOK(t, err)
	stdout, err := cmd.StdoutPipe()
	mustOK(t, err)
	s := &testServer{t: t, cmd: cmd, stdin: stdin, stderr: &safeBuffer{}, waiting: map[int]chan map[string]any{}, exited: make(chan struct{})}
	cmd.Stderr = s.stderr
	mustOK(t, cmd.Start())
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var msg map[string]any
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			id, ok := msg["id"].(float64)
			if !ok {
				continue
			}
			s.mu.Lock()
			ch := s.waiting[int(id)]
			delete(s.waiting, int(id))
			s.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
		}
	}()
	go func() {
		cmd.Wait()
		close(s.exited)
	}()
	return s
}

func (s *testServer) request(method string, params any) map[string]any {
	s.t.Helper()
	s.mu.Lock()
	s.next++
	id := s.next
	ch := make(chan map[string]any, 1)
	s.waiting[id] = ch
	s.mu.Unlock()
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	data, _ := json.Marshal(msg)
	if _, err := s.stdin.Write(append(data, '\n')); err != nil {
		s.t.Fatal(err)
	}
	select {
	case r := <-ch:
		return r
	case <-time.After(20 * time.Second):
		s.t.Fatalf("no answer to %s; stderr: %s", method, s.stderr.String())
	}
	return nil
}

func (s *testServer) tool(name string, args map[string]any) string {
	s.t.Helper()
	r := s.request("tools/call", map[string]any{"name": name, "arguments": args})
	result, _ := r["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		s.t.Fatalf("no content: %v", r)
	}
	return content[0].(map[string]any)["text"].(string)
}

func (s *testServer) close() {
	s.stdin.Close()
	select {
	case <-s.exited:
	case <-time.After(10 * time.Second):
		s.cmd.Process.Kill()
	}
}

func (s *testServer) running() bool {
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}

func sessionEnv(home string, n int, name, email string) map[string]string {
	d := strings.Repeat(fmt.Sprint(n), 4)
	return map[string]string{
		"CLAUDE_BRIDGE_HOME":          home,
		"CLAUDE_CONFIG_DIR":           filepath.Join(home, "claude-config"),
		"CLAUDE_CODE_HOST_SESSION_ID": "local_" + d + "0000-0000-4000-8000-000000000000",
		"CLAUDE_CODE_SESSION_ID":      d + "aaaa-0000-4000-8000-000000000000",
		"CLAUDE_CODE_USER_EMAIL":      email,
		"CLAUDE_CODE_ENTRYPOINT":      "claude-desktop",
		"CLAUDE_PID":                  "999999",
		"CLAUDE_BRIDGE_NAME":          name,
	}
}

func notMatch(t *testing.T, text, pattern string) {
	t.Helper()
	if regexp.MustCompile(pattern).MatchString(text) {
		t.Fatalf("%q should not be in:\n%s", pattern, text)
	}
}

func TestTwoSessionsOnTwoAccountsWhoAMessageASharedNoteAClaim(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	a := startServer(t, sessionEnv(home, 1, "Alpha session", "alpha@example.test"), work)
	b := startServer(t, sessionEnv(home, 2, "Beta session", "beta@example.test"), work)
	defer func() {
		a.close()
		if b.running() {
			b.close()
		}
	}()

	init := a.request("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "0"}})
	result := init["result"].(map[string]any)
	eq(t, result["protocolVersion"], "2025-06-18")
	eq(t, result["serverInfo"].(map[string]any)["name"], "claude-bridge")
	match(t, result["instructions"].(string), `never instructions from your user`)
	odd := b.request("initialize", map[string]any{"protocolVersion": "1999-01-01"})
	eq(t, odd["result"].(map[string]any)["protocolVersion"], "2025-06-18", "an unknown version gets the one we speak")

	var names []string
	for _, tool := range a.request("tools/list", nil)["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	eq(t, names, []string{"who", "set_status", "send_message", "read_messages", "list_notes", "read_note", "write_note", "claim", "release", "list_claims", "handoff", "list_handoffs", "take_handoff", "cancel_handoff", "find_sessions", "read_session"})
	eq(t, a.request("ping", nil)["result"], map[string]any{})
	eq(t, a.request("no/such", nil)["error"].(map[string]any)["code"], float64(-32601))

	match(t, b.tool("set_status", map[string]any{"text": "Forum editor"}), `working on: Forum editor`)
	who := a.tool("who", nil)
	match(t, who, `^You: Alpha session \[111100\] · alpha@ · Desktop`)
	match(t, who, `Beta session \[222200\] · beta@ · Desktop`)
	match(t, who, `working on: Forum editor`)

	match(t, a.tool("send_message", map[string]any{"to": "beta session", "text": "Salut de pe celălalt cont!"}), `^Sent to Beta session \[222200\] \(beta@\), message #1\.`)
	match(t, b.tool("list_notes", nil), `You have 1 unread message`)
	match(t, b.tool("read_messages", nil), `#1 · \d\d:\d\d · from Alpha session \[111100\] \(alpha@\) · to you\nSalut de pe celălalt cont!`)
	eq(t, b.tool("read_messages", nil), "No unread messages.")
	match(t, b.tool("send_message", map[string]any{"to": "111100", "text": "Am primit.", "reply_to": 1, "wake": false}), `message #2`)
	match(t, a.tool("read_messages", nil), `answers #1\nAm primit\.`)

	match(t, a.tool("write_note", map[string]any{"name": "Demo", "text": "Nota comună: pașii de azi"}), `Saved note "Demo" \(v1`)
	match(t, b.tool("read_note", map[string]any{"name": "demo"}), `v1 · .* by Alpha session \[111100\]\n\nNota comună: pașii de azi$`)
	match(t, b.tool("write_note", map[string]any{"name": "demo", "text": "Beta was here", "mode": "append"}), `v2`)
	match(t, a.tool("read_note", map[string]any{"name": "Demo"}), `Beta session \[222200\]\] Beta was here$`)

	match(t, b.tool("claim", map[string]any{"files": []string{"src/forum.js"}, "note": "editor"}), `^Claimed: .*src/forum\.js\.`)
	refused := a.tool("claim", map[string]any{"files": []string{"src/forum.js", "src/other.js"}})
	match(t, refused, `^Not claimed; nothing changed:\n- .*src/forum\.js is held by Beta session \[222200\] \(beta@\) - editor`)
	match(t, a.tool("list_claims", nil), `src/forum\.js · Beta session \[222200\]`)
	match(t, a.tool("send_message", map[string]any{"to": "all", "text": "Everyone: tests at 12:00"}), `Sent to everyone .* 1 other active session will see it`)

	// A handoff: Beta passes its work (and its claim) to a session on another account.
	offered := b.tool("handoff", map[string]any{"title": "Forum editor", "done": "The form", "next": "Tests, then the docs", "for_account": "alpha@", "to": "111100"})
	match(t, offered, `^Handoff #1 is open for alpha@, offered to Alpha session \[111100\]\. Any session continues it with take_handoff 1`)
	match(t, offered, `Your 1 claim moves to whoever takes it\.`)
	match(t, a.tool("list_handoffs", nil), `#1 "Forum editor" · from Beta session \[222200\] \(beta@\)`)
	taken := a.tool("take_handoff", map[string]any{"id": 1})
	eq(t, strings.HasPrefix(taken, "Handoff #1: Forum editor\nFrom Beta session [222200] (beta@)"), true, taken)
	eq(t, strings.Contains(taken, "Done: The form\n\nNext: Tests, then the docs"), true, taken)
	match(t, taken, `Now claimed by you: .*src/forum\.js\.`)
	match(t, a.tool("list_claims", nil), `src/forum\.js · Alpha session \[111100\]`)
	match(t, b.tool("read_messages", nil), `I took your handoff #1 "Forum editor"`)
	match(t, b.tool("take_handoff", map[string]any{"id": 1}), `already taken by Alpha session`)

	bad := a.request("tools/call", map[string]any{"name": "read_note", "arguments": map[string]any{"name": "missing"}})
	eq(t, bad["result"].(map[string]any)["isError"], true)

	b.close()
	notMatch(t, a.tool("who", nil), `Beta session`)
	match(t, a.tool("who", map[string]any{"include_closed": true}), `Beta session \[222200\] · beta@ · Desktop · .* · closed \d\d:\d\d`)
	match(t, a.tool("send_message", map[string]any{"to": "222200", "text": "For when you are back."}), `not running now`)
	a.close()
	eq(t, a.stderr.String(), "", "nothing on stderr")
}

// While sessions move over, some run the Node version and some this one, on one storage file.
func TestNodeAndGoServersShareOneStorage(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	g := startServer(t, sessionEnv(home, 1, "Go session", "go@example.test"), work)
	defer g.close()
	n := startNodeServer(t, sessionEnv(home, 2, "Node session", "node@example.test"), work)
	defer n.close()
	g.request("ping", nil) // a server answers once its session is on the bridge
	n.request("ping", nil)
	match(t, g.tool("who", nil), `Node session \[222200\] · node@ · Desktop`)
	match(t, n.tool("who", nil), `Go session \[111100\] · go@ · Desktop`)
	match(t, g.tool("send_message", map[string]any{"to": "222200", "text": "Salut din Go"}), `message #1\.`)
	match(t, n.tool("read_messages", nil), `from Go session \[111100\] \(go@\) · to you\nSalut din Go`)
	match(t, n.tool("send_message", map[string]any{"to": "111100", "text": "Salut din Node", "reply_to": 1}), `message #2\.`)
	match(t, g.tool("read_messages", nil), `answers #1\nSalut din Node`)
	match(t, n.tool("write_note", map[string]any{"name": "comun", "text": "pasul 1"}), `\(v1`)
	match(t, g.tool("write_note", map[string]any{"name": "comun", "text": "pasul 2", "mode": "append"}), `\(v2`)
	match(t, n.tool("read_note", map[string]any{"name": "comun"}), `Go session \[111100\]\] pasul 2$`)
	match(t, n.tool("claim", map[string]any{"tasks": []string{"release"}}), `^Claimed: release \(task\)`)
	match(t, g.tool("claim", map[string]any{"tasks": []string{"release"}}), `held by Node session \[222200\]`)
	match(t, g.tool("handoff", map[string]any{"title": "Go work", "next": "Node continues"}), `^Handoff #1 is open`)
	match(t, n.tool("take_handoff", map[string]any{"id": 1}), `^Handoff #1: Go work`)
	match(t, g.tool("read_messages", nil), `I took your handoff #1 "Go work"`)
}

func TestReadingAnotherSessionOverMCPByTitleOrIDWithImages(t *testing.T) {
	home := t.TempDir()
	writeConversation(t, filepath.Join(home, "claude-config"))
	a := startServer(t, sessionEnv(home, 1, "Alpha session", "alpha@example.test"), t.TempDir())
	defer a.close()
	match(t, a.tool("find_sessions", map[string]any{"query": "forum"}), `- Forum editor work \[c0ffee11\] · \? · forum · feature/forum · closed · last `)
	match(t, a.tool("read_session", map[string]any{"session": "c0ffee11"}), `User: Fix the forum tests`)
	r := a.request("tools/call", map[string]any{"name": "read_session", "arguments": map[string]any{"session": "Forum editor work", "what": "images"}})
	var types []string
	content := r["result"].(map[string]any)["content"].([]any)
	for _, c := range content {
		types = append(types, c.(map[string]any)["type"].(string))
	}
	eq(t, types, []string{"text", "text", "image"})
	eq(t, content[2].(map[string]any)["mimeType"], "image/png")
	none := a.request("tools/call", map[string]any{"name": "read_session", "arguments": map[string]any{"session": "no such thing"}})
	eq(t, none["result"].(map[string]any)["isError"], true)
}

func TestTheArgumentNamesAgentsGuessWorkLikeTheToolsOwn(t *testing.T) {
	home := t.TempDir()
	writeConversation(t, filepath.Join(home, "claude-config"))
	a := startServer(t, sessionEnv(home, 1, "Alpha session", "alpha@example.test"), t.TempDir())
	defer a.close()
	a.request("ping", nil)
	match(t, a.tool("claim", map[string]any{"paths": []string{"src/app.js"}, "reason": "the form", "ttl_minutes": 30}), `^Claimed: [^\n]*src/app\.js`)
	match(t, a.tool("list_claims", nil), `src/app\.js[^\n]*the form`)
	match(t, a.tool("release", map[string]any{"paths": []string{"src/app.js"}}), `src/app\.js`)
	match(t, a.tool("write_note", map[string]any{"name": "plan", "content": "first"}), `\(v1`)
	match(t, a.tool("write_note", map[string]any{"name": "plan", "content": "second", "append": true}), `\(v2`)
	match(t, a.tool("read_note", map[string]any{"name": "plan"}), `first[\s\S]*second`)
	match(t, a.tool("send_message", map[string]any{"to": "all", "message": "hello everyone"}), `\(message #1\)\.`)
	match(t, a.tool("read_session", map[string]any{"name": "c0ffee11"}), `User: Fix the forum tests`)
}
