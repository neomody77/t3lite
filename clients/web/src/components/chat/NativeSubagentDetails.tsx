import { useAtomValue } from "@effect/atom-react";
import { scopeThreadRef } from "@t3tools/client-runtime/environment";
import { formatSubagentDisplayTitle } from "@t3tools/client-runtime/state/subagent-display";
import type {
  EnvironmentId,
  OrchestrationV2Subagent,
  OrchestrationV2TurnItem,
} from "@t3tools/contracts";
import * as DateTime from "effect/DateTime";
import { useGT, useMessages } from "gt-react";
import { SquareIcon } from "lucide-react";
import { useState } from "react";
import { useClientSettings } from "../../hooks/useSettings";
import type { TimelineEntry } from "../../session-logic";
import { environmentThreadDetails, threadEnvironment } from "../../state/threads";
import { useAtomCommand } from "../../state/use-atom-command";
import { formatFullTimestamp } from "../../timestampFormat";
import { Button } from "../ui/button";
import {
  Dialog,
  DialogDescription,
  DialogHeader,
  DialogPanel,
  DialogPopup,
  DialogTitle,
} from "../ui/dialog";
import { toastManager } from "../ui/toast";
import { AgentElapsed } from "./AgentElapsed";
import { subagentStatusVisual } from "./subagentStatusVisual";

type NativeTask = OrchestrationV2Subagent | Extract<OrchestrationV2TurnItem, { type: "subagent" }>;
type InlineItem = Extract<OrchestrationV2TurnItem, { type: "subagent" }>;
export type InlineSelection = { item: InlineItem; local: boolean };

function useInlineAgent(environmentId: EnvironmentId, item: InlineItem, local: boolean) {
  const live = useAtomValue(
    environmentThreadDetails.threadAtom(scopeThreadRef(environmentId, item.threadId)),
    (thread) =>
      thread?.projection.subagents.find(
        (agent) =>
          agent.threadId === item.threadId &&
          agent.runId === item.runId &&
          agent.id === item.subagentId,
      ),
  );
  const agent =
    local &&
    live &&
    DateTime.toEpochMillis(live.updatedAt) >= DateTime.toEpochMillis(item.updatedAt)
      ? live
      : item;
  return { agent, live };
}

export function InlineSubagentDetails({
  environmentId,
  selection,
  entries,
  canStopThread = true,
  onClose,
}: {
  environmentId: EnvironmentId;
  selection: InlineSelection;
  entries: readonly TimelineEntry[];
  canStopThread?: boolean;
  onClose: () => void;
}) {
  // The completed item can replace the running row even after its work group collapses.
  const { item: source, local } = selection;
  let item = source;
  for (const entry of entries) {
    if (entry.kind !== "event") continue;
    const candidate = entry.projectedItem.item;
    if (
      candidate.type === "subagent" &&
      candidate.threadId === source.threadId &&
      candidate.runId === source.runId &&
      candidate.subagentId === source.subagentId &&
      (entry.projectedItem.visibility === "local") === local &&
      DateTime.toEpochMillis(candidate.updatedAt) >= DateTime.toEpochMillis(item.updatedAt)
    ) {
      item = candidate;
    }
  }
  const { agent, live } = useInlineAgent(environmentId, item, local);
  const canStop =
    canStopThread &&
    local &&
    live !== undefined &&
    live.threadId === item.threadId &&
    live.origin === "provider_native" &&
    live.childThreadId === null &&
    !live.remoteChild &&
    live.runId != null &&
    live.runId === item.runId &&
    live.status === "running" &&
    agent.status === "running" &&
    live.canStop === true &&
    agent.canStop === true;
  return (
    <NativeSubagentDetails
      agent={{
        ...agent,
        title: agent.title ?? item.title ?? source.title,
        prompt: (agent.prompt ?? "").trim() || (item.prompt ?? "").trim() || (source.prompt ?? "").trim(),
      }}
      {...(canStop ? { environmentId, subagentId: item.subagentId } : {})}
      onClose={onClose}
    />
  );
}

