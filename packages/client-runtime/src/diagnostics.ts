// @effect-diagnostics globalTimers:off globalDate:off - Remote consent expires independently of the RPC runtime, and local flight-recorder entries carry wall-clock timestamps.
// Local capture is an always-on, allowlisted rolling buffer (no message content, no prompts,
// no secrets). Sharing with a server always requires explicit user consent on a live connection.

const lifetimeMs = 15 * 60_000;
export const DIAGNOSTICS_BUFFER_LIMIT = 5000;
export const DIAGNOSTICS_WIRE_LIMIT = 100;

export const diagnosticOperations = [
  "connected",
  "disconnected",
  "message",
  "steer",
  "promote",
  "stop",
  "sync",
  "error",
] as const;
export type DiagnosticOperation = (typeof diagnosticOperations)[number];

export const diagnosticRoutes = ["ws", "wss", "tailcat", "rtc", "unknown"] as const;
export type DiagnosticRoute = (typeof diagnosticRoutes)[number];

export type DiagnosticWireEvent = Readonly<{
  atMs: number;
  event: DiagnosticOperation;
  route: DiagnosticRoute;
}>;

export type LocalDiagnosticEntry = Readonly<{
  v: 1;
  at: number;
  event: DiagnosticOperation;
  route: DiagnosticRoute;
  detail?: string;
}>;

export type StoredDiagnosticEntry = LocalDiagnosticEntry &
  Readonly<{
    environmentId: string;
  }>;

type Call = (
  request: { action: "wait" | "upload" | "respond"; events?: readonly DiagnosticWireEvent[] },
  signal: AbortSignal,
) => Promise<{ status: string; code?: string }>;

export type DiagnosticSnapshot = Readonly<{
  available: boolean;
  recording: boolean;
  expiresAt: number;
  remote: boolean;
  sending: boolean;
  result: "idle" | "uploaded" | "failed" | "expired" | "pulled";
  code: string;
  events: readonly DiagnosticWireEvent[];
  entries: readonly LocalDiagnosticEntry[];
}>;

export interface DiagnosticsStore {
  readonly load?: () => Promise<readonly StoredDiagnosticEntry[]>;
  readonly append: (entry: StoredDiagnosticEntry) => void | Promise<void>;
  readonly clear: (environmentId: string) => void | Promise<void>;
}

const VALID_ID = /^[a-zA-Z0-9_.:@-]{1,256}$/;
const VALID_DETAIL = /^[a-z0-9._:-]{1,64}$/;
const VALID_COUNT = (n: unknown): n is number =>
  typeof n === "number" && Number.isSafeInteger(n) && n >= 0;

function sanitizeDetail(detail: unknown): string | undefined {
  if (typeof detail !== "string") return undefined;
  const normalized = detail.trim().toLowerCase();
  return VALID_DETAIL.test(normalized) ? normalized : undefined;
}

export function selectStoredDiagnosticEntry(
  raw: StoredDiagnosticEntry | undefined,
): StoredDiagnosticEntry | undefined {
  if (!raw || raw.v !== 1 || !VALID_COUNT(raw.at)) return undefined;
  if (typeof raw.environmentId !== "string" || !VALID_ID.test(raw.environmentId)) return undefined;
  if (!diagnosticOperations.includes(raw.event) || !diagnosticRoutes.includes(raw.route)) {
    return undefined;
  }
  const detail = sanitizeDetail(raw.detail);
  return Object.freeze({
    v: 1,
    environmentId: raw.environmentId,
    at: raw.at,
    event: raw.event,
    route: raw.route,
    ...(detail === undefined ? {} : { detail }),
  });
}

function projectWireEvents(
  entries: readonly LocalDiagnosticEntry[],
): readonly DiagnosticWireEvent[] {
  if (entries.length === 0) return Object.freeze([]);
  const newest = entries[entries.length - 1]!.at;
  const recent = entries
    .filter((entry) => newest - entry.at <= lifetimeMs && entry.at <= newest)
    .slice(-DIAGNOSTICS_WIRE_LIMIT);
  if (recent.length === 0) return Object.freeze([]);
  const baseAt = recent[0]!.at;
  return Object.freeze(
    recent.map((entry) =>
      Object.freeze({
        atMs: Math.min(lifetimeMs, Math.max(0, Math.floor(entry.at - baseAt))),
        event: entry.event,
        route: entry.route,
      }),
    ),
  );
}

export function formatLocalDiagnostics(entries: readonly LocalDiagnosticEntry[]): string {
  return entries
    .slice(-DIAGNOSTICS_BUFFER_LIMIT)
    .map((entry) => {
      const ts = new Date(entry.at).toISOString();
      return entry.detail
        ? `${ts}  ${entry.event}  ${entry.route}  ${entry.detail}`
        : `${ts}  ${entry.event}  ${entry.route}`;
    })
    .join("\n");
}

