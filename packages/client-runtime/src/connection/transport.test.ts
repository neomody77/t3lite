import {
  DEFAULT_SERVER_SETTINGS,
  EnvironmentId,
  ORCHESTRATION_PROTOCOL_VERSION,
  ServerConfig,
  WS_METHODS,
} from "@t3tools/contracts";
import { describe, expect, it } from "@effect/vitest";
import * as Effect from "effect/Effect";
import * as Random from "effect/Random";
import * as SubscriptionRef from "effect/SubscriptionRef";
import * as TestClock from "effect/testing/TestClock";
import * as Layer from "effect/Layer";
import * as Option from "effect/Option";
import * as Schema from "effect/Schema";
import * as Stream from "effect/Stream";
import * as Socket from "effect/socket/Socket";

import * as Authorization from "../authorization/service.ts";
import * as TokenStore from "../authorization/tokenStore.ts";
import * as Capabilities from "../platform/capabilities.ts";
import * as ManagedRelay from "../relay/managedRelay.ts";
import * as RpcHttp from "../rpc/http.ts";
import * as RpcSession from "../rpc/session.ts";
import { resolveAssetUrl } from "../state/assets.ts";
import { fetchEnvironmentSessionState } from "../state/session.ts";
import {
  BearerConnectionCredential,
  BearerConnectionProfile,
  DpopConnectionCredential,
  TailcatConnectionProfile,
} from "./catalog.ts";
import * as Credentials from "./credentialStore.ts";
import * as Driver from "./driver.ts";
import { BearerConnectionTarget } from "./model.ts";
import * as Profiles from "./profileStore.ts";
import * as Resolver from "./resolver.ts";
import * as Connectivity from "./connectivity.ts";
import * as Supervisor from "./supervisor.ts";
import * as Wakeups from "./wakeups.ts";

const ENVIRONMENT_ID = EnvironmentId.make("transport-environment");
const DESCRIPTOR = {
  environmentId: ENVIRONMENT_ID,
  label: "Transport host",
  platform: { os: "linux" as const, arch: "x64" as const },
  serverVersion: "0.0.0-test",
  orchestrationProtocolVersion: ORCHESTRATION_PROTOCOL_VERSION,
  capabilities: { repositoryIdentity: true },
};
const AUTH = {
  policy: "remote-reachable",
  bootstrapMethods: ["one-time-token"],
  sessionMethods: ["bearer-access-token", "dpop-access-token"],
  sessionCookieName: "t3_session",
} as const;
const CONFIG = Schema.encodeSync(ServerConfig)({
  environment: DESCRIPTOR,
  auth: AUTH,
  cwd: "/workspace",
  keybindingsConfigPath: "/workspace/keybindings.json",
  keybindings: [],
  issues: [],
  providers: [],
  availableEditors: [],
  observability: {
    logsDirectoryPath: "/logs",
    localTracingEnabled: false,
    otlpTracesEnabled: false,
    otlpMetricsEnabled: false,
    otlpLogsEnabled: false,
  },
  settings: DEFAULT_SERVER_SETTINGS,
});
const FILES = {
  parentPath: "/workspace",
  entries: [{ name: "hello.txt", fullPath: "/workspace/hello.txt" }],
};
const UPLOAD = {
  attachmentId: "attachment-1",
  relativeUrl: "/api/attachments/upload/signed-upload.ticket",
  expiresAt: Number.MAX_SAFE_INTEGER,
};
const RpcRequest = Schema.TaggedStruct("Request", {
  id: Schema.Union([Schema.String, Schema.Number]),
  tag: Schema.String,
  payload: Schema.Unknown,
});
const decodeFrame = Schema.decodeUnknownSync(Schema.fromJsonString(Schema.Unknown));
const isRequest = Schema.is(RpcRequest);

// Only the physical socket is replaced: production session, serialization and RPC schemas run.
class TransportSocket extends EventTarget {
  readyState = 0;
  readonly requests: Array<typeof RpcRequest.Type> = [];

  readonly url: string;

  constructor(url: string) {
    super();
    this.url = url;
    queueMicrotask(() => {
      this.readyState = 1;
      this.dispatchEvent(new Event("open"));
    });
  }

