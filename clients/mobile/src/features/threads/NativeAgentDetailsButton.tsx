import { StackActions, useNavigation } from "@react-navigation/native";
import type { EnvironmentId, OrchestrationV2Subagent } from "@t3tools/contracts";
import { useGT } from "gt-react-native";
import type { ReactNode } from "react";
import { Pressable } from "react-native";

export type NativeAgentTarget = Pick<OrchestrationV2Subagent, "threadId" | "runId"> & {
  readonly environmentId: EnvironmentId;
  readonly subagentId: OrchestrationV2Subagent["id"];
};

export function NativeAgentDetailsButton(
  props: NativeAgentTarget & {
    readonly fromSheet?: boolean;
    readonly children: ReactNode;
  },
) {
  const gt = useGT();
  const navigation = useNavigation();
  const { environmentId, threadId, runId, subagentId } = props;
  const open = () => {
    // Keep prompts/results out of navigation state. Replace only the picker, never the chat.
    const target = { environmentId, threadId, runId, subagentId };
    if (props.fromSheet) navigation.dispatch(StackActions.replace("NativeAgentDetails", target));
    else navigation.navigate("NativeAgentDetails", target);
  };
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityHint={gt("Details")}
      onPress={open}
      className="min-w-0 active:opacity-70"
    >
      {props.children}
    </Pressable>
  );
}
