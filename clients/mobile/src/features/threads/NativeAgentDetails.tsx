import { useAtomValue } from "@effect/atom-react";
import { useNavigation, type StaticScreenProps } from "@react-navigation/native";
import { scopeThreadRef } from "@t3tools/client-runtime/environment";
import { isActiveSubagentStatus } from "@t3tools/client-runtime/state/subagentRuntime";
import type { OrchestrationV2Subagent } from "@t3tools/contracts";
import { useGT, useMessages } from "gt-react-native";
import { ScrollView, View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { AppBar } from "../../components/ui/AppBar";
import { AppText as Text } from "../../components/ui/AppText";
import { ErrorText } from "../../components/ui/ErrorText";
import { ScreenContent } from "../../components/ui/ScreenContent";
import { environmentThreadDetails } from "../../state/threads";
import type { NativeAgentTarget } from "./NativeAgentDetailsButton";
import { NativeAgentPrompt, NativeAgentReply } from "./NativeAgentMessages";
import { nativeAgentActivity } from "./nativeAgentActivity";
import { subagentCardElapsed } from "./subagent-card-presentation";
import { NativeAgentWorkLog } from "./thread-work-log-content";
import { rowStatusLabel } from "./threadAgentsPresentation";
import { useVisibleSecondClock } from "./use-visible-second-clock";

type Agent = Pick<
  OrchestrationV2Subagent,
  | "title"
  | "status"
  | "startedAt"
  | "completedAt"
  | "prompt"
  | "activitySteps"
  | "progress"
  | "result"
>;

function NativeAgentHeader({ agent }: { agent: Agent | undefined }) {
  const gt = useGT();
  const navigation = useNavigation();
  const messages = useMessages();
  const now = useVisibleSecondClock(!!agent && isActiveSubagentStatus(agent.status));
  const elapsed = agent && subagentCardElapsed([agent], now, messages);
  return (
    <AppBar
      title={agent?.title?.trim() || gt("Subagent")}
      subtitle={[agent && rowStatusLabel(agent.status, messages), elapsed, gt("Read-only")]
        .filter(Boolean)
        .join(" · ")}
      hideBottomBorder
      onBack={() => navigation.goBack()}
    />
  );
}

export function NativeAgentDetails({ route }: StaticScreenProps<NativeAgentTarget>) {
  const { environmentId, threadId, runId, subagentId } = route.params;
  const gt = useGT();
  const insets = useSafeAreaInsets();
  const agent = useAtomValue(
    environmentThreadDetails.threadAtom(scopeThreadRef(environmentId, threadId)),
    (thread): Agent | undefined => {
      const projection = thread?.projection;
      const live = projection?.subagents.find(
        (task) =>
          task.id === subagentId &&
          task.threadId === threadId &&
          task.runId === runId &&
          task.origin === "provider_native" &&
          task.childThreadId === null,
      );
      if (live) return live;
      // Older pages can contain an inline item without a separate subagent record.
      const item = projection?.turnItems.find(
        (row) =>
          row.type === "subagent" &&
          row.subagentId === subagentId &&
          row.threadId === threadId &&
          row.runId === runId &&
          row.origin === "provider_native" &&
          row.childThreadId === null,
      );
      return item?.type === "subagent" ? item : undefined;
    },
  );
  const active = !!agent && isActiveSubagentStatus(agent.status);
  const rows = agent ? nativeAgentActivity(agent, active) : [];
  const context = { environmentId, threadId };
  return (
    <View className="flex-1 bg-screen" collapsable={false}>
      <NativeAgentHeader agent={agent} />
      <ScreenContent surface="canvas">
        <ScrollView
          className="flex-1 bg-thread-canvas"
          contentInsetAdjustmentBehavior="automatic"
          contentContainerStyle={{ paddingBottom: Math.max(16, insets.bottom) + 16 }}
          contentContainerClassName="gap-4 px-4 pt-4"
        >
          {!agent ? (
            <Text className="text-sm text-foreground-muted">
              {gt("The conversation couldn't be displayed")}
            </Text>
          ) : null}
          {agent?.prompt.trim() ? <NativeAgentPrompt {...context} text={agent.prompt} /> : null}
          {agent && (rows.length > 0 || active) ? (
            <NativeAgentWorkLog
              rows={rows}
              active={active}
              truncated={(agent.activitySteps?.[0]?.seq ?? 1) > 1}
            />
          ) : null}
          {agent?.result?.trim() ? (
            agent.status === "failed" ? (
              <ErrorText
                selectable
                threadId={threadId}
                enabled
                className="text-sm leading-5 text-destructive"
              >
                {agent.result}
              </ErrorText>
            ) : (
              <NativeAgentReply {...context} text={agent.result} />
            )
          ) : null}
        </ScrollView>
      </ScreenContent>
    </View>
  );
}
