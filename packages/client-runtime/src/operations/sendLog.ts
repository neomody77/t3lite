import {
  currentSendConnection,
  selectSendConnection,
  type SendConnection,
} from "../connection/sendDiagnostics.ts";
import { recordDiagnosticEvent } from "../diagnostics.ts";

const stages = [
  "intent",
  "queued",
  "local_failed",
  "prepare",
  "prepare_failed",
  "bootstrap",
  "dispatch",
  "ack",
  "rejected",
  "unconfirmed",
  "reconciled",
  "retry",
  "edit",
  "cancelled",
] as const;
const modes = ["auto", "start", "queue", "steer", "restart"] as const;
const reasons = ["timeout", "transport", "interrupted", "denied", "refused", "unknown"] as const;

export interface SendLogEntry {
  readonly v: 1;
  readonly at: number;
  readonly stage: (typeof stages)[number];
  readonly environmentId: string;
  readonly threadId: string;
  readonly messageId: string;
  readonly commandId: string;
  readonly attachmentCount?: number;
  readonly mode?: (typeof modes)[number];
  readonly sequence?: number;
  readonly connection?: SendConnection;
  readonly reason?: (typeof reasons)[number];
}

export const SEND_LOG_LIMIT = 5000;
type Writer = (entry: SendLogEntry) => void | Promise<void>;
let writer: Writer | undefined;

export function installSendLogWriter(next: Writer) {
  writer = next;
  return () => {
    if (writer === next) writer = undefined;
  };
}

const validId = (id: string) => typeof id === "string" && /^[a-zA-Z0-9_.:@-]{1,256}$/.test(id);
const validCount = (n: unknown): n is number =>
  typeof n === "number" && Number.isSafeInteger(n) && n >= 0;

// Rebuild from an allowlist both before storage and on export: callers can pass a
// whole queued message structurally, and existing storage isn't trusted input.
function select(entry: SendLogEntry): SendLogEntry | undefined {
  if (!entry || entry.v !== 1 || !validCount(entry.at) || !stages.includes(entry.stage)) return;
  const {
    at,
    stage,
    environmentId,
    threadId,
    messageId,
    commandId,
    mode,
    sequence,
    attachmentCount,
    reason,
  } = entry;
  if (![environmentId, threadId, messageId, commandId].every(validId)) return;
  const connection = selectSendConnection(entry.connection);
  return {
    ...(connection ? { connection } : {}),
    v: 1,
    at,
    stage,
    environmentId,
    threadId,
    messageId,
    commandId,
    ...(mode && modes.includes(mode) ? { mode } : {}),
    ...(reason && reasons.includes(reason) ? { reason } : {}),
    ...(validCount(attachmentCount) ? { attachmentCount } : {}),
    ...(validCount(sequence) ? { sequence } : {}),
  };
}

export function recordSendEvent(event: Omit<SendLogEntry, "v" | "at" | "connection">): void {
  try {
    // @effect-diagnostics-next-line globalDate:off - UI handlers and RPC fibers share one device wall clock.
    const at = Date.now();
    const connection = currentSendConnection(event.environmentId);
    const entry = select({ ...event, v: 1, at, ...(connection ? { connection } : {}) });
    if (!entry) return;
    if (
      entry.stage === "local_failed" ||
      entry.stage === "prepare_failed" ||
      entry.stage === "rejected" ||
      entry.stage === "unconfirmed"
    ) {
      const detail = entry.reason ? `send:${entry.stage}:${entry.reason}` : `send:${entry.stage}`;
      recordDiagnosticEvent(entry.environmentId, "error", detail);
    }
    if (writer) void writer(entry)?.catch(() => {});
  } catch {
    // Local diagnostics must not break delivery or alter the result of a send.
  }
}

export function formatSendLog(entries: readonly SendLogEntry[]): string {
  return entries
    .slice(-SEND_LOG_LIMIT)
    .map(select)
    .filter((entry) => entry !== undefined)
    .map((entry) => JSON.stringify(entry))
    .join("\n");
}
