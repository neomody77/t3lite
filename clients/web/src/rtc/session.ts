import { dataChannel, httpRequest } from "../connection/dataChannel";
import { attachRpcChannel } from "../connection/rpcChannel";
import { resumableBody } from "../connection/resumeRead";
import { isSnapshotPath } from "../connection/snapshotChannel";
import { logDataRequest } from "../connection/transportDebug";
import { DirectReads } from "./directReads";
import { DirectTransport } from "./transport";
import { TailcatTransport } from "./tailcat";

export type AssetState =
  | "inactive"
  | "connecting"
  | "direct"
  | "relay"
  | "reconnecting"
  | "offline";
type Session = {
  environmentId: string;
  transport: DirectTransport | TailcatTransport;
  lifetime: AbortController;
  lockDecision: Promise<void>;
  relaySent: number;
  relayReceived: number;
  directReads: DirectReads;
};
let current: Session | undefined;
let state: AssetState = "inactive";
const listeners = new Set<() => void>();
export const getAssetState = () => state;
export function subscribeAssetSession(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
function update(next: AssetState) {
  if (state === next) return;
  state = next;
  for (const listener of listeners) listener();
}

// Public build settings only. Never accept ICE URLs from a message or the location bar.
const settings = import.meta.env as unknown as Record<string, string | undefined>;
function duration(key: string, fallback: number) {
  const value = Number(settings[key]);
  return Number.isFinite(value) && value >= 100 && value <= 120000 ? value : fallback;
}
const waitMs = duration(
  "VITE_RTC_ASSET_WAIT_MS",
  settings.VITE_RTC_ASSETS === "tailcat" ? 8500 : 4500,
);
const workerPath = "/t3lite-assets-sw.js";
export function assetTransferStats() {
  return {
    ...current?.transport.stats(),
    state,
    relayUploadBytes: current?.relaySent ?? 0,
    relayDownloadBytes: current?.relayReceived ?? 0,
  };
}

export async function installReader(signal: AbortSignal) {
  const sw = navigator.serviceWorker;
  const existing = await sw.getRegistration("/");
  if (signal.aborted) return;
  const script = new URL(workerPath, location.origin).href;
  if (
    existing &&
    [existing.active, existing.installing, existing.waiting].some(
      (w) => w && w.scriptURL !== script,
    )
  )
    return;
  const registration = await sw.register(workerPath, { scope: "/" });
  if (signal.aborted || sw.controller) return;
  // Re-registering an active worker does not re-run its activate handler.
  // Only ask our own root worker to recover a missed claim. Never reload the page.
  const active = registration.active;
  if (
    active &&
    (active.state === "activated" || active.state === "activating") &&
    active.scriptURL === script &&
    registration.scope === location.origin + "/"
  ) {
    active.postMessage("t3lite:claim-reader:v1");
  }
}

export function startAssetSession(environmentId: string): () => void {
  const tailcat = settings.VITE_RTC_ASSETS === "tailcat";
  if (
    !environmentId ||
    typeof window === "undefined" ||
    (!tailcat && settings.VITE_RTC_ASSETS !== "on")
  )
    return () => {};
  current?.lifetime.abort();
  const lifetime = new AbortController();
  const stun = settings.VITE_RTC_STUN_URL?.trim();
  const Transport = tailcat ? TailcatTransport : DirectTransport;
  const transport = new Transport({
    environmentId,
    iceServers: stun && /^stun:[a-z0-9.-]+:\d{1,5}$/i.test(stun) ? [{ urls: stun }] : [],
    connectTimeoutMs: duration("VITE_RTC_CONNECT_MS", tailcat ? 20000 : 8500),
    retryMinMs: duration("VITE_RTC_RETRY_MIN_MS", 2000),
    retryMaxMs: duration("VITE_RTC_RETRY_MAX_MS", 60000),
    onState: (next) => {
      if (!lifetime.signal.aborted) update(next);
    },
  });
  let settleLock!: () => void;
  const lockDecision = new Promise<void>((resolve) => {
    settleLock = resolve;
  });
  const session: Session = {
    lockDecision,
    transport,
    environmentId,
    lifetime,
    relaySent: 0,
    relayReceived: 0,
    directReads: new DirectReads(),
  };
  current = session;
  attachAssetChannel(session);
  if (settings.VITE_RTC_RPC === "on" && transport instanceof TailcatTransport) {
    attachRpcChannel(environmentId, () => transport.rpcStream(), lifetime.signal);
  }
  const diagnostics = window as Window & { __t3liteAssetStats?: typeof assetTransferStats };
  if (tailcat) diagnostics.__t3liteAssetStats = assetTransferStats;
  lifetime.signal.addEventListener(
    "abort",
    () => {
      settleLock();
      transport.close();
      if (current === session) {
        if (tailcat) delete diagnostics.__t3liteAssetStats;
        current = undefined;
        update("inactive");
      }
    },
    { once: true },
  );
  update("connecting");
  if ("serviceWorker" in navigator && window.isSecureContext) {
    navigator.serviceWorker.addEventListener(
      "message",
      (event) => {
        if (
          event.source !== navigator.serviceWorker.controller ||
          event.data?.type !== "t3lite:asset:v1" ||
          !event.ports[0]
        )
          return;
        const port = event.ports[0];
        const timeout = setTimeout(() => port.close(), 5000);
        port.onmessage = ({ data }) => {
          clearTimeout(timeout);
          if (data !== "start" || lifetime.signal.aborted) {
            port.close();
            return;
          }
          void serveRead(session, port, event.data.path, event.data.range);
        };
        port.postMessage({ type: "claim" });
      },
      { signal: lifetime.signal },
    );
    void installReader(lifetime.signal).catch(() => {
      /* Native GETs keep using the restricted HTTP route. */
    });
  }
  // The server leases one ephemeral identity per browser cookie. Prevent two
  // tabs from repeatedly revoking each other's active transfers on reconnect.
  if (tailcat && navigator.locks) {
    const signal = lifetime.signal;
    const waiting = setTimeout(() => {
      settleLock();
      if (!signal.aborted) update("relay");
    }, 500);
    void navigator.locks
      .request(`t3lite-assets:${environmentId}`, { signal }, async () => {
        clearTimeout(waiting);
        if (signal.aborted) return;
        const done = new Promise<void>((resolve) => {
          signal.addEventListener("abort", () => resolve(), { once: true });
        });
        transport.start();
        settleLock();
        await done;
      })
      .catch(() => {
        settleLock();
        clearTimeout(waiting);
        if (!signal.aborted) update("relay");
      });
  } else {
    transport.start();
    settleLock();
  }
  return () => lifetime.abort();
}

function attachAssetChannel(session: Session) {
  const { transport, lifetime, directReads } = session;
  dataChannel.attach(session.environmentId, {
    lifetime: lifetime.signal,
    accepts: ({ method, path }) =>
      method === "GET"
        ? /^\/api\/assets\/[^/?#]+\/[^/?#]+$/.test(path) ||
          (settings.VITE_RTC_SNAPSHOTS === "on" &&
            isSnapshotPath(path) &&
            transport instanceof TailcatTransport &&
            transport.canReadSnapshots())
        : /^\/api\/attachments\/upload\/[^/?#]+(?:\?[^#]*)?$/.test(path),
    waitMs: ({ method, body }) =>
      method === "GET" || (body?.size ?? 0) >= 256 * 1024 ? waitMs : 0,
    preferred: {
      isReady: () => transport.isReady(),
      async waitReady(timeout, signal) {
        await session.lockDecision;
        lifetime.signal.throwIfAborted();
        const ready = await transport.waitReady(timeout, signal);
        if (ready || settings.VITE_RTC_ASSET_WAIT_MS || !(transport instanceof TailcatTransport))
          return ready;
        const grace = transport.confirmationGraceMs();
        return grace > 0 && transport.waitReady(grace, signal);
      },
      request(input) {
        const route = transport instanceof TailcatTransport ? "8888" : "rtc";
        logDataRequest("selection", input, route);
        if (input.method === "GET" && input.path.startsWith("/api/assets/")) {
          directReads.begin(input.path, input.signal);
        }
        logDataRequest("dispatch", input, route);
        return transport.request(input);
      },
    },
    fallback: {
      async request(input) {
        if (input.method === "GET" && directReads.blocksRelay(input.path, input.headers.range))
          throw new Error("Direct transfer paused");
        logDataRequest("selection", input, "fallback");
        const response = await httpRequest(
          {
            ...input,
            headers: { ...input.headers, "X-T3lite-Relay": "1" },
          },
          "fallback",
        );
        if (response.ok && input.body) session.relaySent += input.body.size;
        return response;
      },
    },
  });
}

async function resumeDirect(session: Session, path: string, range: string, signal: AbortSignal) {
  const lifetime = session.lifetime.signal;
  const waiting = AbortSignal.any([signal, lifetime, AbortSignal.timeout(30000)]);
  waiting.throwIfAborted();
  if (!session.transport.isReady()) {
    await new Promise<void>((resolve, reject) => {
      const stop = subscribeAssetSession(() => {
        if (session.transport.isReady()) {
          stop();
          waiting.removeEventListener("abort", abort);
          resolve();
        }
      });
      const abort = () => {
        stop();
        reject(waiting.reason);
      };
      waiting.addEventListener("abort", abort, { once: true });
    });
  }
  waiting.throwIfAborted();
  const resumed = dataChannel.tryRead(session.environmentId, {
    method: "GET",
    path,
    headers: { range },
    signal,
  });
  if (!resumed) throw new Error("Direct transfer paused");
  return resumed;
}

// The page owns the RTCPeerConnection. A service worker can request one signed GET
// from its own tab; each pull permits at most one chunk across the MessagePort.
async function serveRead(session: Session, port: MessagePort, path: unknown, range: unknown) {
  if (
    typeof path !== "string" ||
    !/^\/api\/assets\/[^/?#]+\/[^/?#]+$/.test(path) ||
    (range && (typeof range !== "string" || !/^bytes=\d*-\d*$/.test(range)))
  ) {
    port.postMessage({ type: "relay" });
    port.close();
    return;
  }
  const controller = new AbortController();
  const { signal } = controller;
  const abort = () => controller.abort();
  const lifetime = session.lifetime.signal;
  lifetime.addEventListener("abort", abort, { once: true });
  let timer = setTimeout(abort, 30000);
  let reader: ReadableStreamDefaultReader<Uint8Array> | undefined;
  let pull: (() => void) | undefined;
  signal.addEventListener(
    "abort",
    () => {
      pull?.();
      void reader?.cancel().catch(() => {});
    },
    { once: true },
  );
  port.onmessage = ({ data }) => {
    if (data === "pull") pull?.();
    else if (data === "cancel") abort();
  };
  try {
    lifetime.throwIfAborted();
    const headers: Record<string, string> = typeof range === "string" && range ? { range } : {};
    const { response, route } = await dataChannel.request(session.environmentId, {
      method: "GET",
      path,
      headers,
      signal,
    });
    const selected: Record<string, string> = {};
    for (const key of [
      "content-type",
      "content-length",
      "content-range",
      "accept-ranges",
      "content-disposition",
      "content-security-policy",
      "x-content-type-options",
      "cache-control",
      "last-modified",
    ]) {
      const value = response.headers.get(key);
      if (value) selected[key] = value;
    }
    const body =
      route === "preferred"
        ? resumableBody(response, signal, (remaining, active) =>
            resumeDirect(session, path, remaining, active).finally(() =>
              session.directReads.end(active),
            ),
          )
        : response.body;
    reader = body?.getReader();
    port.postMessage({ type: "response", status: response.status, headers: selected });
    for (;;) {
      if (!reader) break;
      clearTimeout(timer);
      timer = setTimeout(abort, 90000);
      signal.throwIfAborted();
      await new Promise<void>((resolve) => {
        pull = resolve;
      });
      pull = undefined;
      signal.throwIfAborted();
      const chunk = await reader.read();
      signal.throwIfAborted();
      if (chunk.done) break;
      if (route === "fallback") session.relayReceived += chunk.value.byteLength;
      const bytes = chunk.value.slice();
      port.postMessage({ type: "chunk", bytes }, [bytes.buffer]);
    }
    port.postMessage({ type: "end" });
  } catch {
    port.postMessage({ type: "error" });
    abort();
  } finally {
    session.directReads.end(signal);
    clearTimeout(timer);
    lifetime.removeEventListener("abort", abort);
    port.close();
  }
}
