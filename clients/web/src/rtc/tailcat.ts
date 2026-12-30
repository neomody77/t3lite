import { isSnapshotPath } from "../connection/snapshotChannel";
import type { MessageStream } from "../connection/streamSocket";
import { BulkPacer } from "./bulkPacer";
import { managePaths } from "./path";
import { loadTailcat, prepareCachedTailcat, type Stream } from "./tailcatWasm";
import { Transfers, type AssetRequest } from "./transfers";
import type { AssetState } from "./session";

const DIRECT_HINT = "t3lite.rtc.directAt";
const HINT_TTL_MS = 60_000;

function supported() {
  return (
    window.isSecureContext &&
    ["http:", "https:"].includes(location.protocol) &&
    typeof RTCPeerConnection === "function" &&
    typeof WebAssembly === "object" &&
    typeof ReadableStream === "function" &&
    typeof Response === "function" &&
    typeof fetch === "function"
  );
}

function rememberDirect(ready: boolean) {
  try {
    if (ready) sessionStorage.setItem(DIRECT_HINT, String(Date.now()));
    else sessionStorage.removeItem(DIRECT_HINT);
  } catch {
    // Storage is optional, including during page teardown.
  }
}

export function prepareTailcatReload() {
  try {
    const stamp = sessionStorage.getItem(DIRECT_HINT);
    if (!stamp) return;
    sessionStorage.removeItem(DIRECT_HINT);
    const age = Date.now() - Number(stamp);
    if (
      age >= 0 &&
      age < HINT_TTL_MS &&
      supported() &&
      navigator.onLine !== false &&
      (performance.getEntriesByType("navigation")[0] as PerformanceNavigationTiming)?.type ===
        "reload"
    ) {
      prepareCachedTailcat();
    }
  } catch {
    // Always leave the authenticated cold start available.
  }
}

const MAX_FRAME = 65536;
const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { fatal: true });

function invalid(): never {
  throw new Error("Invalid Tailcat frame");
}

const MAX_RPC_BYTES = 32 << 20;

export function encodeFrame(value: string | ArrayBuffer, limit = MAX_FRAME) {
  const payload = typeof value === "string" ? encoder.encode(value) : new Uint8Array(value);
  if (payload.length + 1 > limit) invalid();
  const frame = new Uint8Array(5 + payload.length);
  new DataView(frame.buffer).setUint32(0, payload.length + 1);
  frame[4] = typeof value === "string" ? 1 : 2;
  frame.set(payload, 5);
  return frame;
}

// One reader per TCP stream. Preserve any bytes following ready, including
// the beginning of a raw path negotiation in the same Go read.
async function gunzipBytes(payload: Uint8Array, maxBytes: number): Promise<Uint8Array> {
  if (typeof DecompressionStream !== "function") invalid();
  const ds = new DecompressionStream("gzip");
  const writer = ds.writable.getWriter();
  const copy = new Uint8Array(payload.byteLength);
  copy.set(payload);
  const writePromise = writer.write(copy).then(() => writer.close());
  const reader = ds.readable.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      total += value.byteLength;
      if (total > maxBytes) {
        await reader.cancel().catch(() => {});
        invalid();
      }
      chunks.push(value);
    }
    await writePromise;
  } catch (error) {
    await reader.cancel().catch(() => {});
    await writePromise.catch(() => {});
    throw error;
  }
  const out = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    out.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return out;
}

export class FrameReader {
  private pending: Uint8Array = new Uint8Array();
  constructor(private readonly stream: Stream) {}

  async read() {
    if (!this.pending.length) return this.stream.read();
    const bytes = this.pending;
    this.pending = new Uint8Array();
    return bytes;
  }

  private async exact(size: number) {
    const bytes = new Uint8Array(size);
    for (let at = 0; at < size;) {
      const chunk = await this.read();
      if (!chunk?.length) invalid();
      const count = Math.min(chunk.length, size - at);
      bytes.set(chunk.subarray(0, count), at);
      at += count;
      this.pending = chunk.subarray(count);
    }
    return bytes;
  }

