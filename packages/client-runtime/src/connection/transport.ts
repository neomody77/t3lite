import * as Effect from "effect/Effect";

import * as ClientCapabilities from "../platform/capabilities.ts";
import type { BearerConnectionProfile, TailcatConnectionProfile } from "./catalog.ts";
import type { ConnectionAttemptError, PreparedConnection } from "./model.ts";

type ConnectionEndpoint = Pick<PreparedConnection, "httpBaseUrl"> & {
  readonly wsBaseUrl: string;
};

/** Transfers an opened transport to the prepared connection's lease only on success. */
export const makeConnectionTransportAdapter = Effect.gen(function* () {
  const gateway = yield* ClientCapabilities.TailcatGateway;
  return <E, R>(
    profile: BearerConnectionProfile | TailcatConnectionProfile,
    prepare: (endpoint: ConnectionEndpoint) => Effect.Effect<PreparedConnection, E, R>,
  ): Effect.Effect<PreparedConnection, E | ConnectionAttemptError, R> => {
    if (profile._tag === "BearerConnectionProfile") return prepare(profile);
    return Effect.uninterruptibleMask((restore) =>
      Effect.gen(function* () {
        const transport = yield* gateway.open(profile);
        return yield* restore(
          Effect.suspend(() => {
            const socket = new URL(transport.httpBaseUrl);
            socket.protocol = socket.protocol === "https:" ? "wss:" : "ws:";
            return prepare({ httpBaseUrl: transport.httpBaseUrl, wsBaseUrl: socket.toString() });
          }),
        ).pipe(
          Effect.map((prepared) => ({ ...prepared, closeTransport: transport.close })),
          Effect.onExit((exit) => (exit._tag === "Success" ? Effect.void : transport.close)),
        );
      }),
    );
  };
});
