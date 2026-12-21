import { msg } from "gt-i18n";
import { translatableDetail } from "../errors/translatable.ts";
import * as Deferred from "effect/Deferred";
import * as Context from "effect/Context";
import * as Effect from "effect/Effect";
import * as Option from "effect/Option";
import * as Exit from "effect/Exit";
import * as Fiber from "effect/Fiber";
import * as Layer from "effect/Layer";
import * as Scope from "effect/Scope";
import * as FetchHttpClient from "effect/http/FetchHttpClient";
import * as HttpClient from "effect/http/HttpClient";

import type { ConnectionCatalogEntry, ConnectionRoute } from "./catalog.ts";
import type {
  ConnectionAttemptError,
  ConnectionAttemptStage,
  PreparedConnection,
} from "./model.ts";
import { ConnectionTransientError } from "./model.ts";
import { environmentMismatchError, isHostCredentialRefusal } from "./errors.ts";
import * as ConnectionResolver from "./resolver.ts";
import * as RoutePool from "./routePool.ts";
import {
  connectionRouteId,
  connectionRoutes,
  entryWithRoutes,
  routeEntry,
  routeHttpBaseUrl,
  routeKeepsItsHost,
  sendsTokenInClear,
  usableRoutes,
} from "./routes.ts";
import * as RemoteEnvironmentAuthorization from "../authorization/service.ts";
import * as RpcSession from "../rpc/session.ts";
import { fetchRemoteEnvironmentDescriptor } from "../environment/descriptor.ts";

export type ConnectionDriverProgress =
  | {
      readonly stage: "preparing";
    }
  | {
      readonly stage: Exclude<ConnectionAttemptStage, "preparing">;
      readonly prepared: PreparedConnection;
    };

export interface RouteConnection {
  readonly prepared: PreparedConnection;
  readonly session: RpcSession.RpcSession;
}

export interface EnvironmentConnectionLease extends RouteConnection {
  /** Saved routes whose host refused this device's credential before another route connected. */
  readonly refusedRouteIds: ReadonlyArray<string>;
}

export type RouteCheck = "answered" | "silent" | "unchecked";
/**
 * "unprepared" means the route answered its check but could not be prepared;
 * "refused" means its host refused this device's credential.
 */
export type RoutePreflight = "ready" | "refused" | "unprepared" | "silent" | "unchecked";

const ROUTE_CHECK_TIMEOUT_MS = 2_500;
// Preferred direct routes share one head start, so a relay connection does not
// wait the full probe timeout for a LAN the device has already left. A route
// that misses it connects over relay, then upgrades with a second reconnect.
const ROUTE_CHECK_HEAD_START_MS = 500;

export interface ConnectionDriverService {
  /** Each supervisor owns its warm transports independently of active session attempts. */
  readonly forEnvironment?: () => Effect.Effect<ConnectionDriverService, never, Scope.Scope>;
  readonly suspendWarmRoutes?: Effect.Effect<void>;
  readonly retryFailedRoutes?: Effect.Effect<void>;
  readonly invalidateRoute?: (
    prepared: PreparedConnection,
    error: ConnectionAttemptError,
  ) => Effect.Effect<void>;
  readonly connect: (
    entry: ConnectionCatalogEntry,
    reportProgress: (progress: ConnectionDriverProgress) => Effect.Effect<void>,
  ) => Effect.Effect<EnvironmentConnectionLease, ConnectionAttemptError, Scope.Scope>;
  readonly preflight: (
    entry: ConnectionCatalogEntry,
    route: ConnectionRoute,
  ) => Effect.Effect<RoutePreflight>;
  readonly checkHost: (prepared: PreparedConnection) => Effect.Effect<RouteCheck>;
}

export class ConnectionDriver extends Context.Service<ConnectionDriver, ConnectionDriverService>()(
  "@t3tools/client-runtime/connection/driver/ConnectionDriver",
) {}