  async rpcText(allowGzip = false) {
    const header = await this.exact(5);
    const length = new DataView(header.buffer).getUint32(0);
    if (length < 2 || length > MAX_RPC_BYTES + 1) invalid();
    if (header[4] === 1) {
      return decoder.decode(await this.exact(length - 1));
    }
    if (allowGzip && header[4] === 3) {
      const payload = await this.exact(length - 1);
      return decoder.decode(await gunzipBytes(payload, MAX_RPC_BYTES));
    }
    invalid();
  }

  async frame() {
    const header = await this.exact(5);
    const length = new DataView(header.buffer).getUint32(0);
    if (!length || length > MAX_FRAME || (header[4] !== 1 && header[4] !== 2)) invalid();
    const payload = await this.exact(length - 1);
    if (header[4] === 2) return payload.buffer;
    const value: unknown = JSON.parse(decoder.decode(payload));
    if (!value || typeof value !== "object" || Array.isArray(value)) invalid();
    return value as Record<string, unknown>;
  }
}

async function authenticate(
  stream: Stream,
  role: "business" | "control" | "rpc",
  token: string,
  environmentId: string,
  compression?: "gzip",
) {
  const reader = new FrameReader(stream);
  await stream.write(
    encodeFrame(
      JSON.stringify({
        type: "auth",
        version: 1,
        role,
        token,
        environmentId,
        ...(role === "rpc" ? { orchestrationProtocol: 2 } : {}),
        ...(role === "rpc" && compression === "gzip" ? { compression: "gzip" } : {}),
      }),
    ),
  );
  const ready = await reader.frame();
  if (
    ready instanceof ArrayBuffer ||
    ready.type !== "ready" ||
    ready.version !== 1 ||
    ready.environmentId !== environmentId
  )
    invalid();
  return Object.assign(reader, {
    negotiatedCompression: ready.compression === "gzip" ? ("gzip" as const) : undefined,
  });
}

// Transfers grants four 256 KiB windows. Bound both memory and the number of
// control messages waiting for a slow write. Never carry a queue into a new path.
class Writer {
  private queue: Uint8Array[] = [];
  private bytes = 0;
  private stopped = false;
  private timer: ReturnType<typeof setTimeout> | undefined;
  constructor(
    private readonly stream: Stream,
    private readonly fail: () => void,
  ) {}
  send(value: string | ArrayBuffer) {
    const frame = encodeFrame(value);
    if (this.stopped || this.queue.length >= 256 || this.bytes + frame.length > 2 * 1024 * 1024)
      invalid();
    this.bytes += frame.length;
    this.queue.push(frame);
    if (this.queue.length === 1)
      void this.drain().catch(() => {
        if (!this.stopped) this.fail();
      });
  }
  close() {
    this.stopped = true;
    clearTimeout(this.timer);
    this.queue.length = 0;
    return this.bytes > 0;
  }
  private async drain() {
    let until = performance.now() + 8;
    while (this.queue.length) {
      const frame = this.queue[0]!;
      this.timer = setTimeout(this.fail, 30000);
      try {
        await this.stream.write(frame);
      } finally {
        clearTimeout(this.timer);
      }
      this.queue.shift();
      this.bytes -= frame.length;
      if (performance.now() >= until) {
        await new Promise<void>((resolve) => setTimeout(resolve, 0));
        until = performance.now() + 8;
      }
    }
  }
}

interface Options {
  environmentId: string;
  onState: (state: Exclude<AssetState, "inactive">) => void;
  connectTimeoutMs: number;
  retryMinMs: number;
  retryMaxMs: number;
}

async function own<T extends Stream>(opening: Promise<T>, signal: AbortSignal) {
  const stream = await opening;
  if (signal.aborted) {
    stream.close();
    signal.throwIfAborted();
  }
  const close = () => stream.close();
  signal.addEventListener("abort", close, { once: true });
  return { stream, detach: () => signal.removeEventListener("abort", close) };
}

