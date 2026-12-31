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
  "recv_first",
  "recv_done",
  "recv_snapshot",
  "thread_sub_start",
  "thread_sync_done",
] as const;
const modes = ["auto", "start", "queue", "steer", "restart"] as const;
const roles = ["user", "assistant", "system"] as const;
const sources = ["stream", "snapshot"] as const;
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
  readonly serverAt?: number;
  readonly serverCreatedAt?: number;
  readonly role?: (typeof roles)[number];
  readonly source?: (typeof sources)[number];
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
    serverAt,
    serverCreatedAt,
    role,
    source,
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
    ...(role && roles.includes(role) ? { role } : {}),
    ...(source && sources.includes(source) ? { source } : {}),
    ...(reason && reasons.includes(reason) ? { reason } : {}),
    ...(validCount(attachmentCount) ? { attachmentCount } : {}),
    ...(validCount(sequence) ? { sequence } : {}),
    ...(validCount(serverAt) ? { serverAt } : {}),
    ...(validCount(serverCreatedAt) ? { serverCreatedAt } : {}),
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
    enqueueLiveSendLog(entry);
  } catch {
    // Local diagnostics must not break delivery or alter the result of a send.
  }
}

const RECV_DEDUPE_LIMIT = 512;
const seenRecvFirst = new Set<string>();
const seenRecvDone = new Set<string>();

function rememberKey(set: Set<string>, key: string): boolean {
  if (set.has(key)) return false;
  if (set.size >= RECV_DEDUPE_LIMIT) {
    const oldest = set.values().next().value;
    if (oldest !== undefined) set.delete(oldest);
  }
  set.add(key);
  return true;
}

export function resetRecvLogDedupeForTest(): void {
  seenRecvFirst.clear();
  seenRecvDone.clear();
}

export function recordRecvEvent(
  event: Omit<SendLogEntry, "v" | "at" | "connection" | "stage"> & {
    readonly stage: "recv_first" | "recv_done" | "recv_snapshot";
  },
): void {
  if (event.stage === "recv_first" || event.stage === "recv_done") {
    const key = `${event.environmentId}\0${event.threadId}\0${event.messageId}`;
    const set = event.stage === "recv_first" ? seenRecvFirst : seenRecvDone;
    if (!rememberKey(set, key)) return;
  }
  recordSendEvent(event);
}

export function formatSendLog(entries: readonly SendLogEntry[]): string {
  return entries
    .slice(-SEND_LOG_LIMIT)
    .map(select)
    .filter((entry) => entry !== undefined)
    .map((entry) => JSON.stringify(entry))
    .join("\n");
}

export interface SendLogUploadResult {
  readonly ok: true;
  readonly id: string;
  readonly lines: number;
  readonly savedAt: string;
}

const MAX_SEND_LOG_UPLOAD_BYTES = 1_800_000;

export function trimSendLogForUpload(text: string, maxBytes = MAX_SEND_LOG_UPLOAD_BYTES): string {
  if (text.length <= maxBytes) return text;
  const lines = text.split("\n").filter((line) => line.length > 0);
  const kept: string[] = [];
  let total = 0;
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i]!;
    const next = total + line.length + 1;
    if (kept.length > 0 && next > maxBytes) break;
    kept.push(line);
    total = next;
  }
  kept.reverse();
  return kept.join("\n");
}

type RpcSendLogUploader = (input: {
  readonly text: string;
  readonly live?: boolean;
}) => Promise<SendLogUploadResult>;

const rpcUploaders = new Map<string, RpcSendLogUploader>();

export function bindSendLogUploader(
  environmentId: string,
  uploader: RpcSendLogUploader,
): () => void {
  rpcUploaders.set(environmentId, uploader);
  return () => {
    if (rpcUploaders.get(environmentId) === uploader) {
      rpcUploaders.delete(environmentId);
    }
  };
}

