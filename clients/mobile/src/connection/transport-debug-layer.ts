import { EnvironmentRegistry, EnvironmentSupervisor } from "@t3tools/client-runtime/connection";
import * as Effect from "effect/Effect";
import * as Layer from "effect/Layer";
import * as Option from "effect/Option";
import * as Stream from "effect/Stream";
import * as SubscriptionRef from "effect/SubscriptionRef";
import { AppState } from "react-native";
import { observeTransport, transportDebugEnabled } from "./transport-debug";

const connectedRoutes = Stream.unwrap(
  Effect.gen(function* () {
    const supervisor = yield* EnvironmentSupervisor.EnvironmentSupervisor;
    return SubscriptionRef.changes(supervisor.state).pipe(
      Stream.changesWith((a, b) => a.phase === b.phase && a.generation === b.generation),
      Stream.switchMap((state) => {
        if (state.phase !== "connected") return Stream.empty;
        return Stream.fromEffect(
          Effect.gen(function* () {
            const prepared = yield* SubscriptionRef.get(supervisor.prepared);
            const latest = yield* SubscriptionRef.get(supervisor.state);
            if (
              Option.isNone(prepared) ||
              latest.phase !== "connected" ||
              latest.generation !== state.generation
            )
              return;
            return yield* Effect.callback<never>(() =>
              Effect.sync(observeTransport(prepared.value, AppState)),
            );
          }),
        );
      }),
    );
  }),
);

export const layerTransportDebug = transportDebugEnabled
  ? Layer.effectDiscard(
      Effect.gen(function* () {
        const registry = yield* EnvironmentRegistry.EnvironmentRegistry;
        yield* SubscriptionRef.changes(registry.entries).pipe(
          Stream.changesWith(
            (a, b) => a.size === b.size && Array.from(a.keys()).every((id) => b.has(id)),
          ),
          Stream.switchMap((entries) =>
            Stream.fromIterable(entries.keys()).pipe(
              Stream.flatMap((id) => registry.followStream(id, connectedRoutes), {
                concurrency: "unbounded",
              }),
            ),
          ),
          Stream.runDrain,
          Effect.forkScoped,
        );
      }),
    )
  : Layer.empty;
