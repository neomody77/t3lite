import { useMemo, type ReactNode } from "react";
import { ScrollView, Text as RNText, View } from "react-native";
import { isJsonToolText, type toolCallLines } from "@t3tools/client-runtime/work-log/item-detail";
import { useMarkdownCodeHighlight } from "./markdownCodeHighlightState";
import { highlightCommand, type HighlightedLines } from "../../lib/highlights";
import {
  commandHighlightLanguage,
  withVisibleControlCharacters,
} from "@t3tools/client-runtime/work-log/command-label";
import { AppText as Text } from "../../components/ui/AppText";

function ToolCodeText({
  code,
  language,
  theme,
}: {
  readonly code: string;
  readonly language: "typescript" | "html" | "json";
  readonly theme: "light" | "dark";
}) {
  const lines = useMarkdownCodeHighlight({ code, language, theme, enabled: true });
  return <HighlightedCodeText code={code} lines={lines} />;
}

function CommandCodeText({
  command,
  theme,
}: {
  readonly command: string;
  readonly theme: "light" | "dark";
}) {
  const code = withVisibleControlCharacters(command.trim());
  const lines = useMemo(
    () => highlightCommand(code, commandHighlightLanguage(code), theme),
    [code, theme],
  );
  return <HighlightedCodeText code={code} lines={lines} />;
}

function HighlightedCodeText({
  code,
  lines,
}: {
  readonly code: string;
  readonly lines: HighlightedLines | null;
}) {
  let offset = 0;
  const highlighted = lines?.flatMap((line, lineIndex) => {
    const separator = lineIndex > 0 ? "\n" : "";
    offset += separator.length;
    return [
      separator,
      ...line.map((token) => {
        const start = offset;
        offset += token.content.length;
        // Plain RN Text inherits the mono font; AppText would reset it to sans.
        return (
          <RNText key={start} style={token.color ? { color: token.color } : undefined}>
            {token.content}
          </RNText>
        );
      }),
    ];
  });
  return (
    <Text selectable className="font-mono text-2xs leading-normal text-foreground">
      {highlighted ?? code}
    </Text>
  );
}

export function WorkLogDetailScroll({ children }: { children: ReactNode }) {
  return (
    <ScrollView
      nestedScrollEnabled
      directionalLockEnabled
      showsVerticalScrollIndicator
      className="max-h-60"
      contentContainerStyle={{ paddingRight: 8 }}
    >
      {children}
    </ScrollView>
  );
}

export function WorkLogToolCall({
  call,
  theme,
  javaScriptRepl = false,
}: {
  call: ReturnType<typeof toolCallLines>;
  theme: "light" | "dark";
  javaScriptRepl?: boolean;
}) {
  return [
    call.command ? <CommandCodeText key="command" command={call.command} theme={theme} /> : null,
    ...(call.args ?? []).map(([key, value]) => {
      const language =
        key === "html"
          ? "html"
          : key === "code" && javaScriptRepl
            ? "typescript"
            : isJsonToolText(value)
              ? "json"
              : null;
      return language ? (
        <View key={key}>
          <Text className="font-mono text-2xs leading-normal text-foreground-muted">{key}</Text>
          <ToolCodeText code={value} language={language} theme={theme} />
        </View>
      ) : (
        `${key} ${value}`
      );
    }),
    call.argsText,
  ]
    .filter((line) => Boolean(line))
    .map(
      (line, index) =>
        /* oxlint-disable react/no-array-index-key -- Log lines are stateless positions within this output. */ typeof line ===
        "string" ? (
          <Text
            key={`${index}:${line}`}
            selectable
            className="font-mono text-2xs leading-normal text-foreground"
          >
            {isJsonToolText(line) ? (
              <ToolCodeText code={line} language="json" theme={theme} />
            ) : (
              line
            )}
          </Text>
        ) : (
          line
        ) /* oxlint-enable react/no-array-index-key */,
    );
}

export function WorkLogToolText({ text, theme }: { text: string; theme: "light" | "dark" }) {
  return isJsonToolText(text) ? <ToolCodeText code={text} language="json" theme={theme} /> : text;
}
