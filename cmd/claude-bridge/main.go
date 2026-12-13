// claude-bridge: the Claude Code sessions on one computer, from every Claude
// account, and Codex threads see each other, talk, share notes, claim files
// and hand work over.
//
//	claude-bridge serve                 the MCP server Claude Code starts for each session
//	claude-bridge serve --codex         the MCP server Codex starts
//	claude-bridge hook <event>          start | prompt | stop | guard, run by Claude Code; codex, run by Codex
//	claude-bridge setup [--apply]       install or update; "setup remove" takes it out
//	claude-bridge who | claims | notes | note <name> | messages [count] | handoffs | doctor
//	claude-bridge tool <tool> [key=value ...]
//	claude-bridge codex-wake <thread>   a short turn in an idle Codex thread, which a sender starts
//	claude-bridge version
package main

import (
	"fmt"
	"os"

	"github.com/cosmintrica/claude-bridge/internal/bridge"
)

func main() {
	args := os.Args[1:]
	env := bridge.OSEnv()
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		if len(args) > 1 && args[1] == "--codex" {
			os.Exit(bridge.ServeCodex(env, os.Stdin, os.Stdout, os.Stderr))
		}
		os.Exit(bridge.Serve(env, os.Stdin, os.Stdout, os.Stderr))
	case "hook":
		mode := ""
		if len(args) > 1 {
			mode = args[1]
		}
		os.Exit(bridge.RunHook(mode, env, os.Stdin, os.Stdout, os.Stderr))
	case "setup":
		os.Exit(bridge.Setup(args[1:], env, os.Stdout))
	case "codex-wake":
		os.Exit(bridge.RunCodexWake(env, args[1:]))
	case "version", "--version", "-v":
		fmt.Println("claude-bridge " + bridge.Version)
	case "help", "--help", "-h":
		fmt.Println(bridge.Usage)
	default:
		os.Exit(bridge.RunCLI(args, env, os.Stdout))
	}
}
