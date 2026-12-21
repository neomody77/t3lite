import { EnvironmentId } from "@t3tools/contracts";
import { describe, expect, it } from "@effect/vitest";
import * as Deferred from "effect/Deferred";
import * as Fiber from "effect/Fiber";
import * as Scope from "effect/Scope";
import * as Stream from "effect/Stream";
import * as Exit from "effect/Exit";
import * as TestClock from "effect/testing/TestClock";
import * as Effect from "effect/Effect";
import * as Layer from "effect/Layer";
import * as Option from "effect/Option";
import * as Ref from "effect/Ref";
import * as FetchHttpClient from "effect/http/FetchHttpClient";

import * as RemoteEnvironmentAuthorization from "../authorization/service.ts";
import * as RpcSession from "../rpc/session.ts";
import {
  BearerConnectionProfile,
  TailcatConnectionProfile,
  type ConnectionCatalogEntry,
} from "./catalog.ts";
import * as ConnectionDriver from "./driver.ts";
import {
  BearerConnectionTarget,
  ConnectionTransientError,
  SshConnectionTarget,
  type PreparedConnection,
} from "./model.ts";
import * as ConnectionResolver from "./resolver.ts";

const sshTarget = (connectionId: string) =>
  new SshConnectionTarget({
    environmentId: EnvironmentId.make("environment-1"),
    label: "Test environment",
    connectionId,
  });

const ENTRY: ConnectionCatalogEntry = {
  target: sshTarget("ssh-first"),
  profile: Option.none(),
  enabled: true,
  alternateRoutes: [{ target: sshTarget("ssh-second"), profile: Option.none() }],
};

const MULTIPATH_ENVIRONMENT = EnvironmentId.make("multipath-environment");
const directTarget = new BearerConnectionTarget({
  environmentId: MULTIPATH_ENVIRONMENT,
  label: "Host",
  connectionId: "direct",
});
const tailcatTarget = new BearerConnectionTarget({
  environmentId: MULTIPATH_ENVIRONMENT,
  label: "Host",
  connectionId: "tailcat",
});
const MULTIPATH_ENTRY: ConnectionCatalogEntry = {
  target: directTarget,
  profile: Option.some(
    new BearerConnectionProfile({
      connectionId: "direct",
      environmentId: MULTIPATH_ENVIRONMENT,
      label: "Host",
      httpBaseUrl: "https://direct.example.test",
      wsBaseUrl: "wss://direct.example.test",
    }),
  ),
  enabled: true,
  alternateRoutes: [
    {
      target: tailcatTarget,
      profile: Option.some(
        new TailcatConnectionProfile({
          connectionId: "tailcat",
          environmentId: MULTIPATH_ENVIRONMENT,
          label: "Host",
          remotePort: 3773,
        }),
      ),
    },
  ],
};