const emptyEvents = Object.freeze<readonly DiagnosticWireEvent[]>([]);
const emptyEntries = Object.freeze<readonly LocalDiagnosticEntry[]>([]);
const off: DiagnosticSnapshot = Object.freeze({
  available: false,
  recording: true,
  expiresAt: 0,
  remote: false,
  sending: false,
  result: "idle",
  code: "",
  events: emptyEvents,
  entries: emptyEntries,
});

const sessions = new Map<string, Session>();
const listeners = new Set<() => void>();
let store: DiagnosticsStore | undefined;
let storeEpoch = 0;

function notify() {
  for (const listener of listeners) listener();
}

function getOrCreateSession(id: string): Session {
  let session = sessions.get(id);
  if (!session) {
    session = new Session(id);
    sessions.set(id, session);
  }
  return session;
}

function persistEntry(entry: StoredDiagnosticEntry) {
  if (!store) return;
  try {
    void store.append(entry)?.catch(() => {});
  } catch {
    // Local diagnostics must never break runtime behavior.
  }
}

class Session {
  private readonly id: string;
  private entries: readonly LocalDiagnosticEntry[] = emptyEntries;
  private route: DiagnosticRoute = "unknown";
  private call: Call | undefined;
  private connectionEpoch = 0;
  private previews = new WeakSet<DiagnosticSnapshot>();
  private grantStarted = 0;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private request: AbortController | undefined;
  private clearedAt = 0;
  state: DiagnosticSnapshot = off;

  constructor(id: string) {
    this.id = id;
  }

  private rebuild(change: Partial<DiagnosticSnapshot> = {}) {
    const next: DiagnosticSnapshot = Object.freeze({
      ...this.state,
      ...change,
      available: this.call !== undefined,
      recording: true,
      entries: this.entries,
      events: projectWireEvents(this.entries),
    });
    this.state = next;
    if (this.call !== undefined && next.events.length > 0) {
      this.previews.add(next);
    }
    notify();
  }

  attach(route: DiagnosticRoute, call: Call): number {
    this.revoke("idle");
    this.connectionEpoch += 1;
    this.route = route;
    this.call = call;
    this.previews = new WeakSet();
    this.record("connected", undefined, route);
    return this.connectionEpoch;
  }

  detach(epoch: number) {
    if (this.connectionEpoch !== epoch || this.call === undefined) return;
    const lastRoute = this.route;
    this.revoke("idle");
    this.call = undefined;
    this.previews = new WeakSet();
    this.record("disconnected", undefined, lastRoute);
  }

  private grantActive() {
    if (!this.state.remote) return false;
    if (
      this.call === undefined ||
      Date.now() >= this.state.expiresAt ||
      performance.now() - this.grantStarted >= lifetimeMs
    ) {
      this.revoke("expired");
      return false;
    }
    return true;
  }

  record(
    event: DiagnosticOperation,
    detail?: string,
    route: DiagnosticRoute = this.route,
    at: number = Date.now(),
    persist = true,
  ) {
    if (!diagnosticOperations.includes(event) || !diagnosticRoutes.includes(route)) return;
    if (!VALID_COUNT(at)) return;
    const cleanDetail = sanitizeDetail(detail);
    const local: LocalDiagnosticEntry = Object.freeze({
      v: 1,
      at,
      event,
      route,
      ...(cleanDetail === undefined ? {} : { detail: cleanDetail }),
    });
    this.entries = Object.freeze([...this.entries.slice(-(DIAGNOSTICS_BUFFER_LIMIT - 1)), local]);
    this.rebuild();
    if (persist && VALID_ID.test(this.id)) {
      persistEntry({ ...local, environmentId: this.id });
    }
  }

  hydrate(entries: readonly StoredDiagnosticEntry[]) {
    if (entries.length === 0) return;
    const merged: LocalDiagnosticEntry[] = [...this.entries];
    const seen = new Set(merged.map((e) => `${e.at}|${e.event}|${e.route}|${e.detail ?? ""}`));
    let changed = false;
    for (const raw of entries) {
      const clean = selectStoredDiagnosticEntry(raw);
      if (!clean || clean.environmentId !== this.id || clean.at <= this.clearedAt) continue;
      const key = `${clean.at}|${clean.event}|${clean.route}|${clean.detail ?? ""}`;
      if (seen.has(key)) continue;
      seen.add(key);
      merged.push(
        Object.freeze({
          v: 1,
          at: clean.at,
          event: clean.event,
          route: clean.route,
          ...(clean.detail === undefined ? {} : { detail: clean.detail }),
        }),
      );
      changed = true;
    }
    if (!changed) return;
    merged.sort((a, b) => a.at - b.at);
    this.entries = Object.freeze(merged.slice(-DIAGNOSTICS_BUFFER_LIMIT));
    this.rebuild();
  }

  clear() {
    this.clearedAt = Date.now();
    this.entries = emptyEntries;
    this.previews = new WeakSet();
    this.revoke("idle");
    this.rebuild({ result: "idle", code: "" });
    if (store && VALID_ID.test(this.id)) {
      try {
        void store.clear(this.id)?.catch(() => {});
      } catch {
        // Ignore persistence errors during local clear.
      }
    }
  }