async function openRpcStream(
  dial: () => Promise<Stream>,
  token: string,
  environmentId: string,
  signal: AbortSignal,
  pacer: BulkPacer,
  useGzip: boolean,
): Promise<MessageStream> {
  signal.throwIfAborted();
  const { stream, detach } = await own(dial(), signal);
  let closed = false;
  const close = async () => {
    if (closed) return;
    closed = true;
    detach();
    if (!signal.aborted) stream.close();
  };
  try {
    const reader = await authenticate(
      stream,
      "rpc",
      token,
      environmentId,
      useGzip ? "gzip" : undefined,
    );
    const allowGzip = reader.negotiatedCompression === "gzip";
    signal.throwIfAborted();
    return {
      async read() {
        signal.throwIfAborted();
        const text = await reader.rpcText(allowGzip);
        pacer.interactive();
        signal.throwIfAborted();
        return text;
      },
      async write(message) {
        const text = typeof message === "string" ? message : decoder.decode(message);
        const bytes = encodeFrame(text, MAX_RPC_BYTES + 1);
        pacer.interactive();
        for (let offset = 0; offset < bytes.length; offset += MAX_FRAME) {
          signal.throwIfAborted();
          if (closed) throw new Error("RPC stream closed");
          await stream.write(bytes.subarray(offset, offset + MAX_FRAME));
        }
      },
      close,
    };
  } catch (error) {
    await close();
    throw error;
  }
}

function pathSummary(stats: Record<string, unknown>) {
  const result: Record<string, string | number | boolean> = {};
  for (const key of [
    "generation",
    "tx",
    "rx",
    "probes",
    "acknowledged",
    "maxRetransmits",
    "rttMs",
    "gatherMs",
    "directMs",
    "bufferedBytes",
    "bulkProbesSent",
    "bulkProbesAcked",
    "bulkRttMs",
    "shortRecoveries",
  ]) {
    const value = stats[key];
    if (typeof value === "number" && Number.isSafeInteger(value) && value >= 0) result[key] = value;
  }
  for (const key of [
    "localHostSeen",
    "remoteHostSeen",
    "localSrflxSeen",
    "remoteSrflxSeen",
    "gatherLimited",
    "paused",
  ]) {
    const value = stats[key];
    if (typeof value === "boolean") result[key] = value;
  }
  for (const key of ["local", "remote"]) {
    const value = stats[key];
    if (value === "host" || value === "srflx" || value === "prflx") result[key] = value;
  }
  if (stats.protocol === "udp" || stats.protocol === "tcp") result.protocol = stats.protocol;
  return result;
}

export class TailcatTransport {
  private running = false;
  private attempt: AbortController | undefined;
  private retry: ReturnType<typeof setTimeout> | undefined;
  private failedAttempts = 0;
  private exhausted = false;
  private attempts = 0;
  private successes = 0;
  private disconnects = 0;
  private sent = 0;
  private received = 0;
  private stage = "idle";
  private pacer: BulkPacer | undefined;
  private paused = false;
  private timings: Record<string, number> = {};

  private trace(event: "direct" | "paused" | "resumed" | "retired") {
    if (import.meta.env.VITE_T3LITE_TRANSPORT_DEBUG !== "1") return;
    console.info(
      "[T3LiteTransport]",
      JSON.stringify({
        at: new Date().toISOString(),
        transport: "tailcat-webrtc",
        evidence: "path-state",
        event,
        attempt: this.attempts,
        ...this.timings,
        ...this.pathStats,
        paused: this.paused,
        bytesSent: this.transfers?.sent,
        bytesReceived: this.transfers?.received,
      }),
    );
  }
  private lastFailure?: string;
  private pathStats: ReturnType<typeof pathSummary> = {};
  private handshakeFailures = 0;
  private iceFailures = 0;
  private pathFailures = 0;
  private pathRetries = 0;
  private probeDisconnects = 0;
  private retries = 0;
  private lastPathFailure?: string;
  private transfers: Transfers | undefined;
  private writer: Writer | undefined;
  private readonly ids = { last: 0 };
  private readonly waiters = new Set<(ready: boolean) => void>();
  constructor(private readonly options: Options) {}

