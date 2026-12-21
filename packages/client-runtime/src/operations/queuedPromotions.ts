import {
  CommandId,
  MessageId,
  RunId,
  ThreadId,
  type EnvironmentId,
  type OrchestrationV2ThreadProjection,
} from "@t3tools/contracts";
import * as Clock from "effect/Clock";
import * as Effect from "effect/Effect";
import * as Option from "effect/Option";
import * as PartitionedSemaphore from "effect/PartitionedSemaphore";
import * as Schema from "effect/Schema";
import type { EnvironmentCacheStore } from "../platform/persistence.ts";

type Store = NonNullable<EnvironmentCacheStore["Service"]["queuedPromotions"]>;
const Promotion = Schema.Struct({
  commandId: CommandId,
  threadId: ThreadId,
  queuedRunId: RunId,
  messageId: MessageId,
  targetRunId: RunId,
  createdAt: Schema.Number,
});
export type Promotion = typeof Promotion.Type;
const document = Schema.fromJsonString(Schema.Array(Promotion));
const decode = Schema.decodeUnknownOption(document);
const encode = Schema.encodeSync(document);
const lock = PartitionedSemaphore.makeUnsafe<EnvironmentId>({ permits: 1 });
const maxAge = 7 * 24 * 60 * 60_000;
let revision = 0;

// Keep disk operations out of the dispatch wait. A synchronized thread can confirm
// the promotion while the original socket is still waiting for its reply.
function update(
  store: Store,
  environmentId: EnvironmentId,
  change: (entries: readonly Promotion[], now: number) => readonly Promotion[],
) {
  return lock.withPermit(environmentId)(
    Effect.gen(function* () {
      const raw = yield* store.load(environmentId);
      const now = yield* Clock.currentTimeMillis;
      const entries = Option.getOrElse(Option.flatMap(raw, decode), () => []);
      const next = change(
        entries.filter((entry) => entry.createdAt <= now && now - entry.createdAt < maxAge),
        now,
      ).slice(-128);
      const payload = next.length ? encode(next) : null;
      if (payload !== Option.getOrNull(raw)) {
        yield* store.save(environmentId, payload);
        revision++;
      }
      return next;
    }),
  );
}

export function preparePromotion(
  store: Store,
  environmentId: EnvironmentId,
  input: Omit<Promotion, "createdAt">,
) {
  const matches = (entry: Promotion) =>
    entry.threadId === input.threadId && entry.queuedRunId === input.queuedRunId;
  let retry = false;
  return update(store, environmentId, (entries, now) => {
    retry = entries.some(matches);
    return retry ? entries : [...entries, { ...input, createdAt: now }];
  }).pipe(Effect.map((entries) => ({ entry: entries.find(matches)!, retry })));
}

export function forgetPromotion(store: Store, environmentId: EnvironmentId, promotion: Promotion) {
  return update(store, environmentId, (entries) =>
    entries.filter(
      (entry) => entry.threadId !== promotion.threadId || entry.commandId !== promotion.commandId,
    ),
  ).pipe(Effect.ignore);
}

export function promotionOutcome(entry: Promotion, projection: OrchestrationV2ThreadProjection) {
  if (projection.thread.id !== entry.threadId) return "unknown";
  const queued = projection.runs.find((run) => run.id === entry.queuedRunId);
  if (queued && queued.userMessageId !== entry.messageId) return "obsolete";
  if (
    projection.messages.some(
      (message) =>
        message.role === "user" &&
        message.id === entry.messageId &&
        message.runId === entry.targetRunId,
    ) ||
    projection.turnItems.some(
      (item) =>
        item.type === "user_message" &&
        item.inputIntent === "promoted_queued_to_steer" &&
        item.messageId === entry.messageId &&
        item.runId === entry.targetRunId,
    ) ||
    (queued?.status === "queued" && queued.steerWhenReadyRunId === entry.targetRunId)
  )
    return "confirmed";
  // A bounded snapshot may omit either run. Absence is never an acknowledgement.
  if (queued && queued.status !== "queued") return "obsolete";
  // Keep the original target while the message is still queued. A retry after
  // a turn change must report that change before a new promotion can be made.
  return "unknown";
}

const listeners = new Set<
  (environmentId: EnvironmentId, entry: Promotion, confirmed: boolean) => boolean
>();
export function watchPromotion(environmentId: EnvironmentId, entry: Promotion) {
  let confirmed = false;
  const listener = (env: EnvironmentId, other: Promotion, accepted: boolean) => {
    if (
      environmentId === env &&
      entry.threadId === other.threadId &&
      entry.commandId === other.commandId &&
      entry.targetRunId === other.targetRunId &&
      entry.queuedRunId === other.queuedRunId &&
      entry.messageId === other.messageId
    ) {
      if (accepted) confirmed = true;
      return true;
    }
    return false;
  };
  listeners.add(listener);
  return { confirmed: () => confirmed, close: () => listeners.delete(listener) };
}

// Each live thread loads once after process recreation, then only after a journal
// change. Normal streamed tokens do not cause database reads.
export function observePromotions(
  store: Store | undefined,
  environmentId: EnvironmentId,
  threadId: ThreadId,
) {
  let seen = -1;
  let pending: readonly Promotion[] = [];
  return Effect.fnUntraced(
    function* (projection: OrchestrationV2ThreadProjection | null) {
      if (!store) return;
      if (seen !== revision) {
        const before = revision;
        const entries = yield* update(store, environmentId, (entries) => entries);
        pending = entries.filter((entry) => entry.threadId === threadId);
        seen = before;
      }
      for (const entry of pending) {
        const outcome = projection ? promotionOutcome(entry, projection) : "obsolete";
        if (outcome === "unknown") continue;
        // A cancellation event can precede the message update in the same promotion.
        // Keep the identity until the dispatch settles or that update arrives.
        let inFlight = false;
        for (const listener of listeners) {
          if (listener(environmentId, entry, outcome === "confirmed")) inFlight = true;
        }
        if (!projection || !inFlight || outcome === "confirmed")
          yield* forgetPromotion(store, environmentId, entry);
      }
    },
    (effect) => effect.pipe(Effect.ignore),
  );
}