const warmHarness = Effect.fn("TestConnectionDriver.warmHarness")(function* (
  beforeDirect: Effect.Effect<void, ConnectionTransientError> = Effect.void,
  beforeTailcat: Effect.Effect<void, ConnectionTransientError> = Effect.void,
  beforeRelease: (id: string, attempt: number) => Effect.Effect<void> = () => Effect.void,
) {
  const prepared = new Map<string, number>();
  const released = new Map<string, number>();
  const openedSessions: PreparedConnection[] = [];
  const standbyPrepared = yield* Deferred.make<void>();
  const resolver = Layer.mock(ConnectionResolver.ConnectionResolver)({
    prepare: (entry) =>
      Effect.gen(function* () {
        const target = entry.target;
        if (target._tag !== "BearerConnectionTarget") return yield* Effect.die("Unexpected target");
        const id = target.connectionId;
        if (id === "direct") yield* beforeDirect;
        if (id === "tailcat") yield* beforeTailcat;
        const attempt = (prepared.get(id) ?? 0) + 1;
        prepared.set(id, attempt);
        if (id === "tailcat") yield* Deferred.succeed(standbyPrepared, undefined);
        const origin = id === "direct" ? "https://direct.example.test" : "http://127.0.0.1:41234";
        return {
          target,
          environmentId: target.environmentId,
          label: "Host",
          httpBaseUrl: origin,
          socketUrl: `${origin.replace(/^http/, "ws")}/ws?wsTicket=${id}-${attempt}`,
          httpAuthorization: { _tag: "Bearer", token: `${id}-${attempt}` },
          closeTransport: beforeRelease(id, attempt).pipe(
            Effect.andThen(Effect.sync(() => released.set(id, (released.get(id) ?? 0) + 1))),
            Effect.asVoid,
          ),
        } satisfies PreparedConnection;
      }),
  });
  const driver = yield* ConnectionDriver.make.pipe(
    Effect.provide(
      Layer.mergeAll(
        resolver,
        Layer.mock(RpcSession.RpcSessionFactory)({
          connect: (connection) =>
            Effect.sync(() => {
              openedSessions.push(connection);
              return {
                client: {} as RpcSession.RpcSession["client"],
                initialConfig: Effect.never,
                subscribeServerConfig: () => Stream.never,
                ready: Effect.void,
                probe: Effect.void,
                inboundFrames: Effect.succeed(0),
                closed: Effect.never,
              } satisfies RpcSession.RpcSession;
            }),
        }),
        Layer.mock(RemoteEnvironmentAuthorization.RemoteEnvironmentAuthorization)({}),
        FetchHttpClient.layer,
      ),
    ),
  );
  return {
    driver: yield* driver.forEnvironment!(),
    prepared,
    released,
    openedSessions,
    standbyPrepared,
  };
});