  stats() {
    return {
      transport: "tailcat",
      ...this.timings,
      ...this.pathStats,
      paused: this.paused,
      pacing: this.pacer?.stats(),
      stage: this.stage,
      attempts: this.attempts,
      failures: this.failedAttempts,
      retries: this.retries,
      handshakeFailures: this.handshakeFailures,
      iceFailures: this.iceFailures,
      pathFailures: this.pathFailures,
      pathRetries: this.pathRetries,
      probeDisconnects: this.probeDisconnects,
      lastPathFailure: this.lastPathFailure,
      successes: this.successes,
      disconnects: this.disconnects,
      lastFailure: this.lastFailure,
      ...this.transfers?.stats(),
      bytesSent: this.sent + (this.transfers?.sent ?? 0),
      bytesReceived: this.received + (this.transfers?.received ?? 0),
    };
  }
  isReady() {
    return !!this.transfers && !this.paused;
  }
  request(input: AssetRequest) {
    const req =
      this.supportsSnapshotGzip && input.method === "GET" && isSnapshotPath(input.path)
        ? { ...input, headers: { ...input.headers, "accept-encoding": "gzip" } }
        : input;
    return (
      (this.paused ? undefined : this.transfers?.request(req)) ??
      Promise.reject(new Error("Direct connection unavailable"))
    );
  }
  // Allow the outstanding readiness exchange to finish on a measured slow pair.
  // No extension for missing ICE candidates, silent STUN or a failed attempt.
  confirmationGraceMs() {
    const { local, remote, rttMs } = this.pathStats;
    if (
      !this.attempt ||
      this.transfers ||
      !local ||
      !remote ||
      typeof rttMs !== "number" ||
      rttMs < 100
    )
      return 0;
    return Math.min(4000, 1000 + 5 * rttMs);
  }
  waitReady(timeoutMs: number, signal: AbortSignal) {
    if (signal.aborted || !this.attempt) return Promise.resolve(false);
    if (this.isReady() || timeoutMs <= 0) return Promise.resolve(this.isReady());
    return new Promise<boolean>((resolve) => {
      const finish = (ready: boolean) => {
        clearTimeout(timer);
        signal.removeEventListener("abort", abort);
        this.waiters.delete(finish);
        resolve(ready);
      };
      const abort = () => finish(false);
      const timer = setTimeout(abort, timeoutMs);
      this.waiters.add(finish);
      signal.addEventListener("abort", abort, { once: true });
    });
  }
  private state(next: Exclude<AssetState, "inactive">) {
    if (next !== "connecting" && next !== "reconnecting")
      for (const finish of this.waiters) finish(next === "direct");
    this.options.onState(next);
  }
  start() {
    if (this.running) return;
    if (!supported()) {
      this.stage = "unsupported";
      this.state("relay");
      return;
    }
    this.running = true;
    window.addEventListener("online", this.connect);
    window.addEventListener("offline", this.offline);
    window.addEventListener("pagehide", this.offline);
    window.addEventListener("pageshow", this.connect);
    this.connect();
  }
  close() {
    this.running = false;
    window.removeEventListener("online", this.connect);
    window.removeEventListener("offline", this.offline);
    window.removeEventListener("pagehide", this.offline);
    window.removeEventListener("pageshow", this.connect);
    this.offline();
  }
  private supportsSnapshots = false;
  private supportsSnapshotGzip = false;
  canReadSnapshots() {
    return this.supportsSnapshots && this.isReady();
  }

  private rpcLifetime: AbortController | undefined;
  private rpcOpener: ((signal: AbortSignal) => Promise<MessageStream>) | undefined;

  // Capture the current direct generation, not a future replacement, when routing a socket.
  rpcStream() {
    return this.isReady() ? this.rpcOpener : undefined;
  }

