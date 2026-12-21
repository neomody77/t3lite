import { isActiveSubagentStatus } from "@t3tools/client-runtime/state/subagentRuntime";
import type { OrchestrationV2Subagent } from "@t3tools/contracts";
import { formatDuration } from "@t3tools/shared/orchestrationTimingCopy";
import * as DateTime from "effect/DateTime";

import { m, type MessageResolver } from "../../i18n/messages";

export function subagentCardElapsed(
  agents: ReadonlyArray<Pick<OrchestrationV2Subagent, "status" | "startedAt" | "completedAt">>,
  nowMs: number,
  resolve: MessageResolver = m,
): string | null {
  const starts = agents.flatMap((agent) =>
    agent.startedAt ? [DateTime.toEpochMillis(agent.startedAt)] : [],
  );
  if (starts.length === 0) return null;
  const live = agents.some((agent) => isActiveSubagentStatus(agent.status));
  if (!live && agents.some((agent) => agent.completedAt === null)) return null;
  const ends = agents.flatMap((agent) =>
    agent.completedAt ? [DateTime.toEpochMillis(agent.completedAt)] : [],
  );
  const duration = (live ? nowMs : Math.max(...ends)) - Math.min(...starts);
  return duration > 0 ? formatDuration(duration, resolve) : null;
}

type CardFields = Pick<
  OrchestrationV2Subagent,
  | "title"
  | "prompt"
  | "activitySteps"
  | "progress"
  | "result"
  | "startedAt"
  | "completedAt"
  | "updatedAt"
  | "status"
  | "canStop"
>;

export function subagentCardState(item: CardFields, live?: CardFields) {
  if (!live || DateTime.toEpochMillis(item.updatedAt) > DateTime.toEpochMillis(live.updatedAt))
    return item;
  return {
    title: live.title ?? item.title,
    prompt: live.prompt || item.prompt,
    activitySteps: live.activitySteps ?? item.activitySteps,
    progress: live.progress ?? item.progress,
    result: live.result ?? (live.status === item.status ? item.result : null),
    canStop: live.canStop,
    startedAt: live.startedAt ?? item.startedAt,
    completedAt: live.completedAt,
    updatedAt: live.updatedAt,
    status: live.status,
  };
}
