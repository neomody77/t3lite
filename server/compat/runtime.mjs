import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { fileURLToPath, pathToFileURL } from "node:url";
import { resolve } from "node:path";

// Resolve the exact dependencies the existing server owns, without a second install.
export const repo = fileURLToPath(new URL("../../", import.meta.url));
const require = createRequire(resolve(repo, "clients/web/package.json"));
export const load = (name) => import(pathToFileURL(require.resolve(name)).href);
export const Contracts = await import(pathToFileURL(resolve(repo, "packages/contracts/src/index.ts")).href);
export const [Effect, Layer, Schema, Stream, Queue, Fiber, RpcClient, RpcSerialization, Socket, Schedule] =
  await Promise.all([
    "effect/Effect", "effect/Layer", "effect/Schema", "effect/Stream", "effect/Queue",
    "effect/Fiber", "effect/rpc/RpcClient", "effect/rpc/RpcSerialization",
    "effect/socket/Socket", "effect/Schedule",
  ].map(load));

export const decodeJson = (schema, input) => Schema.decodeSync(Schema.toCodecJson(schema))(input);
export const encodeJson = (schema, input) => Schema.encodeSync(Schema.toCodecJson(schema))(input);

export function scrub(value) {
  if (Array.isArray(value)) return value.map(scrub);
  if (value && typeof value === "object") {
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [
      key,
      /(?:password|credential|ticket|authorization|cookie|secret|csrf|^token$|_token$)/i.test(key)
        ? "<redacted>" : scrub(item),
    ]));
  }
  if (typeof value === "string") {
    return value.replace(/([?&](?:wsTicket|ticket|token)=)[^&#\s]+/gi, "$1<redacted>")
      .replace(/Bearer\s+[^\s"']+/gi, "Bearer <redacted>");
  }
  return value;
}

export function makeHttp(baseUrl, report, { bootstrapToken, bearerToken } = {}) {
  let cookie;
  const request = async (label, route, schema, { method = "GET", body, requestSchema, sensitive = false, authenticated = true } = {}) => {
    const headers = { "x-t3-orchestration-protocol": "2" };
    if (authenticated && cookie) headers.cookie = cookie;
    if (authenticated && bearerToken) headers.authorization = `Bearer ${bearerToken}`;
    if (body !== undefined) headers["content-type"] = "application/json";
    const response = await fetch(new URL(route, baseUrl), {
      method,
      headers,
      redirect: "error",
      signal: AbortSignal.timeout(30_000),
      ...(body === undefined ? {} : { body: JSON.stringify(requestSchema ? encodeJson(requestSchema, body) : body) }),
    });
    const text = await response.text();
    let raw;
    try { raw = JSON.parse(text); } catch { throw new Error(`${label}: HTTP ${response.status} returned non-JSON (${text.slice(0, 100)})`); }
    const entry = { label, transport: "http", method, route, status: response.status, raw: sensitive ? "<redacted auth response>" : scrub(raw) };
    report.observations.push(entry);
    assert.equal(response.status, 200, `${label}: unexpected HTTP status ${response.status}: ${JSON.stringify(scrub(raw))}`);
    const result = decodeJson(schema, raw);
    entry.decodedByExistingContract = true;
    const cookies = response.headers.getSetCookie();
    if (cookies.length) cookie = cookies.map((part) => part.split(";", 1)[0]).join("; ");
    return result;
  };
  return {
    request,
    async authenticate() {
      const descriptor = await request("environment descriptor", "/.well-known/t3/environment", Contracts.ExecutionEnvironmentDescriptor, { authenticated: false });
      assert.equal(descriptor.orchestrationProtocolVersion, 2, "Go server must advertise orchestration v2");
      const initial = await request("new connection auth session", "/api/auth/session", Contracts.AuthSessionState, { authenticated: false });
      if (!initial.authenticated && bootstrapToken) {
        const field = Object.keys(Contracts.AuthBrowserSessionRequest.fields)[0];
        const input = decodeJson(Contracts.AuthBrowserSessionRequest, { [field]: bootstrapToken });
        await request("browser session bootstrap", "/api/auth/browser-session", Contracts.AuthBrowserSessionResult, {
          method: "POST", body: input, requestSchema: Contracts.AuthBrowserSessionRequest, sensitive: true,
        });
      }
      const session = await request("authenticated session", "/api/auth/session", Contracts.AuthSessionState);
      assert.equal(session.authenticated, true, "Set COMPAT_BOOTSTRAP_TOKEN or COMPAT_BEARER_TOKEN for this isolated server");
      return descriptor;
    },
    async socketUrl() {
      const ticket = await request("fresh RPC ticket", "/api/auth/websocket-ticket", Contracts.AuthWebSocketTicketResult, { method: "POST", sensitive: true });
      const { value } = await load("effect/Redacted");
      const url = new URL("/ws", baseUrl);
      url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
      url.searchParams.set("wsTicket", value(ticket.ticket));
      url.searchParams.set("orchestrationProtocol", "2");
      return url.href;
    },
  };
}

export async function withSession(socketUrl, report, body) {
  const constructor = (url, protocols) => {
    const socket = new WebSocket(url, protocols);
    const send = socket.send.bind(socket);
    socket.send = (data) => {
      record("out", data);
      return send(data);
    };
    socket.addEventListener("message", (event) => record("in", event.data));
    function record(direction, data) {
      try {
        report.frames.push({ direction, data: scrub(JSON.parse(data)) });
      } catch {
        report.frames.push({ direction, data: "<non-JSON frame>" });
      }
    }
    return socket;
  };
  const socketLayer = Socket.layerWebSocket(socketUrl).pipe(
    Layer.provide(Layer.succeed(Socket.WebSocketConstructor, constructor)),
  );
  const protocolLayer = Layer.effect(RpcClient.Protocol, RpcClient.makeProtocolSocket({
    retryTransientErrors: false,
    retryPolicy: Schedule.recurs(0),
  })).pipe(Layer.provide(Layer.mergeAll(socketLayer, RpcSerialization.layerJson)));
  return Effect.runPromise(Effect.scoped(Effect.gen(function* () {
    const client = yield* RpcClient.make(Contracts.WsRpcGroup);
    const rpc = (tag, rawInput = {}) => Effect.gen(function* () {
      const contract = Contracts.WsRpcGroup.requests.get(tag);
      assert.ok(contract, `Unknown RPC ${tag}`);
      const input = decodeJson(contract.payloadSchema, rawInput);
      const value = yield* client[tag](input);
      report.observations.push({ label: tag, transport: "rpc", input: scrub(rawInput), decodedByExistingContract: true });
      return value;
    });
    const subscribe = (tag, rawInput = {}) => Effect.gen(function* () {
      const contract = Contracts.WsRpcGroup.requests.get(tag);
      assert.ok(contract, `Unknown subscription ${tag}`);
      const input = decodeJson(contract.payloadSchema, rawInput);
      const queue = yield* Queue.unbounded();
      const values = [];
      const consume = client[tag](input).pipe(Stream.runForEach((value) => Effect.gen(function* () {
        values.push(value);
        report.observations.push({ label: tag, transport: "rpc-stream", kind: value.kind ?? value.type, decodedByExistingContract: true });
        yield* Queue.offer(queue, { value });
      })), Effect.matchCauseEffect({
        onFailure: (cause) => Queue.offer(queue, { cause }),
        onSuccess: () => Queue.offer(queue, { done: true }),
      }));
      const fiber = yield* Effect.forkScoped(consume);
      return {
        values,
        stop: Fiber.interrupt(fiber),
        wait: (predicate) => Effect.gen(function* () {
          while (true) {
            const item = yield* Queue.take(queue);
            if (item.cause) return yield* Effect.failCause(item.cause);
            assert.ok(!item.done, `${tag} ended before the expected event`);
            if (predicate(item.value)) return item.value;
          }
        }),
      };
    });
    return yield* body({ client, rpc, subscribe });
  })).pipe(Effect.provide(protocolLayer), Effect.timeout(report.rpcDeadline ?? "60 seconds")));
}