  private drop() {
    if (this.transfers) this.trace("retired");
    this.paused = false;
    this.supportsSnapshotGzip = false;
    this.pacer?.close();
    this.pacer = undefined;
    this.rpcLifetime?.abort();
    this.rpcLifetime = undefined;
    this.rpcOpener = undefined;
    const busy = this.writer?.close() || !!this.transfers?.stats().active;
    this.writer = undefined;
    if (this.transfers) {
      this.disconnects++;
      this.sent += this.transfers.sent;
      this.received += this.transfers.received;
      this.transfers.close();
      this.transfers = undefined;
    }
    return busy;
  }
  private offline = (event?: Event) => {
    // Refresh the timestamp even when the previous direct tab was long-lived.
    rememberDirect(event?.type === "pagehide" && this.isReady());
    clearTimeout(this.retry);
    this.retry = undefined;
    this.drop();
    this.attempt?.abort();
    this.attempt = undefined;
    this.stage = "offline";
    this.state("offline");
  };
  private connect = () => {
    if (!this.running || this.attempt || this.retry || this.exhausted) return;
    if (navigator.onLine === false) return this.offline();
    const controller = new AbortController();
    this.attempt = controller;
    controller.signal.addEventListener(
      "abort",
      () => {
        this.pathStats = {};
      },
      { once: true },
    );
    this.attempts++;
    const { signal } = controller;
    const fail = (permanent = false) => {
      if (signal.aborted) return;
      rememberDirect(false);
      this.lastFailure = this.stage;
      if (this.stage === "business" || this.stage === "control") this.handshakeFailures++;
      this.drop();
      controller.abort();
      this.attempt = undefined;
      this.stage = "relay";
      this.failedAttempts++;
      this.exhausted = permanent || this.failedAttempts >= 5;
      if (!this.exhausted) {
        const delay = Math.min(
          this.options.retryMaxMs,
          this.options.retryMinMs * 2 ** (this.failedAttempts - 1),
        );
        this.retry = setTimeout(
          () => {
            this.retry = undefined;
            this.retries++;
            this.connect();
          },
          Math.max(1000, delay),
        );
      }
      this.state("relay");
    };
    this.state(this.attempts > 1 ? "reconnecting" : "connecting");
    // A Go dial can continue for 60s without a cancel handle. Do not start a
    // second one over a timed-out dial. own() closes any late resolution.
    const timeout = setTimeout(() => fail(this.stage === "dial"), this.options.connectTimeoutMs);
    signal.addEventListener("abort", () => clearTimeout(timeout), { once: true });
    void this.run(signal, fail, () => clearTimeout(timeout)).then(
      () => fail(),
      () => fail(),
    );
  };

