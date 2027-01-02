import {
  readThreadBoard,
  type ThreadBoardMessage,
} from "@t3tools/client-runtime/operations/threadBoard";
import type { EnvironmentId, ThreadId } from "@t3tools/contracts";
import { useGT } from "gt-react-native";
import { useState } from "react";
import { Pressable, View } from "react-native";

import { AppText as Text } from "../../components/ui/AppText";

export function ThreadBoardSection(props: {
  readonly environmentId: EnvironmentId;
  readonly threadId: ThreadId;
}) {
  const gt = useGT();
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [messages, setMessages] = useState<ReadonlyArray<ThreadBoardMessage> | null>(null);

  const loadBoard = async () => {
    setLoading(true);
    setError(null);
    try {
      const response = await readThreadBoard(props.environmentId, {
        threadId: props.threadId,
        limit: 50,
      });
      setMessages(response.messages);
    } catch {
      setError(gt("Could not load board"));
    }
    setLoading(false);
  };

  const toggle = () => {
    const next = !open;
    setOpen(next);
    if (next && messages === null && !loading) {
      void loadBoard();
    }
  };

  return (
    <View className="mt-4 overflow-hidden rounded-[18px] border-continuous border-border bg-grouped-card px-4 py-3">
      <View className="flex-row items-center justify-between gap-2">
        <Text textRole="label" className="font-t3-semibold text-foreground">
          {gt("Team board")}
        </Text>
        <View className="flex-row items-center gap-3">
          {open ? (
            <Pressable
              accessibilityRole="button"
              hitSlop={8}
              disabled={loading}
              onPress={() => void loadBoard()}
            >
              <Text textRole="label" className="font-t3-medium text-accent">
                {gt("Refresh")}
              </Text>
            </Pressable>
          ) : null}
          <Pressable accessibilityRole="button" hitSlop={8} onPress={toggle}>
            <Text textRole="label" className="font-t3-medium text-foreground-secondary">
              {open ? gt("Hide") : gt("Show")}
            </Text>
          </Pressable>
        </View>
      </View>
      {!open ? null : loading && messages === null ? (
        <Text textRole="caption" className="mt-2 text-foreground-muted">
          {gt("Loading…")}
        </Text>
      ) : error !== null ? (
        <Text textRole="caption" className="mt-2 text-status-error">
          {error}
        </Text>
      ) : messages && messages.length > 0 ? (
        <View className="mt-2 gap-2">
          {messages.map((item) => (
            <View
              key={item.id}
              className="rounded-xl border border-border/60 bg-background/60 px-3 py-2"
            >
              <Text textRole="caption" className="font-t3-medium text-foreground-secondary">
                {item.sender}
                {item.group ? ` · ${item.group}` : ""}
                {item.mentions && item.mentions.length > 0
                  ? ` → ${item.mentions.map((m) => `@${m}`).join(" ")}`
                  : ""}
              </Text>
              <Text textRole="body" className="mt-0.5 text-foreground">
                {item.text}
              </Text>
            </View>
          ))}
        </View>
      ) : (
        <Text textRole="caption" className="mt-2 text-foreground-muted">
          {gt("No board messages yet.")}
        </Text>
      )}
    </View>
  );
}