export function NativeSubagentDetails({
  agent,
  environmentId,
  subagentId,
  onClose,
}: {
  agent: NativeTask;
  environmentId?: EnvironmentId;
  subagentId?: InlineItem["subagentId"];
  onClose: () => void;
}) {
  const gt = useGT();
  const m = useMessages();
  const timestampFormat = useClientSettings((settings) => settings.timestampFormat);
  const interrupt = useAtomCommand(threadEnvironment.interruptTurn);
  const [stopping, setStopping] = useState(false);
  const steps = agent.activitySteps ?? [];
  const { status, startedAt, completedAt } = agent;
  const title = formatSubagentDisplayTitle(agent.title || gt("Subagent"));
  const canStop =
    environmentId !== undefined &&
    subagentId !== undefined &&
    status === "running" &&
    agent.canStop === true;

  async function stop() {
    if (!canStop || stopping) return;
    setStopping(true);
    const response = await interrupt({
      environmentId,
      input: { threadId: agent.threadId, subagentId },
    });
    setStopping(false);
    if (response._tag === "Failure") {
      toastManager.add({ type: "error", title: gt("Could not stop subagent") });
    }
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogPopup className="max-h-[min(36rem,75dvh)] max-w-xl">
        <DialogHeader>
          <DialogTitle>
            <span className="me-6 block truncate">{title}</span>
          </DialogTitle>
          <DialogDescription>{gt("Read-only task summary")}</DialogDescription>
          <div className="flex items-center justify-between gap-2 text-xs tabular-nums">
            <div className="flex gap-2">
              <span className={status === "failed" ? "text-destructive" : undefined}>
                {m(subagentStatusVisual(status).label)}
              </span>
              <AgentElapsed
                agent={{
                  status,
                  startedAt: startedAt && DateTime.formatIso(startedAt),
                  completedAt: completedAt && DateTime.formatIso(completedAt),
                }}
              />
            </div>
            {canStop ? (
              <Button
                size="xs"
                variant="outline"
                disabled={stopping}
                aria-label={gt("Stop subagent {threadTitle}", { threadTitle: title })}
                onClick={() => void stop()}
              >
                <SquareIcon aria-hidden className="size-3 fill-current" />
                {gt("Stop")}
              </Button>
            ) : null}
          </div>
        </DialogHeader>
        <DialogPanel>
          <div className="space-y-4 text-sm leading-relaxed wrap-anywhere">
            {(agent.prompt ?? "").trim() && (
              <section>
                <h3 className="mb-1 font-medium">{gt("Prompt")}</h3>
                <p className="whitespace-pre-wrap">{agent.prompt}</p>
              </section>
            )}
            {steps.length > 0 || agent.progress?.trim() ? (
              <section>
                <h3 className="mb-1 font-medium">{gt("Activity")}</h3>
                {steps.length ? (
                  <>
                    {steps[0]!.seq > 1 && (
                      <p className="text-xs text-muted-foreground">
                        {gt("Only recent steps are available.")}
                      </p>
                    )}
                    <ol className="divide-y divide-border/60">
                      {steps.map((step) => (
                        <li key={step.seq} className="py-2">
                          <div className="flex flex-wrap items-baseline gap-x-2 text-xs text-muted-foreground tabular-nums">
                            <time dateTime={step.at}>
                              {formatFullTimestamp(step.at, timestampFormat)}
                            </time>
                            {step.status !== "info" && (
                              <span
                                className={
                                  step.status === "failed" ? "text-destructive" : undefined
                                }
                              >
                                {m(subagentStatusVisual(step.status).label)}
                              </span>
                            )}
                          </div>
                          <div
                            className={
                              step.kind === "tool" ? "font-mono text-xs" : "whitespace-pre-wrap"
                            }
                          >
                            {step.label}
                          </div>
                          {step.detail?.command ? (
                            <pre className="mt-1 overflow-x-auto rounded-md bg-muted/60 px-2 py-1 font-mono text-2xs leading-snug text-foreground/90 whitespace-pre-wrap break-all">
                              {step.detail.command}
                            </pre>
                          ) : step.detail?.filePath ? (
                            <div className="mt-0.5 truncate font-mono text-2xs text-muted-foreground">
                              {step.detail.filePath}
                              {step.detail.pattern ? ` · ${step.detail.pattern}` : ""}
                            </div>
                          ) : null}
                          {step.detail?.output ? (
                            <pre className="mt-1 max-h-40 overflow-auto rounded-md bg-muted/40 px-2 py-1 font-mono text-2xs leading-snug text-muted-foreground whitespace-pre-wrap break-all">
                              {step.detail.output}
                            </pre>
                          ) : null}
                        </li>
                      ))}
                    </ol>
                  </>
                ) : (
                  <p className="whitespace-pre-wrap">{agent.progress}</p>
                )}
              </section>
            ) : null}
            {agent.result?.trim() && (
              <section>
                <h3 className="mb-1 font-medium">{gt("Summary")}</h3>
                <p className="whitespace-pre-wrap">{agent.result}</p>
              </section>
            )}
          </div>
        </DialogPanel>
      </DialogPopup>
    </Dialog>
  );
}
