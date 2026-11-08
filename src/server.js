#!/usr/bin/env node
// claude-bridge MCP server. Claude Code starts one copy per session (stdio);
// all copies share one SQLite file, so sessions from every Claude account on
// this computer see the same messages, notes and claims. Nothing goes online.
// Protocol: JSON-RPC 2.0, one message per line on stdin/stdout.
import readline from 'node:readline';
import { INSTRUCTIONS, TOOLS, VERSION, createBridge } from './bridge.js';

const PROTOCOLS = ['2025-11-25', '2025-06-18', '2025-03-26', '2024-11-05'];
const HEARTBEAT_MS = 30_000;

let bridge;
try {
  bridge = createBridge();
} catch (e) {
  process.stderr.write(`claude-bridge could not open its storage: ${e.message}\n`);
  process.exit(1);
}

const timer = setInterval(() => {
  try {
    bridge.heartbeat();
  } catch (e) {
    process.stderr.write(`claude-bridge heartbeat failed: ${e.message}\n`);
  }
}, HEARTBEAT_MS);
timer.unref();

const write = (msg) => process.stdout.write(`${JSON.stringify(msg)}\n`);
const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });

rl.on('line', async (line) => {
  if (!line.trim()) return;
  let msg;
  try {
    msg = JSON.parse(line);
  } catch {
    write({ jsonrpc: '2.0', id: null, error: { code: -32700, message: 'Parse error' } });
    return;
  }
  const { id, method, params } = msg;
  if (id === undefined || id === null) return; // a notification: nothing to answer
  try {
    let result;
    if (method === 'initialize') {
      const asked = params?.protocolVersion;
      result = {
        protocolVersion: PROTOCOLS.includes(asked) ? asked : PROTOCOLS[1],
        capabilities: { tools: { listChanged: false } },
        serverInfo: { name: 'claude-bridge', version: VERSION },
        instructions: INSTRUCTIONS,
      };
    } else if (method === 'ping') result = {};
    else if (method === 'tools/list') result = { tools: TOOLS };
    else if (method === 'tools/call') result = await bridge.call(params?.name, params?.arguments);
    else {
      write({ jsonrpc: '2.0', id, error: { code: -32601, message: `Method not found: ${method}` } });
      return;
    }
    write({ jsonrpc: '2.0', id, result });
  } catch (e) {
    write({ jsonrpc: '2.0', id, error: { code: -32603, message: String(e?.message || e) } });
  }
});

const stop = () => {
  try {
    bridge.close();
  } catch {}
  process.exit(0);
};
rl.on('close', stop);
process.on('SIGTERM', stop);
process.on('SIGINT', stop);