export const connectOverRoutes = Effect.fn("ConnectionDriver.connectOverRoutes")(function* <R>(
  entry: ConnectionCatalogEntry,
  checkRoute: (route: ConnectionRoute) => Effect.Effect<RouteCheck>,
  connectRoute: (
    route: ConnectionRoute,
  ) => Effect.Effect<RouteConnection, ConnectionAttemptError, R | Scope.Scope>,
) {
  const routes = usableRoutes(entry);
  const checks =
    routes.length === 1
      ? []
      : yield* Effect.forEach(routes, (route) => Effect.forkChild(checkRoute(route)));
  const headStart = yield* Effect.forkChild(Effect.sleep(ROUTE_CHECK_HEAD_START_MS));
  const attemptScope = yield* Scope.Scope;
  let transient: ConnectionAttemptError | undefined;
  let blocked: ConnectionAttemptError | undefined;
  const refusedRouteIds: Array<string> = [];
  // Each route gets its own scope so a half-open session closes before the next try.
  const attempt = Effect.fnUntraced(function* (route: ConnectionRoute) {
    const routeScope = yield* Scope.fork(attemptScope);
    const result = yield* connectRoute(route).pipe(
      Scope.provide(routeScope),
      Effect.onExit((exit) => (Exit.isSuccess(exit) ? Effect.void : Scope.close(routeScope, exit))),
      Effect.result,
    );
    if (result._tag === "Failure") {
      if (result.failure._tag === "ConnectionTransientError") transient ??= result.failure;
      else blocked ??= result.failure;
      if (isHostCredentialRefusal(result.failure))
        refusedRouteIds.push(connectionRouteId(route.target));
    }
    return result;
  });
  const silent: Array<{ readonly route: ConnectionRoute; readonly index: number }> = [];
  for (const [index, route] of routes.entries()) {
    const check =
      checks.length === 0
        ? "unchecked"
        : yield* Effect.raceFirst(
            Fiber.join(checks[index]!),
            Fiber.join(headStart).pipe(Effect.as<RouteCheck>("silent")),
          );
    if (check === "silent") {
      silent.push({ route, index });
      continue;
    }
    const result = yield* attempt(route);
    if (result._tag === "Success") return { ...result.success, refusedRouteIds };
    // An incompatible server is the same server on every route.
    if (result.failure.reason === "unsupported") return yield* result.failure;
  }
  const late = yield* Effect.forEach(silent, ({ index }) => Fiber.join(checks[index]!), {
    concurrency: "unbounded",
  });
  const answeredLate = silent.filter((_, position) => late[position] !== "silent");
  const stillSilent = silent.filter((_, position) => late[position] === "silent");
  for (const { route } of [...answeredLate, ...stillSilent]) {
    // A route still silent after its whole check can hold the attempt open far
    // longer than the check did. Once another route failed in a way that
    // retries, the retry reaches it sooner than waiting here would.
    if (transient !== undefined && stillSilent.some((entry) => entry.route === route)) break;
    const result = yield* attempt(route);
    if (result._tag === "Success") return { ...result.success, refusedRouteIds };
    if (result.failure.reason === "unsupported") return yield* result.failure;
  }
  return yield* (
    transient ??
      blocked ??
      new ConnectionTransientError({
        reason: "endpoint-unavailable",
        ...translatableDetail(
          msg("{host} did not answer on any saved route.", { host: entry.target.label }),
        ),
      })
  );
});

export const preflightRoute = (
  check: Effect.Effect<RouteCheck>,
  prepare: Effect.Effect<unknown, ConnectionAttemptError>,
): Effect.Effect<RoutePreflight> =>
  check.pipe(
    Effect.filterOrElse(
      (check): check is Exclude<RouteCheck, "answered"> => check !== "answered",
      () =>
        prepare.pipe(
          Effect.as<RoutePreflight>("ready"),
          Effect.catch((error) =>
            Effect.succeed<RoutePreflight>(
              isHostCredentialRefusal(error) ? "refused" : "unprepared",
            ),
          ),
        ),
    ),
  );

