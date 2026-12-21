import { createRequire } from "node:module";
import path from "node:path";
import readline from "node:readline";
import { pathToFileURL } from "node:url";

const send = (msg) => {
  process.stdout.write(`${JSON.stringify(msg)}\n`);
};

const extractToolName = (toolCall) => {
  if (!toolCall || typeof toolCall !== "object") return "tool";
  for (const key of ["name", "toolName", "kind", "type"]) {
    if (typeof toolCall[key] === "string" && toolCall[key]) return toolCall[key];
  }
  const firstKey = Object.keys(toolCall).find((k) => k.endsWith("ToolCall"));
  return firstKey ? firstKey.replace(/ToolCall$/, "") : "tool";
};

const extractToolResult = (toolCall) => {
  if (!toolCall || typeof toolCall !== "object") return undefined;
  if (toolCall.result !== undefined) return toolCall.result;
  if (toolCall.output !== undefined) return toolCall.output;
  const nestedKey = Object.keys(toolCall).find((k) => k.endsWith("ToolCall"));
  if (nestedKey && toolCall[nestedKey] && typeof toolCall[nestedKey] === "object") {
    return toolCall[nestedKey].result ?? toolCall[nestedKey].output;
  }
  return undefined;
};

const loadCursorSdk = async () => {
  const explicit = process.env.CURSOR_SDK_PATH?.trim();
  if (explicit) {
    const entry = explicit.endsWith(".js") || explicit.endsWith(".mjs")
      ? explicit
      : path.join(explicit, "dist", "esm", "index.js");
    return import(pathToFileURL(entry).href);
  }
  const require = createRequire(import.meta.url);
  const resolved = require.resolve("@cursor/sdk");
  return import(pathToFileURL(resolved).href);
};

let activeRun = null;
let activeAgent = null;
let cancelled = false;

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });

const handleOpen = async (msg) => {
  try {
    const sdk = await loadCursorSdk();
    const { Agent } = sdk;
    if (!Agent) {
      throw new Error("@cursor/sdk did not export Agent");
    }
    const mode = msg.mode === "plan" || msg.mode === "ask" ? msg.mode : undefined;
    const options = {
      ...(msg.model ? { model: msg.model } : {}),
      ...(mode ? { mode } : {}),
      local: {
        cwd: msg.cwd || process.cwd(),
        ...(msg.runtimeMode === "full-access" ? { sandboxOptions: { enabled: false } } : {}),
      },
    };
    activeAgent = msg.sessionId
      ? await Agent.resume(msg.sessionId, options)
      : await Agent.create(options);

    send({ type: "session", sessionId: activeAgent.agentId });

    const sendOptions = {
      ...(msg.model ? { model: msg.model } : {}),
      ...(mode ? { mode } : {}),
      ...(msg.runtimeMode === "full-access" ? { local: { force: true } } : {}),
      onDelta: async (event) => {
        const update = event?.update ?? event;
        if (!update || typeof update !== "object") return;
        switch (update.type) {
          case "text-delta":
            if (typeof update.text === "string" && update.text) {
              send({ type: "text.delta", delta: update.text });
            }
            break;
          case "thinking-delta":
            if (typeof update.text === "string" && update.text) {
              send({ type: "reasoning.delta", delta: update.text });
            }
            break;
          case "tool-call-started": {
            const callId = String(update.callId ?? update.id ?? "");
            send({
              type: "tool.started",
              itemId: callId,
              toolName: extractToolName(update.toolCall),
              input: update.toolCall?.args ?? update.toolCall?.input,
            });
            break;
          }
          case "partial-tool-call":
          case "tool-call-delta": {
            const callId = String(update.callId ?? update.id ?? "");
            const delta = typeof update.delta === "string"
              ? update.delta
              : typeof update.text === "string"
                ? update.text
                : "";
            if (delta) send({ type: "tool.delta", itemId: callId, delta });
            break;
          }
          case "tool-call-completed": {
            const callId = String(update.callId ?? update.id ?? "");
            send({
              type: "tool.completed",
              itemId: callId,
              toolName: extractToolName(update.toolCall),
              status: update.toolCall?.error ? "failed" : "completed",
              result: extractToolResult(update.toolCall),
            });
            break;
          }
          default:
            break;
        }
      },
    };

    if (cancelled) {
      send({ type: "done", stopReason: "cancelled" });
      process.exit(0);
    }

    activeRun = await activeAgent.send(msg.prompt || "", sendOptions);
    send({ type: "turn.started", turnId: activeRun.id || "" });

    const result = await activeRun.wait();
    const stopReason = cancelled ? "cancelled" : (result?.status || "completed");
    send({ type: "done", stopReason, result });
    process.exit(0);
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    send({ type: "error", message });
    process.exit(1);
  }
};

rl.on("line", (line) => {
  const trimmed = line.trim();
  if (!trimmed) return;
  let msg;
  try {
    msg = JSON.parse(trimmed);
  } catch {
    return;
  }
  switch (msg.type) {
    case "open":
      void handleOpen(msg);
      break;
    case "steer":
      void (async () => {
        if (!activeRun || typeof activeRun.steer !== "function") {
          send({ type: "steer.ack", id: msg.id, ok: false, error: "active run cannot steer" });
          return;
        }
        try {
          const outcome = await activeRun.steer(msg.text || "");
          send({ type: "steer.ack", id: msg.id, ok: true, outcome });
        } catch (err) {
          send({
            type: "steer.ack",
            id: msg.id,
            ok: false,
            error: err instanceof Error ? err.message : String(err),
          });
        }
      })();
      break;
    case "cancel":
      cancelled = true;
      if (activeRun && typeof activeRun.cancel === "function") {
        void Promise.resolve(activeRun.cancel()).catch(() => {});
      }
      break;
    default:
      break;
  }
});
