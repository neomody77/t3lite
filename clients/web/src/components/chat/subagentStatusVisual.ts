import type { OrchestrationV2TurnItem } from "@t3tools/contracts";
import { msg } from "gt-react";

const STATUS_VISUALS: Record<
  OrchestrationV2TurnItem["status"],
  { dotClass: string; label: string }
> = {
  pending: { dotClass: "bg-info", label: msg("Queued", { $context: "subagent status" }) },
  running: { dotClass: "bg-info", label: msg("Running", { $context: "subagent status" }) },
  waiting: { dotClass: "bg-info", label: msg("Waiting", { $context: "subagent status" }) },
  idle: {
    dotClass: "bg-muted-foreground/50",
    label: msg("Idle · resumable", { $context: "subagent status" }),
  },
  completed: { dotClass: "bg-success", label: msg("Completed", { $context: "subagent status" }) },
  failed: { dotClass: "bg-destructive", label: msg("Failed", { $context: "subagent status" }) },
  cancelled: {
    dotClass: "bg-muted-foreground/60",
    label: msg("Stopped", { $context: "subagent status" }),
  },
  interrupted: {
    dotClass: "bg-muted-foreground/60",
    label: msg("Stopped", { $context: "subagent status" }),
  },
};

export function subagentStatusVisual(status: OrchestrationV2TurnItem["status"]) {
  return STATUS_VISUALS[status];
}
