import { useAtomValue } from "@effect/atom-react";
import * as DateTime from "effect/DateTime";
import { useGT, useMessages } from "gt-react-native";
import { Pressable } from "react-native";
import { StackActions, useNavigation } from "@react-navigation/native";
import { scopeThreadRef } from "@t3tools/client-runtime/environment";
import { isActiveSubagentStatus } from "@t3tools/client-runtime/state/subagentRuntime";
import { subagentThreadTarget } from "@t3tools/client-runtime/state/thread-subagents";
import type { EnvironmentId, OrchestrationV2TurnItem } from "@t3tools/contracts";
import { AppText as Text } from "../../components/ui/AppText";
import type { ThreadFeedEntry } from "../../lib/threadActivity";
import { useLinkedThreadReach } from "../../state/linkedThread";
import { environmentThreadDetails } from "../../state/threads";
import { subagentCardElapsed } from "./subagent-card-presentation";
import { SubagentProviderMark, useSubagentProvider } from "./SubagentRow";
import { SubagentStatusDot } from "./SubagentStatusDot";
import { resolveSubagentRowPresentation } from "./threadAgentsPresentation";
import { useOpenThreadInspector } from "./thread-inspector-navigation";
import { useVisibleElapsedClock } from "./use-visible-second-clock";
import { useOpenLinkedThreadRead } from "./useOpenLinkedThread";
import { WorkLogBlock, WorkLogIconSlot, WorkLogPressable } from "./work-log-layout";

type SubagentItem = Extract<OrchestrationV2TurnItem, { type: "subagent" }>;

function AgentMark({ environmentId, item }: { environmentId: EnvironmentId; item: SubagentItem }) {
  return <SubagentProviderMark provider={useSubagentProvider(environmentId, item)} size={16} />;
}

function AgentElapsed({ agent }: { agent: SubagentItem }) {
  const nowMs = useVisibleElapsedClock(
    isActiveSubagentStatus(agent.status) && agent.startedAt
      ? DateTime.toEpochMillis(agent.startedAt)
      : null,
  );
  const elapsed = subagentCardElapsed([agent], nowMs, useMessages());
  return elapsed ? (
    <Text className="text-xs tabular-nums text-foreground-muted">{elapsed}</Text>
  ) : null;
}

export function ThreadSubagentGroup(props: {
  readonly entry: Extract<ThreadFeedEntry, { type: "activity-group" }>;
  readonly onToggle: (groupId: string, anchorKey: string) => void;
  readonly environmentId: EnvironmentId;
}) {
  const gt = useGT();
  const messages = useMessages();
  const navigation = useNavigation();
  const openInspector = useOpenThreadInspector();
  const openLinkedRead = useOpenLinkedThreadRead();
  const { agentToggle: toggle, activities } = props.entry;
  const members = activities.flatMap(({ projectedItem }) =>
    projectedItem.item.type === "subagent" ? [projectedItem.item] : [],
  );
  const liveAgents = useAtomValue(
    environmentThreadDetails.threadAtom(scopeThreadRef(props.environmentId, members[0]!.threadId)),
    (thread) => thread?.projection.subagents,
  );
  const agents = members.map((item) => {
    const live = liveAgents?.find((agent) => agent.id === item.subagentId);
    return {
      ...item,
      status: live?.status ?? item.status,
      startedAt: live?.startedAt ?? item.startedAt,
      completedAt: live?.completedAt ?? item.completedAt,
      result: live?.result ?? item.result,
      progress: live?.progress ?? item.progress,
    };
  });
  const reach = useLinkedThreadReach(props.environmentId, agents);
  return (
    <WorkLogBlock continues={props.entry.continuesWorkLog}>
      {agents.map((agent) => {
        const presentation = resolveSubagentRowPresentation(agent, false, messages);
        // A task in a linked environment opens there, if this app is connected to it.
        const target = subagentThreadTarget(
          agent,
          props.environmentId,
          reach.ownConnection,
          reach.isLinked,
        );
        const canInspectNative =
          target === null &&
          agent.origin === "provider_native" &&
          agent.childThreadId === null &&
          !agent.remoteChild;
        return (
          <WorkLogPressable
            key={agent.id}
            accessible
            accessibilityRole={
              target !== null ? "link" : canInspectNative ? "button" : undefined
            }
            accessibilityHint={
              target !== null
                ? target.linked === undefined
                  ? gt("Opens this agent's thread")
                  : gt("Opens a read-only view of this agent's thread on {label}", {
                      label: target.linked.label,
                    })
                : canInspectNative
                  ? gt("Details")
                  : gt("Provider-managed agent")
            }
            disabled={target === null && !canInspectNative}
            onPress={() => {
              if (target === null) {
                if (!canInspectNative) return;
                navigation.navigate("NativeAgentDetails", {
                  environmentId: props.environmentId,
                  threadId: agent.threadId,
                  runId: agent.runId,
                  subagentId: agent.subagentId,
                });
                return;
              }
              if (target.linked !== undefined) {
                openLinkedRead(target, target.linked, agent.title, {
                  source: {
                    environmentId: props.environmentId,
                    threadId: members[0]!.threadId,
                  },
                });
                return;
              }
              if (
                openInspector(
                  { environmentId: props.environmentId, threadId: members[0]!.threadId },
                  {
                    type: "thread",
                    environmentId: target.environmentId,
                    threadId: target.threadId,
                  },
                )
              )
                return;
              navigation.dispatch(
                StackActions.push("Thread", {
                  environmentId: String(target.environmentId),
                  threadId: String(target.threadId),
                }),
              );
            }}
          >
            <WorkLogIconSlot>
              <AgentMark item={agent} environmentId={props.environmentId} />
            </WorkLogIconSlot>
            <Text
              numberOfLines={1}
              className="min-w-0 flex-1 font-t3-medium text-sm text-foreground"
            >
              {presentation.title}
            </Text>
            <AgentElapsed agent={agent} />
            <Text className="text-xs text-foreground-muted">{presentation.statusLabel}</Text>
            <SubagentStatusDot tone={presentation.tone} placement="sheet" />
          </WorkLogPressable>
        );
      })}
      {toggle ? (
        <Pressable
          accessibilityRole="button"
          accessibilityState={{ expanded: toggle.expanded }}
          accessibilityValue={{ text: toggle.summary }}
          onPress={() => props.onToggle(toggle.groupId, props.entry.id)}
          className="min-h-[44px] justify-center pl-8 active:opacity-70"
        >
          <Text className="text-sm text-foreground-muted">
            {toggle.expanded
              ? gt("Show less")
              : gt("{count, plural, one {Show {count} more} other {Show {count} more}}", {
                  count: toggle.count,
                })}
          </Text>
        </Pressable>
      ) : null}
    </WorkLogBlock>
  );
}