describe("ConnectionDriver", () => {
  it.effect(
    "keeps a warm spare across active session scopes and promotes it with fresh authorization",
    () =>
      Effect.gen(function* () {
        const harness = yield* warmHarness();
        const active = yield* Scope.make();
        const first = yield* harness.driver
          .connect(MULTIPATH_ENTRY, () => Effect.void)
          .pipe(Scope.provide(active));
        yield* Deferred.await(harness.standbyPrepared);
        expect(first.prepared.target).toEqual(directTarget);
        expect(harness.openedSessions).toHaveLength(1);
        expect(harness.prepared.get("tailcat")).toBe(1);
        expect(harness.released.get("tailcat") ?? 0).toBe(0);
        yield* Scope.close(active, Exit.void);
        yield* harness.driver.invalidateRoute!(
          first.prepared,
          new ConnectionTransientError({ reason: "transport", detail: "Direct path lost" }),
        );
        const promoted = yield* harness.driver
          .connect(MULTIPATH_ENTRY, () => Effect.void)
          .pipe(Effect.scoped);
        expect(promoted.prepared.target).toEqual(tailcatTarget);
        expect(promoted.prepared.socketUrl).toContain("wsTicket=tailcat-2");
        expect(promoted.prepared.httpAuthorization).toEqual({ _tag: "Bearer", token: "tailcat-2" });
        expect(harness.openedSessions.map((connection) => connection.target)).toEqual([
          directTarget,
          tailcatTarget,
        ]);
        expect(harness.released.get("tailcat")).toBe(1);
        yield* harness.driver.suspendWarmRoutes!;
        expect(harness.released).toEqual(harness.prepared);
      }),
  );

  it.effect(
    "uses the ready spare within the preference window while another native acquisition cannot be interrupted",
    () =>
      Effect.gen(function* () {
        const gate = yield* Deferred.make<void>();
        const harness = yield* warmHarness(Effect.uninterruptible(Deferred.await(gate)));
        const connecting = yield* harness.driver
          .connect(MULTIPATH_ENTRY, () => Effect.void)
          .pipe(Effect.forkChild);
        yield* Deferred.await(harness.standbyPrepared);
        yield* TestClock.adjust("500 millis");
        const lease = yield* Fiber.join(connecting);
        expect(lease.prepared.target).toEqual(tailcatTarget);
        expect(harness.openedSessions).toHaveLength(1);
        expect(harness.prepared.has("direct")).toBe(false);
        yield* Deferred.succeed(gate, undefined);
      }),
  );

  it.effect("tries the remaining configured route after both warm slots fail", () =>
    Effect.gen(function* () {
      const failure = Effect.fail(
        new ConnectionTransientError({ reason: "transport", detail: "Unavailable" }),
      );
      const harness = yield* warmHarness(failure, failure);
      const third = new BearerConnectionTarget({
        environmentId: MULTIPATH_ENVIRONMENT,
        connectionId: "third",
        label: "Host",
      });
      const entry = {
        ...MULTIPATH_ENTRY,
        alternateRoutes: [
          ...MULTIPATH_ENTRY.alternateRoutes!,
          {
            target: third,
            profile: Option.some(
              new BearerConnectionProfile({
                connectionId: "third",
                environmentId: MULTIPATH_ENVIRONMENT,
                label: "Host",
                httpBaseUrl: "https://third.example.test",
                wsBaseUrl: "wss://third.example.test",
              }),
            ),
          },
        ],
      };
      const lease = yield* harness.driver.connect(entry, () => Effect.void);
      expect(lease.prepared.target).toEqual(third);
      expect(harness.openedSessions.map((connection) => connection.target)).toEqual([third]);
    }),
  );

  it.effect.each([false, true])(
    "backs off a failing spare (defect=%s) without opening more business sessions",
    (defect) =>
      Effect.gen(function* () {
        const checks = yield* Ref.make(0);
        const harness = yield* warmHarness(
          Ref.update(checks, (count) => count + 1).pipe(
            Effect.andThen(
              defect
                ? Effect.die("Unexpected prepare failure")
                : Effect.fail(
                    new ConnectionTransientError({ reason: "transport", detail: "Unavailable" }),
                  ),
            ),
          ),
        );
        yield* harness.driver.connect(MULTIPATH_ENTRY, () => Effect.void);
        yield* TestClock.adjust("119 seconds");
        expect(yield* Ref.get(checks)).toBe(1);
        yield* TestClock.adjust("32 minutes");
        expect(yield* Ref.get(checks)).toBeGreaterThan(1);
        expect(yield* Ref.get(checks)).toBeLessThan(8);
        expect(harness.openedSessions).toHaveLength(1);
      }),
  );

  it.effect("does not invalidate a cached readiness failure on every connection retry", () =>
    Effect.gen(function* () {
      const checks = yield* Ref.make(0);
      const harness = yield* warmHarness(
        Ref.getAndUpdate(checks, (count) => count + 1).pipe(
          Effect.flatMap((count) =>
            count === 0
              ? Effect.fail(
                  new ConnectionTransientError({ reason: "transport", detail: "Network lost" }),
                )
              : Effect.void,
          ),
        ),
      );
      const entry = { ...MULTIPATH_ENTRY, alternateRoutes: [] };
      for (let attempt = 0; attempt < 4; attempt++) {
        const result = yield* harness.driver.connect(entry, () => Effect.void).pipe(Effect.result);
        expect(result._tag).toBe("Failure");
      }
      yield* TestClock.adjust("120 seconds");
      expect(harness.prepared.get("direct")).toBe(1);
      expect(harness.released.get("direct") ?? 0).toBe(0);
      const lease = yield* harness.driver.connect(entry, () => Effect.void).pipe(Effect.scoped);
      expect(lease.prepared.target).toEqual(directTarget);
      expect(harness.openedSessions).toHaveLength(1);
      expect(harness.released.get("direct")).toBe(1);
      yield* harness.driver.suspendWarmRoutes!;
      expect(harness.released).toEqual(harness.prepared);
    }),
  );

  it.effect("retries failed routes after network recovery without replacing a ready spare", () =>
    Effect.gen(function* () {
      const checks = yield* Ref.make(0);
      const harness = yield* warmHarness(
        Ref.getAndUpdate(checks, (count) => count + 1).pipe(
          Effect.flatMap((count) =>
            count === 0
              ? Effect.fail(
                  new ConnectionTransientError({ reason: "transport", detail: "Network lost" }),
                )
              : Effect.void,
          ),
        ),
      );
      const first = yield* harness.driver
        .connect(MULTIPATH_ENTRY, () => Effect.void)
        .pipe(Effect.scoped);
      expect(first.prepared.target).toEqual(tailcatTarget);
      const sparePrepared = harness.prepared.get("tailcat");
      const spareReleased = harness.released.get("tailcat");
      yield* harness.driver.retryFailedRoutes!;
      expect(harness.prepared.get("tailcat")).toBe(sparePrepared);
      expect(harness.released.get("tailcat")).toBe(spareReleased);
      const recovered = yield* harness.driver
        .connect(MULTIPATH_ENTRY, () => Effect.void)
        .pipe(Effect.scoped);
      expect(harness.prepared.get("direct")).toBe(2);
      expect(recovered.prepared.environmentId).toBe(MULTIPATH_ENVIRONMENT);
      yield* harness.driver.suspendWarmRoutes!;
      expect(harness.released).toEqual(harness.prepared);
    }),
  );

  it.effect(
    "finishes failed transport cleanup before a cancelled retry can replace its entry",
    () =>
      Effect.gen(function* () {
        const closing = yield* Deferred.make<void>();
        const release = yield* Deferred.make<void>();
        const harness = yield* warmHarness(Effect.void, Effect.void, (id, attempt) =>
          id === "direct" && attempt === 1
            ? Deferred.succeed(closing, undefined).pipe(Effect.andThen(Deferred.await(release)))
            : Effect.void,
        );
        const entry = { ...MULTIPATH_ENTRY, alternateRoutes: [] };
        const first = yield* harness.driver.connect(entry, () => Effect.void).pipe(Effect.scoped);
        yield* harness.driver.invalidateRoute!(
          first.prepared,
          new ConnectionTransientError({
            reason: "transport",
            detail: "Socket closed",
          }),
        );
        yield* Deferred.await(closing);
        const retrying = yield* Effect.forkChild(harness.driver.retryFailedRoutes!);
        const cancelled = yield* harness.driver
          .connect(entry, () => Effect.void)
          .pipe(Effect.forkChild);
        yield* Fiber.interrupt(cancelled);
        expect(harness.prepared.get("direct")).toBe(2);
        yield* Deferred.succeed(release, undefined);
        yield* Fiber.join(retrying);
        const replacement = yield* harness.driver
          .connect(entry, () => Effect.void)
          .pipe(Effect.scoped);
        expect(replacement.prepared.socketUrl).toContain("direct-4");
        expect(harness.prepared.get("direct")).toBe(4);
        expect(harness.released.get("direct")).toBe(3);
        yield* harness.driver.suspendWarmRoutes!;
        expect(harness.released).toEqual(harness.prepared);
      }),
  );

  it.effect(
    "reports preparing and releases each proxy when the socket fails before the next route",
    () =>
      Effect.gen(function* () {
        const stages = yield* Ref.make<ReadonlyArray<string>>([]);
        const closes = yield* Ref.make(0);
        const driver = yield* ConnectionDriver.make.pipe(
          Effect.provide(
            Layer.mergeAll(
              Layer.mock(ConnectionResolver.ConnectionResolver)({
                prepare: (entry) =>
                  Effect.succeed({
                    environmentId: entry.target.environmentId,
                    label: entry.target.label,
                    httpBaseUrl: "http://127.0.0.1:1",
                    socketUrl: "ws://127.0.0.1:1/ws",
                    httpAuthorization: null,
                    target: entry.target,
                    closeTransport: Ref.update(closes, (count) => count + 1),
                  } satisfies PreparedConnection),
              }),
              Layer.mock(RpcSession.RpcSessionFactory)({
                connect: () =>
                  Effect.fail(
                    new ConnectionTransientError({ reason: "transport", detail: "Socket closed." }),
                  ),
              }),
              Layer.mock(RemoteEnvironmentAuthorization.RemoteEnvironmentAuthorization)({}),
              // SSH routes have no HTTP check, so the driver never sends a request.
              FetchHttpClient.layer,
            ),
          ),
        );

        yield* driver
          .connect(ENTRY, (progress) => Ref.update(stages, (all) => [...all, progress.stage]))
          .pipe(Effect.scoped, Effect.flip);

        expect(yield* Ref.get(closes)).toBe(2);
        expect(yield* Ref.get(stages)).toEqual([
          "preparing",
          "preparing",
          "opening",
          "preparing",
          "opening",
        ]);
      }),
  );
});
