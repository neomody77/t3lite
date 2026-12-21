import {
  CLIENT_CAPABILITIES_QUERY_PARAM,
  SETTINGS_SECRET_REFERENCES_CAPABILITY,
} from "@t3tools/contracts";
import type { PreparedConnection } from "@t3tools/client-runtime/connection";
import type * as Socket from "effect/socket/Socket";
import { logTransport, transportDebugEnabled } from "./transportDebug";
import { makeStreamSocketConstructor, type MessageStream } from "./streamSocket";

type Opener = (signal: AbortSignal) => Promise<MessageStream>;
const sources = new Map<string, () => Opener | undefined>();

export function attachRpcChannel(
  environmentId: string,
  source: () => Opener | undefined,
  lifetime: AbortSignal,
) {
  lifetime.throwIfAborted();
  sources.set(environmentId, source);
  lifetime.addEventListener(
    "abort",
    () => {
      if (sources.get(environmentId) === source) sources.delete(environmentId);
    },
    { once: true },
  );
}

// Only the browser's primary cookie session can reuse its already authenticated peer.
// An unrecognized URL or authentication scheme must use the original WebSocket handshake.
export function selectRpcWebSocket(connection: PreparedConnection, lifetime: AbortSignal) {
  if (connection.target._tag !== "PrimaryConnectionTarget" || connection.httpAuthorization !== null)
    return;
  const source = sources.get(connection.environmentId);
  if (!source) return;
  const url = new URL(connection.socketUrl);
  if (
    url.origin !== location.origin.replace(/^http/, "ws") ||
    url.pathname !== "/ws" ||
    url.href !== url.origin + url.pathname + url.search ||
    new URL(connection.httpBaseUrl).origin !== location.origin ||
    url.searchParams.getAll("orchestrationProtocol").join(",") !== "2"
  )
    return;
  for (const key of url.searchParams.keys()) {
    if (
      key === CLIENT_CAPABILITIES_QUERY_PARAM &&
      url.searchParams.getAll(key).join(",") === SETTINGS_SECRET_REFERENCES_CAPABILITY
    )
      continue;
    if (
      !["clientSurface", "clientAppVersion", "connectionMethod", "orchestrationProtocol"].includes(
        key,
      )
    )
      return;
  }
  const open = source();
  if (!open) return;
  logTransport("selection", "rpc", "8890", "preferred");
  return makeStreamSocketConstructor((signal) => open(AbortSignal.any([signal, lifetime])), {
    maxBytes: 32 << 20,
    onWrite: (bytes) => logTransport("dispatch", "rpc", "8890", "preferred", bytes),
  });
}

// Keep the injected handshake and socket lifetime. Only wrap this RPC socket,
// leaving other WebSockets (including signaling) untouched.
export function debugRpcSelector(construct: typeof Socket.WebSocketConstructor.Service) {
  return (connection: PreparedConnection, lifetime: AbortSignal) => {
    const preferred = selectRpcWebSocket(connection, lifetime);
    if (preferred || !transportDebugEnabled()) return preferred;
    const route = sources.has(connection.environmentId) ? "fallback" : "default";
    const protocol = new URL(connection.socketUrl).protocol;
    if (protocol !== "ws:" && protocol !== "wss:") return;
    const transport = protocol === "wss:" ? "wss" : "ws";
    logTransport("selection", "rpc", transport, route);
    const observed: typeof Socket.WebSocketConstructor.Service = (url, options) => {
      const socket = construct(url, options);
      return {
        get readyState() {
          return socket.readyState;
        },
        addEventListener: socket.addEventListener.bind(socket),
        removeEventListener: socket.removeEventListener.bind(socket),
        close: socket.close.bind(socket),
        send(data) {
          if (socket.readyState === 1) {
            const bytes =
              typeof data === "string"
                ? new TextEncoder().encode(data).byteLength
                : data.byteLength;
            logTransport("dispatch", "rpc", transport, route, bytes);
          }
          socket.send(data);
        },
      };
    };
    return observed;
  };
}
