#!/usr/bin/env node
import { createInterface } from "node:readline";

// A deterministic external process boundary, never a provider implementation or LLM call.
if (process.argv.includes("--version")) {
  console.log("codex-compat-fixture 1.0.0");
  process.exit(0);
}
const write = (value) => process.stdout.write(JSON.stringify(value) + "\n");
const notify = (method, params) => write({ jsonrpc: "2.0", method, params });
let threadOrdinal = 0;
let turnOrdinal = 0;
let threadId = "fixture-thread-0";
const input = createInterface({ input: process.stdin, crlfDelay: Infinity });
for await (const line of input) {
  if (!line.trim()) continue;
  let request;
  try { request = JSON.parse(line); } catch { process.stderr.write("Fixture received malformed JSON\n"); process.exitCode = 1; break; }
  if (request.id === undefined) continue;
  const result = (value) => write({ jsonrpc: "2.0", id: request.id, result: value });
  switch (request.method) {
    case "initialize":
      result({ userAgent: "t3-go-compat-fixture/1" });
      break;
    case "thread/start":
      threadId = `fixture-thread-${++threadOrdinal}`;
      result({ thread: { id: threadId } });
      break;
    case "thread/resume":
      threadId = request.params?.threadId ?? threadId;
      result({ thread: { id: threadId } });
      break;
    case "turn/start": {
      const turnId = `fixture-turn-${++turnOrdinal}`;
      result({ turn: { id: turnId } });
      notify("turn/started", { threadId, turn: { id: turnId, status: "inProgress" } });
      notify("item/agentMessage/delta", {
        threadId, turnId, itemId: `fixture-message-${turnOrdinal}`,
        delta: "Deterministic subprocess response: compat-fixture-complete",
      });
      notify("turn/completed", { threadId, turn: { id: turnId, status: "completed" } });
      break;
    }
    case "turn/interrupt":
      result({});
      break;
    default:
      result({});
  }
}
