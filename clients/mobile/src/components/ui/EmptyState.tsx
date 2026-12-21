import { View } from "react-native";
import type { ReactNode } from "react";

import { AppText as Text } from "./AppText";
import { ErrorText } from "./ErrorText";
import { Button } from "./Button";

export function EmptyState(props: {
  readonly title: string;
  readonly detail: string;
  readonly actionLabel?: string;
  readonly onAction?: () => void;
  readonly action?: ReactNode;
  readonly variant?: "card" | "plain";
  readonly error?: boolean;
  readonly threadId?: string;
}) {
  const Detail = props.error ? ErrorText : Text;
  const copyProps = props.error
    ? {
        ...(props.threadId ? { threadId: props.threadId } : {}),
        copyText: `${props.title}\n\n${props.detail}`,
      }
    : {};
  if (props.variant === "plain") {
    return (
      <View className="items-center px-8 py-8">
        <Text textRole="title" className="text-center font-t3-bold text-foreground">
          {props.title}
        </Text>
        <Detail
          {...copyProps}
          textRole="body"
          className="mt-2 text-center font-sans leading-normal text-foreground-muted"
        >
          {props.detail}
        </Detail>
        {props.action ? (
          <View className="mt-5">{props.action}</View>
        ) : props.actionLabel && props.onAction ? (
          <View className="mt-5">
            <Button tone="primary" label={props.actionLabel} onPress={props.onAction} />
          </View>
        ) : null}
      </View>
    );
  }

  return (
    <View className="rounded-[22px] border border-border bg-card p-5">
      <Text textRole="headline" className="font-t3-bold text-foreground">
        {props.title}
      </Text>
      <Detail
        {...copyProps}
        textRole="footnote"
        className="mt-2 font-sans leading-relaxed text-foreground-muted"
      >
        {props.detail}
      </Detail>
      {props.action ? (
        <View className="mt-4 self-start">{props.action}</View>
      ) : props.actionLabel && props.onAction ? (
        <View className="mt-4 self-start">
          <Button tone="primary" label={props.actionLabel} onPress={props.onAction} />
        </View>
      ) : null}
    </View>
  );
}
