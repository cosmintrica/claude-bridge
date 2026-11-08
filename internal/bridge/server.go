// claude-bridge MCP server. Claude Code starts one copy per session (stdio);
// all copies share one SQLite file, so sessions from every Claude account on
// this computer see the same messages, notes and claims. Nothing goes online.
// Protocol: JSON-RPC 2.0, one message per line on stdin/stdout.
package bridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

var protocols = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const heartbeatEvery = 30 * time.Second

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Serve runs the MCP server for one session until its input closes.
func Serve(env Env, in io.Reader, out io.Writer, errOut io.Writer) int {
	store, err := OpenStore(DBPath(env))
	if err != nil {
		fmt.Fprintf(errOut, "claude-bridge could not open its storage: %v\n", err)
		return 1
	}
	b, err := NewBridge(env, int64(os.Getppid()), store, "mcp")
	if err != nil {
		store.Close()
		fmt.Fprintf(errOut, "claude-bridge could not open its storage: %v\n", err)
		return 1
	}
	lines := make(chan string)
	go func() {
		r := bufio.NewReaderSize(in, 1<<20)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				lines <- strings.TrimRight(line, "\r\n")
			}
			if err != nil {
				close(lines)
				return
			}
		}
	}()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	ticker := time.NewTicker(heartbeatEvery)
	defer ticker.Stop()
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	write := func(v any) { enc.Encode(v) }
	stop := func() int {
		b.Close()
		store.Close()
		return 0
	}
	// One loop does everything, so the store is never used from two places at once.
	for {
		select {
		case <-ticker.C:
			if err := b.Heartbeat(); err != nil {
				fmt.Fprintf(errOut, "claude-bridge heartbeat failed: %v\n", err)
			}
		case <-signals:
			return stop()
		case line, ok := <-lines:
			if !ok {
				return stop()
			}
			handleRPC(b, line, write)
		}
	}
}

func handleRPC(b *Bridge, line string, write func(any)) {
	if jsTrim(line) == "" {
		return
	}
	var msg rpcRequest
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		write(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "Parse error"}})
		return
	}
	if len(msg.ID) == 0 || string(msg.ID) == "null" {
		return // a notification: nothing to answer
	}
	defer func() {
		if r := recover(); r != nil {
			write(rpcResponse{JSONRPC: "2.0", ID: msg.ID, Error: &rpcError{-32603, fmt.Sprint(r)}})
		}
	}()
	var result any
	switch msg.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(msg.Params, &p)
		version := protocols[1]
		for _, v := range protocols {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "claude-bridge", "version": Version},
			"instructions":    Instructions,
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{"tools": Tools}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		json.Unmarshal(msg.Params, &p)
		result = b.Call(p.Name, p.Arguments)
	default:
		write(rpcResponse{JSONRPC: "2.0", ID: msg.ID, Error: &rpcError{-32601, "Method not found: " + msg.Method}})
		return
	}
	write(rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: result})
}
