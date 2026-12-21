import * as NodeCrypto from "node:crypto";

const RUNTIME_MODE_ENV = "T3_PI_RUNTIME_MODE";
const READ_ONLY_TOOLS = new Set(["read", "grep", "find", "ls", "tool_search"]);
const FILE_CHANGE_TOOLS = new Set(["edit", "write"]);

function runtimeMode(): string {
  const value = process.env[RUNTIME_MODE_ENV];
  if (value === "approval-required" || value === "auto-accept-edits" || value === "full-access") {
    return value;
  }
  if (value === "auto") {
    return "approval-required";
  }
  return "full-access";
}

function toolInputSummary(input: unknown): string {
  let text: string;
  try {
    text = JSON.stringify(input, null, 2) ?? String(input);
  } catch {
    text = String(input);
  }
  if (text.length <= 4000) return text;
  const hash = NodeCrypto.createHash("sha256").update(text, "utf16le").digest("hex");
  return (
    text.slice(0, 4000) +
    "\n... " +
    (text.length - 4000) +
    " more characters not shown (sha256 " +
    hash +
    ")"
  );
}

export default function (pi: any) {
  pi.on("tool_call", async (event: any, ctx: any) => {
    const mode = runtimeMode();
    if (mode === "full-access") return;
    if (READ_ONLY_TOOLS.has(event.toolName)) return;
    if (mode === "auto-accept-edits" && FILE_CHANGE_TOOLS.has(event.toolName)) return;
    const approved = await ctx.ui.confirm(
      `Allow ${event.toolName}?`,
      toolInputSummary(event.input),
      { signal: ctx.signal },
    );
    if (!approved) {
      return { block: true, reason: `${event.toolName} was declined in T3Lite.` };
    }
  });
}