  private async run(
    signal: AbortSignal,
    fail: (permanent?: boolean) => void,
    connected: () => void,
  ) {
    const start = performance.now();
    let previous = start;
    const timings = (this.timings = {} as Record<string, number>);
    const mark = (name: string) => {
      const now = performance.now();
      timings[name] = Math.round(now - previous);
      previous = now;
    };
    this.stage = "wasm";
    const dial = await loadTailcat().catch(() => undefined);
    if (!dial) return fail(true);
    signal.throwIfAborted();
    mark("wasmMs");
    this.stage = "bootstrap";
    const { environmentId } = this.options;
    const response = await fetch("/api/rtc/tailcat", {
      method: "POST",
      mode: "same-origin",
      credentials: "same-origin",
      cache: "no-store",
      redirect: "error",
      signal,
      headers: { "Content-Type": "application/json", "X-T3lite-RTC-Max-Retransmits": "2" },
      body: JSON.stringify({ version: 1, environmentId }),
    });
    // The previous page may still own the cookie lease while it shuts down.
    if (!response.ok)
      return fail(response.status < 500 && response.status !== 408 && response.status !== 429);
    const config = await response.json().catch(() => null);
    signal.throwIfAborted();
    if (
      config?.version !== 1 ||
      config.environmentId !== environmentId ||
      typeof config.addr !== "string" ||
      !config.addr ||
      typeof config.token !== "string" ||
      !config.token ||
      typeof config.stun !== "string"
    )
      return fail(true);
    mark("bootstrapMs");
    this.stage = "dial";
    const business = await own(dial({ addr: config.addr, port: 8888 }), signal);
    signal.throwIfAborted();
    mark("dialMs");
    this.stage = "business";
    const { stream } = business;
    const reader = await authenticate(stream, "business", config.token, environmentId);
    signal.throwIfAborted();
    mark("businessMs");
    this.stage = "control";
    const { stream: control, detach: detachControl } = await own(stream.dialPort(8889), signal);
    signal.throwIfAborted();
    const raw = await authenticate(control, "control", config.token, environmentId);
    const rpcToken: string | undefined = config.rpcVersion === 1 ? config.token : undefined;
    const supportsGzip = typeof DecompressionStream === "function";
    const rpcGzip =
      supportsGzip &&
      Array.isArray(config.rpcCompression) &&
      config.rpcCompression.includes("gzip");
    this.supportsSnapshots = config.snapshotVersion === 1;
    this.supportsSnapshotGzip =
      supportsGzip &&
      Array.isArray(config.snapshotCompression) &&
      config.snapshotCompression.includes("gzip");
    config.token = undefined;
    signal.throwIfAborted();
    mark("controlMs");
    connected();
    this.stage = "path";
    // The server only sends ready after opening its authenticated business gate.
    // Confirm progress with a fresh pong instead of guessing a delay from its timer.
    let firstProbe: number | undefined;
    let generation = 0;
    let retiredThrough = 0;
    const paths = managePaths(
      stream,
      {
        read: () => raw.read(),
        write: (data: Uint8Array) => control.write(data),
        close: () => control.close(),
      },
      {
        signal,
        stun: config.stun,
        bulkProbes: config.bulkProbeVersion === 1,
        onPause: (paused) => {
          if (signal.aborted || this.paused === paused) return;
          this.paused = paused;
          this.pacer?.pause(paused);
          if (!this.transfers) return;
          this.trace(paused ? "paused" : "resumed");
          this.state(paused ? "reconnecting" : "direct");
        },
        onStats: (stats) => {
          if (signal.aborted) return;
          const summary = pathSummary(stats);
          const id = summary.generation;
          if (typeof id === "number") {
            if (id < generation || id <= retiredThrough) return;
            if (stats.retired === true) {
              retiredThrough = id;
              this.pathStats = {};
              firstProbe = undefined;
              return;
            }
            if (id > generation) {
              if (generation) this.pathRetries++;
              generation = id;
              firstProbe = undefined;
            }
          } else if (generation || retiredThrough) return;
          this.pathStats = summary;
          if (typeof summary.bufferedBytes === "number") {
            this.pacer?.sample(
              summary.bufferedBytes,
              typeof summary.rttMs === "number" ? summary.rttMs : undefined,
            );
          }
          const failure = stats.pathFailure;
          if (
            typeof failure === "string" &&
            ["negotiation", "gather", "ice", "probe", "channel", "stats"].includes(failure)
          ) {
            this.lastPathFailure = failure;
            this.pathFailures++;
            if (failure === "gather" || failure === "ice") this.iceFailures++;
            if (failure === "probe" && stats.probeDisconnected === true) this.probeDisconnects++;
          }
          if (this.paused || this.stage !== "confirming" || stats.direct !== true) return;
          const { probes, acknowledged } = this.pathStats;
          if (typeof probes !== "number" || typeof acknowledged !== "number") return;
          firstProbe ??= probes;
          if (acknowledged <= firstProbe) return;
          this.writer = new Writer(stream, fail);
          const pacer = new BulkPacer();
          this.pacer = pacer;
          this.transfers = new Transfers(this.writer, fail, this.ids, pacer);
          if (rpcToken) {
            const generation = new AbortController();
            this.rpcLifetime = generation;
            this.rpcOpener = (socket) =>
              openRpcStream(
                () => stream.dialPort(8890),
                rpcToken,
                environmentId,
                AbortSignal.any([signal, generation.signal, socket]),
                pacer,
                rpcGzip,
              ).catch((error) => {
                // A healthy asset channel does not prove the RPC port is usable.
                // Let the supervisor's next attempt use native WS, never replay here.
                if (!socket.aborted && this.rpcLifetime === generation) this.rpcOpener = undefined;
                throw error;
              });
          }
          this.stage = "direct";
          rememberDirect(true);
          this.successes++;
          timings.readyMs = Math.round(performance.now() - start);
          this.trace("direct");
          this.state("direct");
        },
        onDirect: (direct: boolean) => {
          if (signal.aborted) return;
          if (!direct) {
            // A TCP writer can have accepted bytes that cannot be withdrawn.
            // Retire both sockets if a transfer was interrupted, even mid-write.
            rememberDirect(false);
            firstProbe = undefined;
            const busy = this.drop();
            this.pathStats = {};
            if (busy) return fail();
            this.stage = "path";
            this.options.onState("relay");
          } else if (!this.transfers) {
            this.pathStats = {};
            this.stage = "confirming";
          }
        },
      },
    );
    // managePaths releases its packet callbacks in finally. Closing the Go
    // business stream first would invalidate those callbacks during teardown.
    detachControl();
    business.detach();
    await Promise.race([paths.finally(() => stream.close()), this.pump(reader, signal)]);
  }
  private async pump(reader: FrameReader, signal: AbortSignal) {
    let until = performance.now() + 8;
    while (!signal.aborted) {
      const frame = await reader.frame();
      signal.throwIfAborted();
      if (!this.transfers) invalid();
      this.transfers.receive(frame);
      if (performance.now() >= until) {
        await new Promise<void>((resolve) => setTimeout(resolve, 0));
        until = performance.now() + 8;
      }
    }
  }
}
