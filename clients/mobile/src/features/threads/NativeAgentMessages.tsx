import type { EnvironmentId, ThreadId } from "@t3tools/contracts";
import { useState } from "react";
import { View } from "react-native";
import { AppText } from "../../components/ui/AppText";
import { useAppearancePreferences } from "../settings/appearance/AppearancePreferencesProvider";
import type { MarkdownImageRenderer } from "../../native/SelectableMarkdownText";
import { CollapsibleUserMessageBody } from "./CollapsibleUserMessageBody";
import {
  AssistantMarkdownBlocks,
  hasWideMessageBlock,
  MessageActions,
  MessageCopyButton,
  useMarkdownStyles,
  useReplyActionSize,
  UserBubble,
  UserBubbleBody,
  UserMarkdownText,
} from "./ChatMessageContent";

type AgentMessageProps = {
  readonly environmentId: EnvironmentId;
  readonly threadId: ThreadId;
  readonly text: string;
};

// An empty renderer result or unresolved inline source falls back to the original URL.
const renderImage: MarkdownImageRenderer = ({ alt }) => <AppText>{alt ?? ""}</AppText>;
const readOnlyLinks = {
  onLinkPress: () => {},
  resolveImageSource: () => ({
    uri: "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7",
  }),
};

export function NativeAgentPrompt({ text }: AgentMessageProps) {
  const [expanded, setExpanded] = useState(false);
  const theme = useAppearancePreferences().themeVariables;
  const styles = useMarkdownStyles();
  const color = theme["--color-user-bubble"];
  return (
    <View className="items-end">
      <UserBubble
        color={color}
        style={{ maxWidth: "85%", width: hasWideMessageBlock(text) ? "85%" : undefined }}
      >
        <UserBubbleBody>
          <CollapsibleUserMessageBody
            collapsible
            expanded={expanded}
            onToggle={() => setExpanded((value) => !value)}
            bubbleColor={color}
          >
            <UserMarkdownText
              markdown={text}
              textStyle={styles.user.nativeTextStyle}
              renderImage={renderImage}
              {...readOnlyLinks}
            />
          </CollapsibleUserMessageBody>
        </UserBubbleBody>
      </UserBubble>
      <MessageActions role="user">
        <MessageCopyButton
          text={text}
          tintColor={theme["--color-icon-subtle"]}
          buttonSize={28}
          iconSize={13}
        />
      </MessageActions>
    </View>
  );
}

export function NativeAgentReply({ text }: AgentMessageProps) {
  const styles = useMarkdownStyles();
  const theme = useAppearancePreferences().themeVariables;
  const size = useReplyActionSize();
  return (
    <View className="w-full px-1">
      <AssistantMarkdownBlocks
        markdown={text}
        markdownStyles={styles.assistant}
        linkHandlers={readOnlyLinks}
        renderImage={renderImage}
        models={[]}
      />
      <MessageActions role="assistant">
        <MessageCopyButton
          text={text}
          tintColor={theme["--color-icon-subtle"]}
          buttonSize={size.button}
          iconSize={size.icon}
        />
      </MessageActions>
    </View>
  );
}