  revoke(result: "idle" | "expired" = "idle") {
    clearTimeout(this.timer);
    this.timer = undefined;
    const hadGrant = this.state.remote || this.request !== undefined;
    this.request?.abort();
    this.request = undefined;
    this.grantStarted = 0;
    if (hadGrant || result === "expired") {
      this.rebuild({ remote: false, sending: false, expiresAt: 0, result, code: "" });
    }
  }

  stop() {
    this.clear();
  }

  async share(preview?: DiagnosticSnapshot) {
    const call = this.call;
    if (call === undefined || this.request) return;
    if (preview && (!this.previews.has(preview) || preview.events.length === 0)) return;
    if (!preview && this.state.remote) return;
    const controller = new AbortController();
    this.request = controller;
    const { signal } = controller;
    const valid = () => {
      if (this.request !== controller || signal.aborted || this.call !== call) return false;
      if (!preview) return this.grantActive();
      return true;
    };
    if (!preview) {
      this.grantStarted = performance.now();
      this.timer = setTimeout(() => this.revoke("expired"), lifetimeMs);
      this.rebuild({
        remote: true,
        sending: false,
        expiresAt: Date.now() + lifetimeMs,
        result: "idle",
        code: "",
      });
    } else {
      this.rebuild({ sending: true, result: "idle", code: "" });
    }
    let result: DiagnosticSnapshot["result"] = "failed";
    let code = "";
    try {
      if (!valid()) return;
      if (!preview) {
        const reply = await call({ action: "wait" }, signal);
        if (!valid() || !this.state.remote || reply.status !== "requested") return;
        this.rebuild({ sending: true });
      }
      if (!valid()) return;
      // Manual uploads send only the exact immutable snapshot the user reviewed.
      const events = (preview ?? this.state).events;
      const reply = await call({ action: preview ? "upload" : "respond", events }, signal);
      if (reply.status === "stored") {
        result = preview ? "uploaded" : "pulled";
        if (reply.code && /^[a-zA-Z0-9_-]{1,64}$/.test(reply.code)) code = reply.code;
      }
    } catch {
      // Unknown outcome: never retry or copy an RPC error into a report.
    } finally {
      if (this.request === controller && !signal.aborted && this.call === call) {
        clearTimeout(this.timer);
        this.timer = undefined;
        this.request = undefined;
        this.grantStarted = 0;
        this.rebuild({ sending: false, remote: false, expiresAt: 0, result, code });
      }
    }
  }
}

export function installDiagnosticsStore(next: DiagnosticsStore) {
  store = next;
  const epoch = ++storeEpoch;
  if (next.load) {
    void next
      .load()
      .then((entries) => {
        if (store !== next || storeEpoch !== epoch) return;
        const grouped = new Map<string, StoredDiagnosticEntry[]>();
        for (const entry of entries) {
          const clean = selectStoredDiagnosticEntry(entry);
          if (!clean) continue;
          const bucket = grouped.get(clean.environmentId);
          if (bucket) bucket.push(clean);
          else grouped.set(clean.environmentId, [clean]);
        }
        for (const [id, list] of grouped) {
          getOrCreateSession(id).hydrate(list);
        }
      })
      .catch(() => {
        // Storage failures must never break app startup or diagnostics capture.
      });
  }
  return () => {
    if (store === next) {
      store = undefined;
      storeEpoch += 1;
    }
  };
}

export function recordDiagnosticEvent(
  environmentId: string,
  event: DiagnosticOperation,
  detail?: string,
  route?: DiagnosticRoute,
) {
  if (!environmentId || !VALID_ID.test(environmentId)) return;
  getOrCreateSession(environmentId).record(event, detail, route);
}

export function bindDiagnostics(id: string, route: DiagnosticRoute, call: Call) {
  const session = getOrCreateSession(id);
  const epoch = session.attach(route, call);
  return {
    get recording() {
      return true;
    },
    record: (event: DiagnosticOperation, detail?: string) => session.record(event, detail, route),
    close() {
      session.detach(epoch);
    },
  };
}

export const clientDiagnostics = {
  subscribe(listener: () => void) {
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
    };
  },
  snapshot: (id: string): DiagnosticSnapshot => (id ? (sessions.get(id)?.state ?? off) : off),
  start: (_id: string) => {
    // Local capture is always on; retained for callers that still invoke start().
  },
  clear: (id: string) => {
    sessions.get(id)?.clear();
  },
  stop: (id: string) => {
    sessions.get(id)?.stop();
  },
  allowOnce: (id: string) => {
    void sessions.get(id)?.share();
  },
  revoke: (id: string) => sessions.get(id)?.revoke(),
  upload: (id: string, preview: DiagnosticSnapshot) => {
    if (preview) void sessions.get(id)?.share(preview);
  },
};
