import type { ChannelRequest } from "@t3tools/client-runtime/connection/dataChannel";

export function transportDebugEnabled() {
  return import.meta.env.VITE_T3LITE_TRANSPORT_DEBUG === "1";
}

type Phase = "selection" | "dispatch";
type Operation = "upload" | "download" | "snapshot" | "rpc";
type Transport = "http" | "https" | "ws" | "wss" | "8888" | "8890" | "rtc";
type Route = "preferred" | "fallback" | "default";

// Only fixed categories and counts cross the console boundary. Dispatch is an
// attempt at the transport API, never an acknowledgement or a retry trigger.
export function logTransport(
  phase: Phase,
  operation: Operation,
  transport: Transport,
  route: Route,
  bytes?: number,
) {
  if (!transportDebugEnabled()) return;
  try {
    console.info(
      "[T3LiteTransport]",
      JSON.stringify({
        at: new Date().toISOString(),
        evidence: phase,
        operation,
        transport,
        route,
        ...(bytes !== undefined && Number.isSafeInteger(bytes) && bytes >= 0 ? { bytes } : {}),
      }),
    );
  } catch {
    // A console bridge must never interfere with a transfer.
  }
}

export function httpTransport(path: string | URL) {
  try {
    const { protocol } =
      typeof path === "string" ? new URL(path, globalThis.location?.origin) : path;
    if (protocol === "http:") return "http";
    if (protocol === "https:") return "https";
  } catch {
    // Leave URL validation to the original request.
  }
  return undefined;
}

export function logDataRequest(
  phase: Phase,
  input: ChannelRequest,
  route: "default" | "fallback" | "8888" | "rtc",
) {
  if (!transportDebugEnabled()) return;
  const direct = route === "8888" || route === "rtc";
  const transport = direct ? route : httpTransport(input.path);
  if (!transport) return;
  const operation =
    input.method === "POST"
      ? "upload"
      : input.path.startsWith("/api/orchestration/")
        ? "snapshot"
        : "download";
  logTransport(phase, operation, transport, direct ? "preferred" : route, input.body?.size);
}