  send(data: string) {
    const request = decodeFrame(data);
    if (!isRequest(request)) return;
    this.requests.push(request);
    let reply: object;
    switch (request.tag) {
      case WS_METHODS.subscribeServerConfig:
        reply = {
          _tag: "Chunk",
          requestId: request.id,
          values: [{ version: 1, type: "snapshot", config: CONFIG }],
        };
        break;
      case WS_METHODS.subscribeTerminalMetadata:
        reply = {
          _tag: "Chunk",
          requestId: request.id,
          values: [{ type: "snapshot", terminals: [] }],
        };
        break;
      case WS_METHODS.filesystemBrowse:
      case WS_METHODS.attachmentsCreateUploadUrl:
        reply = {
          _tag: "Exit",
          requestId: request.id,
          exit: {
            _tag: "Success",
            value: request.tag === WS_METHODS.filesystemBrowse ? FILES : UPLOAD,
          },
        };
        break;
      default:
        throw new Error(`Unexpected RPC: ${request.tag}`);
    }
    queueMicrotask(() =>
      this.dispatchEvent(new MessageEvent("message", { data: JSON.stringify(reply) })),
    );
  }

  close() {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.dispatchEvent(Object.assign(new Event("close"), { code: 1000, reason: "" }));
  }
}

describe("connection transport adapter", () => {
  it.effect.each([false, true])(
    "recovers transport loss with connectivity still online (suspend=%s)",
    (suspend) =>
      Effect.gen(function* () {
        const origin = "http://127.0.0.1:42391";
        const target = new BearerConnectionTarget({
          connectionId: "transport-recovery",
          environmentId: ENVIRONMENT_ID,
          label: DESCRIPTOR.label,
        });
        const profile = new TailcatConnectionProfile({
          connectionId: target.connectionId,
          environmentId: target.environmentId,
          label: target.label,
          remotePort: 3773,
        });
        const activity =
          yield* SubscriptionRef.make<Capabilities.ConnectionActivityStatus>("active");
        const calls: string[] = [];
        const sockets: TransportSocket[] = [];
        let dropped = false;
        let opens = 0;
        let closes = 0;
        const dependencies = Layer.mergeAll(
          RpcHttp.layerRemoteHttpClient(async (input) => {
            const path = new URL(String(input)).pathname;
            calls.push(path);
            if (dropped) return new Response(null, { status: 503 });
            switch (path) {
              case "/.well-known/t3/environment":
                return Response.json(DESCRIPTOR);
              case "/api/auth/websocket-ticket/rpc":
                return Response.json({
                  ticket: "rpc-ticket",
                  expiresAt: "2099-01-01T00:00:00.000Z",
                });
              default:
                throw new Error(`Unexpected HTTP endpoint: ${path}`);
            }
          }),
          Layer.mock(ManagedRelay.ManagedRelayClient)({ relayUrl: "https://unused.example.test" }),
          Layer.mock(ManagedRelay.ManagedRelayDpopSigner)({}),
          Layer.mock(Capabilities.CloudSession)({}),
          Layer.mock(Capabilities.RelayDeviceIdentity)({}),
          Layer.mock(TokenStore.RemoteDpopAccessTokenStore)({}),
          Layer.mock(Profiles.ConnectionProfileStore)({}),
          Layer.mock(Capabilities.SshEnvironmentGateway)({}),
          Layer.mock(Capabilities.PrimaryEnvironmentAuth)({}),
          Layer.mock(Credentials.ConnectionCredentialStore)({
            get: () =>
              Effect.succeedSome(new BearerConnectionCredential({ token: "recovery-test-token" })),
          }),
          Layer.succeed(Capabilities.TailcatGateway, {
            open: () =>
              Effect.sync(() => {
                opens++;
                return {
                  httpBaseUrl: origin,
                  close: Effect.sync(() => {
                    closes++;
                  }),
                };
              }),
            saveAddress: () => Effect.void,
            removeAddress: () => Effect.void,
          }),
          Layer.succeed(Socket.WebSocketConstructor, (url) => {
            const socket = new TransportSocket(url);
            sockets.push(socket);
            return socket as unknown as WebSocket;
          }),
          Layer.succeed(Connectivity.Connectivity, {
            status: Effect.succeed("online" as const),
            changes: Stream.never,
          }),
          Layer.succeed(Wakeups.ConnectionWakeups, { changes: Stream.never }),
          Layer.succeed(Capabilities.ClientPresentation, { metadata: { surface: "mobile" } }),
          Layer.succeed(Capabilities.ConnectionActivity, {
            status: SubscriptionRef.get(activity),
            changes: SubscriptionRef.changes(activity),
          }),
          Layer.succeed(Random.Random, {
            nextDoubleUnsafe: () => 1 - Number.EPSILON,
            nextIntUnsafe: () => 0,
          }),
        );
        const authorization = Authorization.layer.pipe(Layer.provide(dependencies));
        const resolver = Resolver.layer.pipe(
          Layer.provide(Layer.merge(dependencies, authorization)),
        );
        const driver = Driver.layer.pipe(
          Layer.provide(
            Layer.mergeAll(
              dependencies,
              authorization,
              resolver,
              RpcSession.layer({}).pipe(Layer.provide(dependencies)),
            ),
          ),
        );
        yield* Effect.gen(function* () {
          const supervisor = yield* Supervisor.make(
            { target, profile: Option.some(profile), enabled: true },
            {
              initiallyDesired: true,
            },
          );
          const awaitPhase = (phase: "connected" | "backoff" | "offline") =>
            SubscriptionRef.changes(supervisor.state).pipe(
              Stream.filter((state) => state.phase === phase),
              Stream.runHead,
            );
          yield* awaitPhase("connected");
          const initialCalls = calls.length;
          dropped = true;
          sockets[0]!.close();
          yield* awaitPhase("backoff");
          yield* TestClock.adjust("10 seconds");
          const callsDuringDrop = calls.length;
          if (suspend) {
            yield* SubscriptionRef.set(activity, "suspended");
            yield* awaitPhase("offline");
          }
          dropped = false;
          if (suspend) {
            const pausedCalls = calls.length;
            yield* supervisor.retryNow;
            yield* TestClock.adjust("10 seconds");
            expect(calls).toHaveLength(pausedCalls);
            yield* SubscriptionRef.set(activity, "active");
          }
          yield* TestClock.adjust("10 seconds");
          expect(callsDuringDrop).toBeGreaterThan(initialCalls);
          expect(calls.length).toBeGreaterThan(callsDuringDrop);
          yield* awaitPhase("connected");
          expect(yield* SubscriptionRef.get(supervisor.state)).toMatchObject({
            phase: "connected",
            network: "online",
            generation: 2,
          });
          expect(sockets).toHaveLength(2);
          expect(sockets[0]!.readyState).toBe(3);
          expect(sockets[1]!.requests.map((request) => request.tag)).toEqual([
            WS_METHODS.subscribeServerConfig,
          ]);
          const live = Option.getOrThrow(yield* SubscriptionRef.get(supervisor.session));
          expect(
            yield* live.client[WS_METHODS.filesystemBrowse]({ partialPath: "/workspace/" }),
          ).toEqual(FILES);
          const healthyOpens = opens;
          yield* supervisor.retryNow;
          yield* TestClock.adjust("1 millis");
          expect(opens).toBe(healthyOpens);
          expect(sockets).toHaveLength(2);
        }).pipe(Effect.provide(Layer.mergeAll(dependencies, driver)), Effect.scoped);
        expect(closes).toBe(opens);
        expect(sockets.every((socket) => socket.readyState === 3)).toBe(true);
      }),
  );

  it.effect.each([
    { route: "direct", auth: "Bearer" },
    { route: "tailcat", auth: "Bearer" },
    { route: "direct", auth: "Dpop" },
    { route: "tailcat", auth: "Dpop" },
    { route: "web-without-native", auth: "Bearer" },
  ] as const)(
    "uses the same RPC streams, filetree and attachment APIs over $route/$auth",
    ({ route, auth }) =>
      Effect.gen(function* () {
        const origin =
          route === "tailcat" ? "http://127.0.0.1:42391" : "https://direct.example.test";
        const connectionId = `${route}:${ENVIRONMENT_ID}`;
        const profileInput = {
          connectionId,
          environmentId: ENVIRONMENT_ID,
          label: DESCRIPTOR.label,
        };
        const target = new BearerConnectionTarget(profileInput);
        const profile =
          route === "tailcat"
            ? new TailcatConnectionProfile({ ...profileInput, remotePort: 3773 })
            : new BearerConnectionProfile({
                ...profileInput,
                httpBaseUrl: origin,
                wsBaseUrl: origin.replace("https:", "wss:"),
              });
        const calls: Array<{ url: string; headers: Headers; method: string; body: unknown }> = [];
        const sockets: TransportSocket[] = [];
        const proofs: ManagedRelay.ManagedRelayDpopProofInput[] = [];
        let opens = 0;
        let closes = 0;
        const fetchFn: typeof fetch = async (input, init) => {
          const url = new URL(String(input));
          calls.push({
            url: url.href,
            headers: new Headers(init?.headers),
            method: init?.method ?? "GET",
            body: init?.body,
          });
          expect(url.origin).toBe(origin);
          switch (url.pathname) {
            case "/.well-known/t3/environment":
              return Response.json(DESCRIPTOR);
            case "/api/auth/websocket-ticket/rpc":
              return Response.json({ ticket: "rpc-ticket", expiresAt: "2099-01-01T00:00:00.000Z" });
            case "/api/auth/session":
              return Response.json({ authenticated: true, auth: AUTH, scopes: [] });
            case UPLOAD.relativeUrl:
              return new Response(null, { status: 204 });
            default:
              throw new Error(`Unexpected HTTP endpoint: ${url.pathname}`);
          }
        };
        const signer = ManagedRelay.ManagedRelayDpopSigner.of({
          thumbprint: Effect.succeed("test-key"),
          createProof: (input) =>
            Effect.sync(() => {
              proofs.push(input);
              return "signed-proof";
            }),
        });
        const dependencies = Layer.mergeAll(
          RpcHttp.layerRemoteHttpClient(fetchFn),
          Layer.mock(ManagedRelay.ManagedRelayClient)({ relayUrl: "https://unused.example.test" }),
          Layer.succeed(ManagedRelay.ManagedRelayDpopSigner, signer),
          Layer.mock(Capabilities.CloudSession)({}),
          Layer.mock(Capabilities.RelayDeviceIdentity)({}),
          Layer.mock(TokenStore.RemoteDpopAccessTokenStore)({}),
          Layer.mock(Profiles.ConnectionProfileStore)({}),
          Layer.mock(Capabilities.SshEnvironmentGateway)({}),
          Layer.mock(Capabilities.PrimaryEnvironmentAuth)({}),
          Layer.succeed(Capabilities.ClientPresentation, {
            metadata: { surface: route === "web-without-native" ? "web" : "mobile" },
          }),
          Layer.mock(Credentials.ConnectionCredentialStore)({
            get: () =>
              Effect.succeedSome(
                auth === "Bearer"
                  ? new BearerConnectionCredential({ token: "test-token" })
                  : new DpopConnectionCredential({
                      accessToken: "test-token",
                      expiresAtEpochMs: Number.MAX_SAFE_INTEGER,
                    }),
              ),
          }),
          route === "web-without-native"
            ? Layer.empty
            : Layer.succeed(Capabilities.TailcatGateway, {
                open: () =>
                  Effect.sync(() => {
                    opens++;
                    return {
                      httpBaseUrl: origin,
                      close: Effect.sync(() => {
                        closes++;
                      }),
                    };
                  }),
                saveAddress: () => Effect.void,
                removeAddress: () => Effect.void,
              }),
          Layer.succeed(Socket.WebSocketConstructor, (url) => {
            const socket = new TransportSocket(url);
            sockets.push(socket);
            return socket as unknown as WebSocket;
          }),
        );
        const authorization = Authorization.layer.pipe(Layer.provide(dependencies));
        const resolver = Resolver.layer.pipe(
          Layer.provide(Layer.merge(dependencies, authorization)),
        );
        const driverLayer = Driver.layer.pipe(
          Layer.provide(
            Layer.mergeAll(
              dependencies,
              authorization,
              resolver,
              RpcSession.layer({}).pipe(Layer.provide(dependencies)),
            ),
          ),
        );
        yield* Effect.gen(function* () {
          const baseDriver = yield* Driver.ConnectionDriver;
          const driver = yield* baseDriver.forEnvironment!();
          const activity = yield* Capabilities.ConnectionActivity;
          expect(yield* activity.status).toBe("active");
          const browserTailcatProfile = new TailcatConnectionProfile({
            ...profileInput,
            connectionId: "unavailable-tailcat",
            remotePort: 3773,
          });
          const lease = yield* driver.connect(
            route === "web-without-native"
              ? {
                  target: new BearerConnectionTarget({
                    ...profileInput,
                    connectionId: browserTailcatProfile.connectionId,
                  }),
                  profile: Option.some(browserTailcatProfile),
                  enabled: true,
                  alternateRoutes: [{ target, profile: Option.some(profile) }],
                }
              : { target, profile: Option.some(profile), enabled: true },
            () => Effect.void,
          );
          const socket = sockets[0]!;
          const socketUrl = new URL(socket.url);
          expect(socketUrl.origin).toBe(origin.replace(/^http/, "ws"));
          expect(socketUrl.pathname).toBe("/ws");
          expect(socketUrl.searchParams.get("wsTicket")).toBe("rpc-ticket");
          expect(socketUrl.searchParams.get("orchestrationProtocol")).not.toBeNull();
          expect(socketUrl.searchParams.get("dpop")).toBe(auth === "Dpop" ? "signed-proof" : null);
          expect(
            yield* lease.session.client[WS_METHODS.filesystemBrowse]({
              partialPath: "/workspace/",
            }),
          ).toEqual(FILES);
          expect(
            yield* lease.session.client[WS_METHODS.subscribeTerminalMetadata]({}).pipe(
              Stream.take(1),
              Stream.runCollect,
            ),
          ).toEqual([{ type: "snapshot", terminals: [] }]);
          const upload = yield* lease.session.client[WS_METHODS.attachmentsCreateUploadUrl]({
            type: "file",
            name: "hello.txt",
            mimeType: "text/plain",
            sizeBytes: 5,
          });
          const uploadUrl = resolveAssetUrl(lease.prepared.httpBaseUrl, upload.relativeUrl)!;
          const uploaded = yield* Effect.promise(() =>
            fetchFn(uploadUrl, {
              method: "POST",
              headers: { "content-type": "text/plain" },
              body: "hello",
            }),
          );
          expect(uploaded.status).toBe(204);
          const remoteAuthorization = yield* Authorization.RemoteEnvironmentAuthorization;
          expect(
            (yield* fetchEnvironmentSessionState({
              prepared: lease.prepared,
              signer: Option.some(signer),
              remoteAuthorization: Option.some(remoteAuthorization),
            })).authenticated,
          ).toBe(true);
          const authenticated = calls.filter((call) => call.url.includes("/api/auth/"));
          expect(authenticated).toHaveLength(3);
          for (const call of authenticated) {
            expect(call.headers.get("authorization")).toBe(
              `${auth === "Dpop" ? "DPoP" : "Bearer"} test-token`,
            );
            expect(call.headers.get("dpop")).toBe(auth === "Dpop" ? "signed-proof" : null);
          }
          expect(calls.find((call) => call.url === uploadUrl)).toMatchObject({
            method: "POST",
            body: "hello",
          });
          expect(calls.find((call) => call.url === uploadUrl)?.headers.get("content-type")).toBe(
            "text/plain",
          );
          expect(socket.requests.map((request) => request.tag)).toEqual([
            WS_METHODS.subscribeServerConfig,
            WS_METHODS.filesystemBrowse,
            WS_METHODS.subscribeTerminalMetadata,
            WS_METHODS.attachmentsCreateUploadUrl,
          ]);
          for (const proof of proofs) expect(new URL(proof.url).origin).toBe(origin);
          expect(closes).toBe(0);
        }).pipe(
          Effect.provide(Layer.mergeAll(dependencies, authorization, driverLayer)),
          Effect.scoped,
        );
        expect(opens).toBe(route === "tailcat" ? 2 : 0);
        expect(closes).toBe(opens);
        expect(sockets[0]?.readyState).toBe(3);
      }),
  );
});
