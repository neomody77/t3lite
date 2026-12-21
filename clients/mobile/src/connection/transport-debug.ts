import type { PreparedConnection } from "@t3tools/client-runtime/connection";
import type { TailcatPath } from "../../modules/t3-tailcat";

export const transportDebugEnabled = process.env.EXPO_PUBLIC_T3LITE_TRANSPORT_DEBUG === "1";

type Lease = NonNullable<PreparedConnection["closeTransport"]>;
type Probe = { valid: () => boolean; path: () => Promise<TailcatPath> };
// The transport adapter transfers the exact close effect to the prepared connection.
// A warm or losing candidate alone is never evidence of the active route.
export const tailcatProbes = transportDebugEnabled ? new WeakMap<Lease, Probe>() : undefined;

type Activity = {
  readonly currentState: string | null | undefined;
  addEventListener(event: "change", listener: (state: string) => void): { remove(): void };
};

function protocol(url: string) {
  if (url.startsWith("https:")) return "https";
  if (url.startsWith("http:")) return "http";
  if (url.startsWith("wss:")) return "wss";
  if (url.startsWith("ws:")) return "ws";
  return "unknown";
}

function log(event: object) {
  console.info(`[T3LiteTransport] ${JSON.stringify({ at: Date.now(), ...event })}`);
}

type RouteConnection = Pick<PreparedConnection, "httpBaseUrl" | "socketUrl" | "closeTransport">;
const observers = new WeakMap<RouteConnection, { id: number; sample?: () => void }>();
let nextId = 0;

function observer(connection: RouteConnection) {
  let entry = observers.get(connection);
  if (!entry) {
    entry = { id: ++nextId };
    observers.set(connection, entry);
  }
  return entry;
}

// Correlate only within this app process. Never use an environment ID or lease as a log key.
export function commandSent(
  connection: RouteConnection,
  operation: "message" | "steer" | "promote" | "stop",
  probes = tailcatProbes,
) {
  if (!probes || !["message", "steer", "promote", "stop"].includes(operation)) return;
  const entry = observer(connection);
  const lease = connection.closeTransport;
  log({
    event: "rpc-dispatch",
    connection: entry.id,
    operation,
    route: lease ? (probes.has(lease) ? "native-tailcat" : "unknown") : "http-ws",
    socket: protocol(connection.socketUrl),
  });
  entry.sample?.();
}

export function observeTransport(
  connection: RouteConnection,
  activity: Activity,
  probes = tailcatProbes,
) {
  if (!probes) return () => {};
  const entry = observer(connection);
  const probe = connection.closeTransport && probes.get(connection.closeTransport);
  const route = probe ? "native-tailcat" : connection.closeTransport ? "unknown" : "http-ws";
  log({
    event: "connected",
    connection: entry.id,
    route,
    http: protocol(connection.httpBaseUrl),
    socket: protocol(connection.socketUrl),
  });
  const stop = () => log({ event: "observation-ended", connection: entry.id, route });
  if (!probe) return stop;

  // path() performs a DiscoPing. Never overlap calls or keep a timer in the background.
  let timer: ReturnType<typeof setTimeout> | undefined;
  let epoch = 0;
  let running = false;
  let active = false;
  let lastSample = -Infinity;
  let previous: TailcatPath["kind"] | undefined;
  async function sample() {
    if (!active || running || !probe?.valid()) return;
    clearTimeout(timer);
    lastSample = Date.now();
    running = true;
    const started = Date.now();
    const current = epoch;
    let kind: TailcatPath["kind"] = "unknown";
    let latencyMs: number | undefined;
    try {
      const path = await probe.path();
      if (path.kind === "direct" || path.kind === "relay") kind = path.kind;
      if (
        typeof path.latencyMs === "number" &&
        Number.isFinite(path.latencyMs) &&
        path.latencyMs >= 0
      ) {
        latencyMs = Math.round(path.latencyMs);
      }
    } catch {
      // Native failures can contain addresses and credentials.
    }
    running = false;
    if (!active || !probe.valid()) return;
    if (epoch === current) {
      log({
        event: "tailcat-probe",
        connection: entry.id,
        kind,
        previous,
        latencyMs,
        elapsedMs: Math.max(0, Date.now() - started),
      });
      previous = kind;
    }
    timer = setTimeout(() => void sample(), 30_000);
  }
  function change(state: string) {
    if (active === (state === "active")) return;
    active = state === "active";
    epoch++;
    clearTimeout(timer);
    if (active) void sample();
  }
  const onDispatch = () => {
    if (Date.now() - lastSample >= 5000) void sample();
  };
  entry.sample = onDispatch;
  const subscription = activity.addEventListener("change", change);
  change(activity.currentState ?? "unknown");
  return () => {
    if (entry.sample === onDispatch) delete entry.sample;
    subscription.remove();
    change("inactive");
    stop();
  };
}