export async function uploadSendLogPayload(input: {
  readonly environmentId?: string;
  readonly httpBaseUrl: string;
  readonly text: string;
  readonly bearerToken?: string;
  readonly live?: boolean;
}): Promise<SendLogUploadResult> {
  const payload = trimSendLogForUpload(input.text);
  const rpc = input.environmentId ? rpcUploaders.get(input.environmentId) : undefined;
  if (rpc) {
    return rpc({
      text: payload,
      ...(input.live ? { live: true } : {}),
    });
  }
  const url = new URL("/api/diagnostics/send-log", input.httpBaseUrl);
  if (input.live) url.searchParams.set("mode", "live");
  const headers: Record<string, string> = {
    "content-type": "application/x-ndjson",
    ...(input.bearerToken ? { authorization: `Bearer ${input.bearerToken}` } : {}),
  };
  // @effect-diagnostics-next-line globalFetch:off - Fallback HTTP upload runs outside Effect runtime when no WS session is bound.
  const res = await fetch(url.toString(), {
    method: "POST",
    credentials: input.bearerToken ? "omit" : "include",
    headers,
    body: payload,
  });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  const data = (await res.json()) as Partial<SendLogUploadResult>;
  return {
    ok: true,
    id: typeof data.id === "string" ? data.id : "",
    lines: typeof data.lines === "number" ? data.lines : 0,
    savedAt: typeof data.savedAt === "string" ? data.savedAt : "",
  };
}

export interface LiveSendLogTarget {
  readonly environmentId: string;
  readonly httpBaseUrl: string;
  readonly bearerToken?: string;
}

const LIVE_FLUSH_DELAY_MS = 500;
const LIVE_FLUSH_BATCH_SIZE = 20;
const LIVE_QUEUE_LIMIT = 200;

let liveTarget: LiveSendLogTarget | null = null;
let liveQueue: SendLogEntry[] = [];
let liveTimer: ReturnType<typeof setTimeout> | undefined;
let liveInFlight = false;
const liveListeners = new Set<() => void>();

function notifyLiveListeners() {
  for (const listener of liveListeners) listener();
}

export function subscribeLiveSendLog(listener: () => void): () => void {
  liveListeners.add(listener);
  return () => {
    liveListeners.delete(listener);
  };
}

export function getLiveSendLogEnvironmentId(): string | null {
  return liveTarget?.environmentId ?? null;
}

export function setLiveSendLogTarget(next: LiveSendLogTarget | null): void {
  if (liveTarget?.environmentId === next?.environmentId && liveTarget?.httpBaseUrl === next?.httpBaseUrl) {
    liveTarget = next;
    return;
  }
  if (liveTimer !== undefined) {
    clearTimeout(liveTimer);
    liveTimer = undefined;
  }
  liveTarget = next;
  liveQueue = [];
  notifyLiveListeners();
}

function flushLiveQueue(): void {
  if (liveTimer !== undefined) {
    clearTimeout(liveTimer);
    liveTimer = undefined;
  }
  if (!liveTarget || liveInFlight || liveQueue.length === 0) return;
  const target = liveTarget;
  const batch = liveQueue.splice(0, LIVE_QUEUE_LIMIT);
  const text = formatSendLog(batch);
  if (!text) return;
  liveInFlight = true;
  void uploadSendLogPayload({
    environmentId: target.environmentId,
    httpBaseUrl: target.httpBaseUrl,
    text,
    ...(target.bearerToken ? { bearerToken: target.bearerToken } : {}),
    live: true,
  })
    .catch(() => {
      // Never block or spam retries on transient network errors.
    })
    .finally(() => {
      liveInFlight = false;
      if (liveTarget && liveQueue.length > 0 && liveTimer === undefined) {
        // @effect-diagnostics-next-line globalTimers:off - Live async batch flush runs outside Effect runtime.
        liveTimer = setTimeout(flushLiveQueue, LIVE_FLUSH_DELAY_MS);
      }
    });
}

function enqueueLiveSendLog(entry: SendLogEntry): void {
  if (!liveTarget || entry.environmentId !== liveTarget.environmentId) return;
  if (liveQueue.length >= LIVE_QUEUE_LIMIT) {
    liveQueue.shift();
  }
  liveQueue.push(entry);
  if (liveQueue.length >= LIVE_FLUSH_BATCH_SIZE) {
    flushLiveQueue();
    return;
  }
  if (liveTimer === undefined) {
    // @effect-diagnostics-next-line globalTimers:off - Live async batch flush runs outside Effect runtime.
    liveTimer = setTimeout(flushLiveQueue, LIVE_FLUSH_DELAY_MS);
  }
}
