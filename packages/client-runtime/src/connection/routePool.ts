import { msg } from "gt-i18n";
import { translatableDetail } from "../errors/translatable.ts";
import * as Effect from "effect/Effect";
import * as Exit from "effect/Exit";
import * as Queue from "effect/Queue";
import * as Scope from "effect/Scope";
import * as Semaphore from "effect/Semaphore";
import * as Stream from "effect/Stream";
import * as SubscriptionRef from "effect/SubscriptionRef";

import type { ConnectionCatalogEntry, ConnectionRoute } from "./catalog.ts";
import {
  ConnectionTransientError,
  type ConnectionAttemptError,
  type PreparedConnection,
} from "./model.ts";
import { connectionRouteId, routeEntry, usableRoutes } from "./routes.ts";
import type { ConnectionResolver } from "./resolver.ts";

type RouteState =
  | { readonly _tag: "Pending" }
  | { readonly _tag: "Ready" }
  | { readonly _tag: "Failed"; readonly error: ConnectionAttemptError };

const MAX_WARM_ROUTES = 6;
const WARM_ROUTE_CHECK_MS = 60_000;
const WARM_ROUTE_BACKOFF_MAX_MS = 1_800_000;

/** A warm route holds authorization and transport, never a business RPC session. */
export const make = Effect.fn("ConnectionRoutePool.make")(function* (
  resolver: ConnectionResolver["Service"],
) {
  const owner = yield* Scope.Scope;
  const lock = yield* Semaphore.make(1);
  const states = yield* SubscriptionRef.make<ReadonlyMap<string, RouteState>>(new Map());
  const workers = new Map<
    string,
    {
      readonly scope: Scope.Closeable;
      readonly route: ConnectionRoute;
      readonly invalidations: Queue.Queue<void>;
    }
  >();
  let enabled = false;

  const set = (id: string, value: RouteState) =>
    SubscriptionRef.update(states, (current) => new Map(current).set(id, value));
  const stop = lock.withPermits(1)(
    Effect.gen(function* () {
      enabled = false;
      const closing = [...workers.values()];
      workers.clear();
      yield* SubscriptionRef.set(states, new Map());
      yield* Effect.forEach(closing, ({ scope }) => Scope.close(scope, Exit.void), {
        concurrency: 2,
        discard: true,
      });
    }),
  );
  yield* Effect.addFinalizer(() => stop);

  const start = (entry: ConnectionCatalogEntry) =>
    lock.withPermits(1)(
      Effect.gen(function* () {
        enabled = true;
        const selected = usableRoutes(entry)
          .filter((route) => route.target.environmentId === entry.target.environmentId)
          .slice(0, MAX_WARM_ROUTES);
        for (const [id, worker] of workers) {
          const replacement = selected.find((route) => connectionRouteId(route.target) === id);
          if (
            worker.route.target === replacement?.target &&
            worker.route.profile === replacement.profile
          )
            continue;
          workers.delete(id);
          yield* Scope.close(worker.scope, Exit.void);
          yield* SubscriptionRef.update(states, (current) => {
            const next = new Map(current);
            next.delete(id);
            return next;
          });
        }
        for (const route of selected) {
          const id = connectionRouteId(route.target);
          if (workers.has(id)) continue;
          const scope = yield* Scope.fork(owner);
          const invalidations = yield* Queue.dropping<void>(1);
          workers.set(id, { scope, route, invalidations });
          yield* set(id, { _tag: "Pending" });
          const publish = (value: RouteState) =>
            Effect.suspend(() => (workers.get(id)?.scope === scope ? set(id, value) : Effect.void));
          const maintain = Effect.gen(function* () {
            let prepared: PreparedConnection | undefined;
            let failures = 0;
            yield* Effect.addFinalizer(() => prepared?.closeTransport ?? Effect.void);
            for (;;) {
              yield* Effect.uninterruptibleMask((restore) =>
                Effect.gen(function* () {
                  const result = yield* restore(resolver.prepare(routeEntry(entry, route))).pipe(
                    Effect.catchDefect(() =>
                      Effect.fail(
                        new ConnectionTransientError({
                          reason: "transport",
                          ...translatableDetail(
                            msg("{host} did not respond during connection setup.", {
                              host: entry.target.label,
                            }),
                          ),
                        }),
                      ),
                    ),
                    Effect.result,
                  );
                  const previous = prepared;
                  if (result._tag === "Success") {
                    prepared = result.success;
                    failures = 0;
                    yield* publish({ _tag: "Ready" });
                  } else {
                    prepared = undefined;
                    failures++;
                    yield* publish({ _tag: "Failed", error: result.failure });
                  }
                  yield* previous?.closeTransport ?? Effect.void;
                }),
              );
              const invalidated = yield* Queue.take(invalidations).pipe(
                Effect.as(true),
                Effect.timeoutOrElse({
                  duration: Math.min(
                    WARM_ROUTE_CHECK_MS * 2 ** failures,
                    WARM_ROUTE_BACKOFF_MAX_MS,
                  ),
                  orElse: () => Effect.succeed(false),
                }),
              );
              if (invalidated) {
                yield* Effect.uninterruptible(
                  Effect.gen(function* () {
                    const previous = prepared;
                    prepared = undefined;
                    yield* previous?.closeTransport ?? Effect.void;
                  }),
                );
                failures++;
                yield* Effect.sleep(
                  Math.min(WARM_ROUTE_CHECK_MS * 2 ** failures, WARM_ROUTE_BACKOFF_MAX_MS),
                );
              }
            }
          });
          yield* maintain.pipe(Scope.provide(scope), Effect.forkIn(scope));
        }
        return selected;
      }),
    );

  const retryFailed = lock.withPermits(1)(
    Effect.gen(function* () {
      const current = yield* SubscriptionRef.get(states);
      for (const [id, worker] of workers) {
        const failed = current.get(id);
        if (failed?._tag !== "Failed") continue;
        const selected = yield* SubscriptionRef.modify(states, (all) => {
          if (workers.get(id) !== worker || all.get(id) !== failed) return [false, all];
          workers.delete(id);
          return [true, new Map(all).set(id, { _tag: "Pending" } as const)];
        });
        if (!selected) continue;
        yield* Scope.close(worker.scope, Exit.void);
        yield* SubscriptionRef.update(states, (all) => {
          const next = new Map(all);
          next.delete(id);
          return next;
        });
      }
    }),
  );
  const ready = (route: ConnectionRoute) =>
    SubscriptionRef.changes(states).pipe(
      Stream.map((current) => current.get(connectionRouteId(route.target))),
      Stream.filter(
        (state): state is Exclude<RouteState, { readonly _tag: "Pending" }> =>
          state !== undefined && state._tag !== "Pending",
      ),
      Stream.runHead,
      Effect.flatMap((state) =>
        state._tag === "Some" && state.value._tag === "Failed"
          ? Effect.fail(state.value.error)
          : Effect.void,
      ),
    );
  const failed = (route: Pick<ConnectionRoute, "target">, error: ConnectionAttemptError) =>
    Effect.suspend(() => {
      if (!enabled) return Effect.void;
      const id = connectionRouteId(route.target);
      const worker = workers.get(id);
      return set(id, { _tag: "Failed", error }).pipe(
        Effect.andThen(worker ? Queue.offer(worker.invalidations, undefined) : Effect.void),
        Effect.asVoid,
      );
    });
  return { start, stop, ready, failed, retryFailed };
});
