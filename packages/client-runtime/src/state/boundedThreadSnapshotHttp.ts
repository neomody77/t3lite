import {
  EnvironmentHttpCommonError,
  OrchestrationV2ThreadBoundedSnapshot,
  type ThreadId,
} from "@t3tools/contracts";
import { boundedSnapshotProjection } from "@t3tools/shared/orchestrationV2BoundedSnapshot";
import * as Cause from "effect/Cause";
import * as Effect from "effect/Effect";
import * as Layer from "effect/Layer";
import * as Option from "effect/Option";
import * as Schema from "effect/Schema";
import { HttpClient } from "effect/http";

import * as RemoteEnvironmentAuthorization from "../authorization/service.ts";
import type { PreparedConnection } from "../connection/model.ts";
import * as ManagedRelay from "../relay/managedRelay.ts";
import {
  executeAuthenticatedEnvironmentHttpRequest,
  withOrchestrationProtocolHeader,
} from "./environmentHttpAuth.ts";
import * as ThreadSnapshotLoader from "./threadSnapshotHttp.ts";

const DEFAULT_BOUNDED_THREAD_SNAPSHOT_TIMEOUT_MS = 6_000;
export const INITIAL_BOUNDED_MAX_USER_TURNS = 1;
export const INITIAL_BOUNDED_MAX_BYTES = 65_536;

const decodeBoundedSnapshot = Schema.decodeUnknownEffect(
  Schema.toCodecJson(OrchestrationV2ThreadBoundedSnapshot),
);
const decodeEnvironmentHttpCommonError = Schema.decodeUnknownEffect(
  Schema.toCodecJson(EnvironmentHttpCommonError),
);

export const fetchEnvironmentBoundedThreadSnapshot = Effect.fn(
  "clientRuntime.state.fetchEnvironmentBoundedThreadSnapshot",
)(function* (input: {
  readonly prepared: PreparedConnection;
  readonly threadId: ThreadId;
  readonly resumeFrom?: number;
  readonly signer: Option.Option<ManagedRelay.ManagedRelayDpopSigner["Service"]>;
  readonly remoteAuthorization?: Option.Option<
    RemoteEnvironmentAuthorization.RemoteEnvironmentAuthorization["Service"]
  >;
  readonly timeoutMs?: number;
}) {
  const endpoint = {
    params: { threadId: input.threadId },
    query: {
      compactTurnItems: "1",
      dedupeBodies: "1",
      compactIds: "1",
      deferWork: "1",
      maxUserTurns: String(INITIAL_BOUNDED_MAX_USER_TURNS),
      maxBytes: String(INITIAL_BOUNDED_MAX_BYTES),
      ...(input.resumeFrom !== undefined && input.resumeFrom > 0
        ? { resumeFrom: String(input.resumeFrom) }
        : {}),
    },
  };
  return yield* executeAuthenticatedEnvironmentHttpRequest({
    ...input,
    group: "orchestration",
    method: "GET",
    url: (urls) => urls.threadBoundedSnapshot(endpoint),
    timeoutMs: input.timeoutMs ?? DEFAULT_BOUNDED_THREAD_SNAPSHOT_TIMEOUT_MS,
    request: ({ client, headers }) =>
      client
        .threadBoundedSnapshot({
          ...endpoint,
          headers: withOrchestrationProtocolHeader(headers),
          responseMode: "response-only",
        })
        .pipe(
          Effect.flatMap((response) => {
            if (response.status === 204) {
              return Effect.succeed({ _tag: "up_to_date" as const });
            }
            if (response.status === 200) {
              return response.json.pipe(
                Effect.flatMap(decodeBoundedSnapshot),
                Effect.map(({ turnItemsOmitLocalVisible, ...snapshot }) => ({
                  _tag: "present" as const,
                  ...snapshot,
                  projection: boundedSnapshotProjection({ ...snapshot, turnItemsOmitLocalVisible }),
                })),
              );
            }
            return response.json.pipe(
              Effect.flatMap(decodeEnvironmentHttpCommonError),
              Effect.flatMap(Effect.fail),
            );
          }),
        ),
  });
});

/**
 * A structured EnvironmentResourceNotFoundError means the thread is missing. Any other failure
 * leaves the snapshot to the socket.
 */
export const layer: Layer.Layer<
  ThreadSnapshotLoader.ThreadSnapshotLoader,
  never,
  HttpClient.HttpClient
> = Layer.effect(
  ThreadSnapshotLoader.ThreadSnapshotLoader,
  Effect.gen(function* () {
    const httpClient = yield* HttpClient.HttpClient;
    const signer = yield* Effect.serviceOption(ManagedRelay.ManagedRelayDpopSigner);
    const remoteAuthorization = yield* Effect.serviceOption(
      RemoteEnvironmentAuthorization.RemoteEnvironmentAuthorization,
    );
    return ThreadSnapshotLoader.ThreadSnapshotLoader.of({
      load: Effect.fn("ThreadSnapshotLoader.load")(function (
        prepared: PreparedConnection,
        threadId: ThreadId,
        resumeFrom?: number,
      ) {
        return fetchEnvironmentBoundedThreadSnapshot({
          prepared,
          threadId,
          ...(resumeFrom !== undefined && resumeFrom > 0 ? { resumeFrom } : {}),
          signer,
          remoteAuthorization,
        }).pipe(
          Effect.map((result): ThreadSnapshotLoader.ThreadSnapshotLoadResult =>
            result._tag === "up_to_date"
              ? { _tag: "up_to_date" }
              : {
                  _tag: "present",
                  snapshot: {
                    snapshotSequence: result.snapshotSequence,
                    projection: result.projection,
                    latestLocalTurnOrdinal: result.latestLocalTurnOrdinal,
                  },
                  history: {
                    historyCursor: result.historyCursor,
                    hasMoreHistory: result.hasMoreHistory,
                    latestLocalTurnOrdinal: result.latestLocalTurnOrdinal,
                  },
                },
          ),
          Effect.provideService(HttpClient.HttpClient, httpClient),
          Effect.catchTags({
            EnvironmentResourceNotFoundError: () =>
              Effect.logDebug(
                "Bounded thread snapshot not found over HTTP; treating the thread as deleted.",
              ).pipe(
                Effect.annotateLogs({ threadId }),
                Effect.as({
                  _tag: "missing",
                } satisfies ThreadSnapshotLoader.ThreadSnapshotLoadResult),
              ),
          }),
          Effect.catchCause((cause) =>
            Effect.logWarning(
              "Could not load the bounded thread snapshot over HTTP; using the socket snapshot instead.",
            ).pipe(
              Effect.annotateLogs({ threadId, cause: Cause.pretty(cause) }),
              Effect.as({
                _tag: "unavailable",
              } satisfies ThreadSnapshotLoader.ThreadSnapshotLoadResult),
            ),
          ),
        );
      }),
    });
  }),
);
