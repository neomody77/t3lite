import type { ThreadStructure } from "@t3tools/client-runtime/state/shell";

// A saved message can still be queued. Execution or promotion can arrive before
// the old queued run disappears from a reconnect snapshot.
export function reconcileQueuedRuns(projection: ThreadStructure): ThreadStructure {
  const { runs, attempts, visibleTurnItems, thread } = projection;
  if (!runs.some((run) => run.status === "queued")) return projection;
  const startedRunIds = new Set(
    attempts.filter((attempt) => attempt.startedAt != null).map((attempt) => attempt.runId),
  );
  const dispatched = new Set(
    runs
      .filter((run) => run.threadId === thread.id && run.startedAt != null)
      .map((run) => run.userMessageId),
  );
  for (const { item } of visibleTurnItems) {
    if (
      item.type === "user_message" &&
      item.threadId === thread.id &&
      item.inputIntent === "promoted_queued_to_steer"
    )
      dispatched.add(item.messageId);
  }
  const remaining = runs.filter(
    (run) =>
      run.status !== "queued" ||
      (run.threadId === thread.id &&
        run.activeAttemptId == null &&
        !startedRunIds.has(run.id) &&
        !dispatched.has(run.userMessageId)),
  );
  return remaining.length === runs.length ? projection : { ...projection, runs: remaining };
}