/** @public */
export const make = Effect.gen(function* () {
  const resolver = yield* ConnectionResolver.ConnectionResolver;
  const sessions = yield* RpcSession.RpcSessionFactory;
  const remote = yield* RemoteEnvironmentAuthorization.RemoteEnvironmentAuthorization;
  const httpClient = yield* HttpClient.HttpClient;

  // The descriptor is public, so this sends no credential to whatever
  // answers at a saved LAN address on a different network.
  const checkDescriptor = (httpBaseUrl: string, environmentId: string, keepsItsHost: boolean) =>
    fetchRemoteEnvironmentDescriptor({
      httpBaseUrl,
      timeoutMs: ROUTE_CHECK_TIMEOUT_MS,
    }).pipe(
      Effect.option,
      // The connect this check leads to skips its own read. Every answer, even a
      // failure, replaces what an older check remembered.
      Effect.tap((descriptor) =>
        remote.rememberCheckedDescriptor(httpBaseUrl, descriptor, keepsItsHost),
      ),
      Effect.map((descriptor): RouteCheck =>
        Option.exists(descriptor, (value) => value.environmentId === environmentId)
          ? "answered"
          : "silent",
      ),
      // A cached descriptor would answer for a host that cannot be reached.
      Effect.provideService(FetchHttpClient.RequestInit, { cache: "no-store" }),
      Effect.provideService(HttpClient.HttpClient, httpClient),
    );

  const checkRoute = (entry: ConnectionCatalogEntry, route: ConnectionRoute) => {
    const httpBaseUrl = routeHttpBaseUrl(route);
    if (httpBaseUrl === null) return Effect.succeed<RouteCheck>("unchecked");
    return checkDescriptor(httpBaseUrl, entry.target.environmentId, routeKeepsItsHost(route)).pipe(
      Effect.withSpan("ConnectionDriver.checkRoute", {
        attributes: { "connection.target.kind": route.target._tag },
      }),
    );
  };

  const checkHost = (prepared: PreparedConnection) =>
    checkDescriptor(
      prepared.httpBaseUrl,
      prepared.environmentId,
      prepared.httpBaseUrl.startsWith("https:"),
    ).pipe(
      Effect.withSpan("ConnectionDriver.checkHost", {
        attributes: { "connection.target.kind": prepared.target._tag },
      }),
    );

  const connectRoute = Effect.fn("ConnectionDriver.connectRoute")(function* (
    entry: ConnectionCatalogEntry,
    reportProgress: (progress: ConnectionDriverProgress) => Effect.Effect<void>,
    route: ConnectionRoute,
  ) {
    yield* reportProgress({ stage: "preparing" });
    const prepared = yield* Effect.uninterruptibleMask((restore) =>
      Effect.acquireRelease(
        restore(Effect.suspend(() => resolver.prepare(routeEntry(entry, route)))),
        (prepared) => prepared.closeTransport ?? Effect.void,
      ),
    );
    yield* reportProgress({ stage: "opening", prepared });
    const session = yield* sessions.connect(prepared);
    yield* reportProgress({ stage: "synchronizing", prepared });
    yield* session.ready;
    if (prepared.httpAuthorization?._tag === "Dpop") {
      yield* remote
        .renewDpopBeforeExpiry({
          expectedEnvironmentId: prepared.environmentId,
          expiresAtEpochMs: prepared.httpAuthorization.expiresAtEpochMs,
          ...(prepared.httpAuthorization.directConnection
            ? { directConnection: prepared.httpAuthorization.directConnection }
            : {}),
        })
        .pipe(
          Effect.catch((error) =>
            Effect.logWarning("Could not renew the connection's credential.", { error }),
          ),
          Effect.forkScoped,
        );
    }
    return { prepared, session } satisfies RouteConnection;
  });

  const connect = Effect.fn("ConnectionDriver.connect")(function* (
    entry: ConnectionCatalogEntry,
    reportProgress: (progress: ConnectionDriverProgress) => Effect.Effect<void>,
  ) {
    yield* reportProgress({ stage: "preparing" });
    return yield* connectOverRoutes(
      entry,
      (route) => checkRoute(entry, route),
      (route) => connectRoute(entry, reportProgress, route),
    );
  });

  const forEnvironment = Effect.fn("ConnectionDriver.forEnvironment")(function* () {
    const pool = yield* RoutePool.make(resolver);
    const connectWarm: ConnectionDriverService["connect"] = Effect.fn(
      "ConnectionDriver.connectWarm",
    )(function* (
      entry: ConnectionCatalogEntry,
      reportProgress: (progress: ConnectionDriverProgress) => Effect.Effect<void>,
    ) {
      yield* reportProgress({ stage: "preparing" });
      const mismatched = usableRoutes(entry).find(
        (route) => route.target.environmentId !== entry.target.environmentId,
      );
      if (mismatched)
        return yield* environmentMismatchError({
          expected: entry.target.environmentId,
          actual: mismatched.target.environmentId,
        });
      const routes = yield* pool.start(entry);
      if (routes.length === 0) return yield* connect(entry, reportProgress);
      const owner = yield* Scope.Scope;
      const firstSettled = yield* Deferred.make<void>();
      const scopes = new Map<string, Scope.Closeable>();
      const refusedRouteIds: string[] = [];
      let transient: ConnectionAttemptError | undefined;
      const connected = yield* Effect.raceAll(
        routes.map((route, index) =>
          Effect.gen(function* () {
            if (index > 0) {
              // A healthy preferred route gets a bounded head start; its failure releases the spare immediately.
              yield* Deferred.await(firstSettled).pipe(
                Effect.timeoutOrElse({
                  duration: ROUTE_CHECK_HEAD_START_MS,
                  orElse: () => Effect.void,
                }),
              );
            }
            const scope = yield* Scope.fork(owner);
            scopes.set(connectionRouteId(route.target), scope);
            return yield* pool.ready(route).pipe(
              Effect.andThen(
                connectRoute(entry, () => Effect.void, route).pipe(
                  Effect.tapError((error) => pool.failed(route, error)),
                ),
              ),
              Scope.provide(scope),
              Effect.onExit((exit) =>
                Exit.isSuccess(exit) ? Effect.void : Scope.close(scope, exit),
              ),
              Effect.tapError((error) => {
                if (error._tag === "ConnectionTransientError") transient ??= error;
                if (isHostCredentialRefusal(error))
                  refusedRouteIds.push(connectionRouteId(route.target));
                return Effect.void;
              }),
            );
          }).pipe(
            Effect.ensuring(index === 0 ? Deferred.succeed(firstSettled, undefined) : Effect.void),
          ),
        ),
      ).pipe(
        Effect.mapError((error) => transient ?? error),
        Effect.result,
      );
      if (connected._tag === "Failure") {
        const selected = new Set(routes.map((route) => connectionRouteId(route.target)));
        const remaining = usableRoutes(entry).filter(
          (route) => !selected.has(connectionRouteId(route.target)),
        );
        return yield* remaining.length > 0
          ? connectWarm(entryWithRoutes(entry, remaining), reportProgress).pipe(
              Effect.mapError((error) => transient ?? error),
            )
          : Effect.fail(connected.failure);
      }
      const winner = connected.success;
      const winnerId = connectionRouteId(winner.prepared.target);
      yield* Effect.forEach(
        [...scopes],
        ([id, scope]) => (id === winnerId ? Effect.void : Scope.close(scope, Exit.void)),
        { discard: true },
      );
      yield* reportProgress({ stage: "opening", prepared: winner.prepared });
      yield* reportProgress({ stage: "synchronizing", prepared: winner.prepared });
      return { ...winner, refusedRouteIds } satisfies EnvironmentConnectionLease;
    });
    return ConnectionDriver.of({
      connect: connectWarm,
      preflight,
      checkHost,
      suspendWarmRoutes: pool.stop,
      retryFailedRoutes: pool.retryFailed,
      invalidateRoute: pool.failed,
    });
  });

  const preflight = (entry: ConnectionCatalogEntry, route: ConnectionRoute) =>
    preflightRoute(
      sendsTokenInClear(connectionRoutes(entry), route)
        ? Effect.succeed("silent" as const)
        : checkRoute(entry, route),
      Effect.acquireUseRelease(
        resolver.prepare(routeEntry(entry, route)),
        () => Effect.void,
        (prepared) => prepared.closeTransport ?? Effect.void,
      ),
    ).pipe(Effect.withSpan("ConnectionDriver.preflight"));

  return ConnectionDriver.of({ connect, preflight, checkHost, forEnvironment });
});

export const layer = Layer.effect(ConnectionDriver, make);
