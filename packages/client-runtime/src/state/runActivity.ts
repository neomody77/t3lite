import type { OrchestrationV2RunStatus, OrchestrationV2TurnItem, RunId } from "@t3tools/contracts";
import { isOrchestrationV2WorkActive } from "@t3tools/contracts";
import * as DateTime from "effect/DateTime";

// Optimistic messages and older work entries may have no projected turn item.
type ActivityEntry =
  | OrchestrationV2TurnItem
  | {
      readonly runId: RunId | null;
      readonly updatedAt: string;
      readonly role: "user" | "assistant" | "system" | "work";
      readonly streaming?: boolean;
      readonly text?: string;
      readonly inputIntent?: string | undefined;
    };

export function runCanShowActivity(status: OrchestrationV2RunStatus | undefined) {
  // A completed run may still be the latest while a new prompt is starting.
  return (
    status !== "interrupted" &&
    status !== "cancelled" &&
    status !== "failed" &&
    status !== "rolled_back"
  );
}

function synchronousAgent(item: OrchestrationV2TurnItem) {
  if (item.type !== "dynamic_tool" || item.toolName !== "Agent" || item.status !== "running")
    return false;
  const input = item.input;
  return (
    typeof input === "object" &&
    input !== null &&
    !Array.isArray(input) &&
    ("run_in_background" in input
      ? input.run_in_background === false
      : "prompt" in input && typeof input.prompt === "string" && input.prompt.length > 0)
  );
}

function updatedAt(entry: ActivityEntry) {
  if (typeof entry.updatedAt === "string") return Date.parse(entry.updatedAt);
  return entry.updatedAt ? DateTime.toEpochMillis(entry.updatedAt) : NaN;
}

/** Read the active run newest first, before tool visibility and folding. A delta
 * updates an existing message in place, so position alone cannot identify output. */
export function deriveRunActivity(entries: Iterable<ActivityEntry>, runId: RunId | null) {
  let boundary = -Infinity;
  let waitingOn = 0;
  let childTail = runId !== null;
  let approval = false;
  let streaming = false;
  for (const entry of entries) {
    const assistant =
      "type" in entry ? entry.type === "assistant_message" : entry.role === "assistant";
    if (entry.runId !== runId && !(assistant && runId === null && boundary === -Infinity)) break;

    if (assistant) {
      if ("streaming" in entry && entry.streaming) {
        // At the tail the streaming row itself owns the slot, including its empty placeholder.
        streaming =
          boundary === -Infinity ||
          ("text" in entry && !!entry.text && updatedAt(entry) > boundary);
        break;
      }
      // A finished status message can follow the children while the parent waits.
      if (!childTail || waitingOn > 0) break;
    } else if ("type" in entry ? entry.type === "user_message" : entry.role === "user") {
      if (
        !("inputIntent" in entry) ||
        (entry.inputIntent !== "steer" && entry.inputIntent !== "promoted_queued_to_steer")
      )
        break;
    } else {
      if (
        "type" in entry &&
        entry.type === "approval_request" &&
        isOrchestrationV2WorkActive(entry.status)
      )
        approval = true;
      if (childTail && "type" in entry && entry.type === "subagent") {
        if (!entry.background && isOrchestrationV2WorkActive(entry.status)) waitingOn++;
      } else if (childTail && "type" in entry && synchronousAgent(entry)) {
        waitingOn++;
      } else {
        childTail = false;
      }
    }
    boundary = Math.max(boundary, updatedAt(entry));
  }
  return { streaming, waitingOn: streaming ? 0 : waitingOn, approval };
}
