import { ErrorText } from "../../components/ui/ErrorText";
import { ProviderIcon } from "../../components/ProviderIcon";
import { Button } from "../../components/ui/Button";
import { ProposedPlanCard } from "./ProposedPlanCard";
import { WorkLogBlock, WorkLogRows, WorkLogIconSlot, WorkLogPressable } from "./work-log-layout";
import { QuestionAnswerHistory } from "./QuestionAnswerHistory";
import { McpSignInSheet, type McpSignInTarget } from "./McpSignInSheet";
import { ThreadCommandOutput, useCommandOutputStreaming } from "./thread-command-output";
import {
  getQuestionAnswerPreview,
  hasQuestionAnswer,
} from "@t3tools/client-runtime/work-log/user-input";
import * as Haptics from "expo-haptics";
import { T, useGT, useMessages } from "gt-react-native";
import { SymbolView } from "../../components/ui/AppSymbol";
import { useState, type ReactNode } from "react";
import { type ColorValue, View } from "react-native";
import {
  EdgeFade,
  ThreadWorkGroupList,
  WORK_GROUP_MAX_HEIGHT,
  WORK_GROUP_EDGE_FADE_HEIGHT,
  workLogRowsHeight,
} from "./ThreadWorkGroupList";
import {
  ORCHESTRATION_V2_WORKSPACE_PREPARATION_FAILURE_CODE,
  type EnvironmentId,
  type RunId,
  type ThreadId,
} from "@t3tools/contracts";
import { useAtomValue } from "@effect/atom-react";
import { Atom } from "effect/reactivity";
import * as DateTime from "effect/DateTime";
import { scopeThreadRef } from "@t3tools/client-runtime/environment";
import { environmentThreadDetails, threadEnvironment } from "../../state/threads";
import { useAtomCommand } from "../../state/use-atom-command";
import { isJavaScriptReplTool } from "@t3tools/shared/toolActivity";
import { AppText as Text } from "../../components/ui/AppText";
import { WorkLogDetailScroll, WorkLogToolCall, WorkLogToolText } from "./work-log-tool-detail";
import { cn } from "../../lib/cn";
import { THREAD_WORK_ROW_MIN_HEIGHT, type deriveThreadWorkLogSizing } from "../../lib/layout";
import {
  formatItemFullDetail,
  type ThreadFeedActivity,
  workEntryRowLabel,
} from "../../lib/threadActivity";
import {
  toolCallLines,
  turnItemOutputImages,
  turnItemOutputText,
} from "@t3tools/client-runtime/work-log/item-detail";
import { useTurnItemDetail } from "../../state/queries";
import { type ThreadWorkGroupScrollPosition } from "./thread-feed-scroll-position";
import {
  resolveWorkEntryToolPresentation,
  toolGroupAction,
  workEntryViewedImagePath,
} from "@t3tools/client-runtime/work-log/presentation";
import { notificationChildThreadId } from "@t3tools/client-runtime/state/thread-execution";
import type { MarkdownImageRenderer } from "../../native/SelectableMarkdownText";
import type { FilePreviewSource } from "../../components/ui/FilePreviewModal";
import { FilePreviewGallery } from "../../components/ui/FilePreviewGallery";
import { ThreadMarkdownImage } from "./ThreadMarkdownImage";
import Animated, {
  FadeIn,
  FadeOut,
  LinearTransition,
  useAnimatedScrollHandler,
  useAnimatedStyle,
  useSharedValue,
} from "react-native-reanimated";
import { useOpenLinkedThread } from "./useOpenLinkedThread";
import {
  THREAD_DISCLOSURE_TRANSITION_MS,
  WorkLogIcon,
  workRowSymbolName,
  WorkRowContent,
  ShimmeringWorkContent,
  ThreadDisclosureChevron,
} from "./thread-work-log-content";
export {
  THREAD_DISCLOSURE_TRANSITION_MS,
  ShimmeringWorkContent,
  ThreadDisclosureChevron,
  ThreadWorkGroupToggle,
  NativeAgentWorkLog,
} from "./thread-work-log-content";
const WORK_LOG_LAYOUT_TRANSITION = LinearTransition.duration(THREAD_DISCLOSURE_TRANSITION_MS);
const WORK_LOG_DETAIL_ENTER_TRANSITION = FadeIn.duration(140);
const WORK_LOG_DETAIL_EXIT_TRANSITION = FadeOut.duration(120);
// Animate only fresh rows; virtualization remounts old rows during scrolling.
const FRESH_ROW_WINDOW_MS = 3_000;
function isFreshRow(createdAt: string): boolean {
  const timestamp = Date.parse(createdAt);
  return Number.isFinite(timestamp) && Date.now() - timestamp < FRESH_ROW_WINDOW_MS;
}

// Match min-h-8; disable exact sizing when native accessibility scaling can exceed it.
const WORK_ROW_HEIGHT = THREAD_WORK_ROW_MIN_HEIGHT;
const WORK_LOG_BOTTOM_MARGIN = 3.5;

export const WORK_GROUP_TOGGLE_HEIGHT = THREAD_WORK_ROW_MIN_HEIGHT;

export function collapsedWorkLogHeight(
  activities: ReadonlyArray<ThreadFeedActivity>,
  continues = false,
): number {
  const bottomMargin = continues ? 0 : WORK_LOG_BOTTOM_MARGIN;
  if (activities.length === 0) {
    return 0;
  }
  if (activities[0]?.projectedItem.item.type === "subagent") {
    return bottomMargin + WORK_ROW_HEIGHT;
  }
  const height = workLogRowsHeight(activities);
  return (
    bottomMargin +
    (activities[0]?.groupedToolDetail ? Math.min(height, WORK_GROUP_MAX_HEIGHT) : height)
  );
}

interface ThreadWorkLogProps {
  readonly continuesWorkLog?: boolean | undefined;
  readonly activities: ReadonlyArray<ThreadFeedActivity>;
  readonly anchorKey: string;
  readonly environmentId: EnvironmentId;
  readonly workspaceRoot?: string | null | undefined;
  readonly copiedRowId: string | null;
  readonly expandedRows: Readonly<Record<string, boolean>>;
  readonly rowSizing: ReturnType<typeof deriveThreadWorkLogSizing>;
  readonly scrollPositions: Map<string, ThreadWorkGroupScrollPosition>;
  readonly iconSubtleColor: ColorValue;
  readonly edgeFadeColor: string;
  readonly themeAppearance: "light" | "dark";
  readonly onCopyRow: (rowId: string, value: string) => void;
  /** `groupId` is the group a lone call stands in for; it opens and closes with the row. */
  readonly onToggleRow: (rowId: string, anchorKey: string, groupId?: string) => void;
  readonly renderImage: MarkdownImageRenderer;
  readonly renderReasoning: (text: string) => ReactNode;
  readonly onPressPreview: (source: FilePreviewSource) => void;
}

export function ThreadWorkLog(props: ThreadWorkLogProps) {
  const renderRow = (row: ThreadFeedActivity) => (
    <ThreadWorkLogRow
      key={row.id}
      row={row}
      anchorKey={props.anchorKey}
      copied={props.copiedRowId === row.id}
      expanded={props.expandedRows[row.id] ?? false}
      environmentId={props.environmentId}
      iconSubtleColor={props.iconSubtleColor}
      onCopyRow={props.onCopyRow}
      onToggleRow={props.onToggleRow}
      renderImage={props.renderImage}
      renderReasoning={props.renderReasoning}
      onPressPreview={props.onPressPreview}
      themeAppearance={props.themeAppearance}
    />
  );

  if (props.activities.length === 0) {
    return null;
  }

  const plan = props.activities[0]?.projectedItem.item;
  if (plan?.type === "proposed_plan") {
    return (
      <ProposedPlanCard
        environmentId={props.environmentId}
        workspaceRoot={props.workspaceRoot}
        markdown={plan.markdown}
        renderMarkdown={props.renderReasoning}
      />
    );
  }

  if (
    props.activities[0]?.groupedToolDetail &&
    props.activities.every((row) => row.projectedItem.item.type === "reasoning")
  ) {
    return (
      <WorkLogBlock continues={props.continuesWorkLog}>
        <ThreadReasoningGroup
          activities={props.activities}
          edgeFadeColor={props.edgeFadeColor}
          renderReasoning={props.renderReasoning}
        />
      </WorkLogBlock>
    );
  }

  return (
    <WorkLogBlock continues={props.continuesWorkLog}>
      {props.activities[0]?.groupedToolDetail ? (
        <ThreadWorkGroupList
          activities={props.activities}
          edgeFadeColor={props.edgeFadeColor}
          expandedRows={props.expandedRows}
          groupId={props.anchorKey}
          rowSizing={props.rowSizing}
          scrollPositions={props.scrollPositions}
          renderRow={renderRow}
        />
      ) : (
        <WorkLogRows>{props.activities.map(renderRow)}</WorkLogRows>
      )}
    </WorkLogBlock>
  );
}

function ThreadReasoningGroup(props: {
  readonly activities: ReadonlyArray<ThreadFeedActivity>;
  readonly edgeFadeColor: string;
  readonly renderReasoning: (text: string) => ReactNode;
}) {
  const scrollOffset = useSharedValue(0);
  const contentHeight = useSharedValue(0);
  const viewportHeight = useSharedValue(0);
  const onScroll = useAnimatedScrollHandler((event) => {
    scrollOffset.set(event.contentOffset.y);
  });
  const bottomFadeStyle = useAnimatedStyle(() => ({
    opacity: Math.min(
      1,
      Math.max(0, contentHeight.value - viewportHeight.value - scrollOffset.value) /
        WORK_GROUP_EDGE_FADE_HEIGHT,
    ),
  }));

  return (
    <View className="ml-7">
      <Animated.ScrollView
        nestedScrollEnabled
        className="max-h-96"
        contentContainerClassName="py-1"
        scrollEventThrottle={16}
        onScroll={onScroll}
        onLayout={(event) => {
          viewportHeight.set(event.nativeEvent.layout.height);
        }}
        onContentSizeChange={(_width, height) => {
          contentHeight.set(height);
        }}
      >
        {props.activities.map((row) => (
          <View key={row.id}>{props.renderReasoning(row.workEntry.detail ?? "")}</View>
        ))}
      </Animated.ScrollView>
      <Animated.View
        pointerEvents="none"
        className="absolute inset-x-0 bottom-0"
        style={[{ height: WORK_GROUP_EDGE_FADE_HEIGHT }, bottomFadeStyle]}
      >
        <EdgeFade color={props.edgeFadeColor} direction="up" />
      </Animated.View>
    </View>
  );
}

function WorkspacePreparationRetryButton(props: {
  readonly environmentId: EnvironmentId;
  readonly threadId: ThreadId;
  readonly runId: RunId;
}) {
  const retryable = useAtomValue(
    environmentThreadDetails.threadAtom(scopeThreadRef(props.environmentId, props.threadId)),
    (thread) => {
      const run = thread?.projection.runs.find((candidate) => candidate.id === props.runId);
      return run?.status === "failed" && run.workspacePreparation !== undefined;
    },
  );
  const gt = useGT();
  const retry = useAtomCommand(threadEnvironment.retryWorkspacePreparation, "retry setup");
  const [busy, setBusy] = useState(false);
  if (!retryable) return null;
  return (
    <View className="ml-7 mt-2">
      <Button
        label={gt("Retry")}
        tone="secondary"
        accessibilityLabel={gt("Retry workspace preparation")}
        disabled={busy}
        onPress={() => {
          setBusy(true);
          void Haptics.selectionAsync();
          void retry({
            environmentId: props.environmentId,
            input: { threadId: props.threadId, runId: props.runId },
          }).finally(() => setBusy(false));
        }}
        icon="arrow.clockwise"
      />
    </View>
  );
}

// Rows that aren't sign-in notices read this, so every row reads an atom.
const NOT_SIGNED_IN = Atom.make(false);

const ThreadWorkLogRow = function ThreadWorkLogRow(
  props: Omit<
    ThreadWorkLogProps,
    | "continuesWorkLog"
    | "activities"
    | "copiedRowId"
    | "edgeFadeColor"
    | "expandedRows"
    | "rowSizing"
    | "scrollPositions"
  > & {
    readonly row: ThreadFeedActivity;
    readonly copied: boolean;
    readonly expanded: boolean;
  },
) {
  const { row, expanded } = props;
  const gt = useGT();
  const messages = useMessages();
  const openLinkedThread = useOpenLinkedThread();
  const canSignInToMcp = useAtomValue(
    threadEnvironment.mcpSignInStart.permissionAtom(props.environmentId),
  );
  const [mcpSignInOpen, setMcpSignInOpen] = useState(false);
  const signInNotice = row.projectedItem.item;
  const mcpSignedIn = useAtomValue(
    signInNotice.type === "system_notice" && signInNotice.mcpSignIn !== undefined
      ? threadEnvironment.mcpSignedInAtom(props.environmentId, {
          threadId: signInNotice.threadId,
          server: signInNotice.mcpSignIn.server,
          noticeAt: DateTime.toEpochMillis(signInNotice.updatedAt),
        })
      : NOT_SIGNED_IN,
  );
  const streamsOutput =
    useCommandOutputStreaming(props.environmentId) &&
    row.projectedItem.item.type === "command_execution";
  const fetchedDetail = useTurnItemDetail(
    expanded && row.fetchesDetail && !streamsOutput
      ? { environmentId: props.environmentId, row: row.projectedItem }
      : null,
  );
  const failureItem = row.projectedItem.item;
  if (failureItem.type === "error" && failureItem.status === "failed") {
    const warning = failureItem.failure.class === "usage_limit";
    const timestamp = new Date(row.createdAt);
    const resetAt = failureItem.failure.resetAt;
    // The reset time is the viewer's local time; naming the zone keeps it unambiguous.
    const resetTime = resetAt
      ? `${new Date(resetAt).toLocaleString(undefined, {
          month: "short",
          day: "numeric",
          hour: "numeric",
          minute: "2-digit",
        })} (${new Intl.DateTimeFormat().resolvedOptions().timeZone})`
      : null;
    const label = warning
      ? resetTime
        ? gt("Usage limit reached. Retry after {resetTime}.", { resetTime })
        : gt("Usage limit reached.")
      : row.summary;
    return (
      <WorkLogPressable
        accessibilityLabel={
          warning
            ? label
            : gt("{summary}: {message}", {
                summary: row.summary,
                message: failureItem.failure.message,
              })
        }
        accessibilityHint={gt("Long press to copy.")}
        onLongPress={() => props.onCopyRow(row.id, row.getCopyText())}
      >
        <View className="flex-1 py-1">
          <View className="flex-row items-center gap-1.5">
            <WorkLogIconSlot>
              <WorkLogIcon
                icon="exclamationmark.circle"
                color={props.iconSubtleColor}
                colorClassName={warning ? "accent-warning-foreground" : "accent-danger-foreground"}
              />
            </WorkLogIconSlot>
            <Text
              className={
                warning
                  ? "min-w-0 flex-1 font-t3-medium text-sm text-warning-foreground"
                  : "min-w-0 flex-1 font-t3-medium text-sm text-adaptive-rose-600-400"
              }
            >
              {label}
            </Text>
            {props.copied ? (
              <Text className="pr-1 font-t3-medium text-3xs text-adaptive-emerald-600-400">
                <T>Copied</T>
              </Text>
            ) : null}
            <Text
              accessibilityLabel={timestamp.toLocaleString()}
              className="shrink-0 text-xs text-foreground-muted"
            >
              {timestamp.toLocaleString(undefined, {
                month: "short",
                day: "numeric",
                hour: "numeric",
                minute: "2-digit",
              })}
            </Text>
          </View>
          {!warning ? (
            <ErrorText
              threadId={failureItem.threadId}
              selectable
              className="ml-7 text-sm text-foreground"
            >
              {failureItem.failure.message}
            </ErrorText>
          ) : null}
          {failureItem.failure.code === ORCHESTRATION_V2_WORKSPACE_PREPARATION_FAILURE_CODE &&
          failureItem.runId !== null ? (
            <WorkspacePreparationRetryButton
              environmentId={props.environmentId}
              threadId={failureItem.threadId}
              runId={failureItem.runId}
            />
          ) : null}
        </View>
      </WorkLogPressable>
    );
  }
  const notifiedSubagentThreadId =
    row.projectedItem.item.type === "notification"
      ? notificationChildThreadId(row.projectedItem.item.source)
      : undefined;
  const notice = row.projectedItem.item;
  const mcpSignInTarget: McpSignInTarget | null =
    canSignInToMcp &&
    notice.type === "system_notice" &&
    notice.mcpSignIn !== undefined &&
    notice.providerThreadId !== null
      ? {
          threadId: notice.threadId,
          providerThreadId: notice.providerThreadId,
          server: notice.mcpSignIn.server,
        }
      : null;
  // Signed in, the notice is an ordinary row again.
  const opensMcpSignIn = mcpSignInTarget !== null && !mcpSignedIn;
  // A sign-in notice opens its sheet instead; a nested button would be out of VoiceOver's reach.
  const canExpand = row.canExpand && notifiedSubagentThreadId === undefined && !opensMcpSignIn;
  const reasoning = row.projectedItem.item.type === "reasoning" ? row.projectedItem.item : null;
  const fetchedItem = fetchedDetail.data?.item ?? null;
  const isRead = toolGroupAction(row.workEntry) === "read";
  const shownItem = fetchedItem ?? row.projectedItem.item;
  const call =
    expanded && !isRead && shownItem.type === "command_execution"
      ? toolCallLines({ command: shownItem.input })
      : expanded && !isRead && shownItem.type === "dynamic_tool"
        ? toolCallLines({ args: shownItem.input })
        : expanded && shownItem.type === "file_search"
          ? toolCallLines({ args: { pattern: shownItem.pattern } })
          : expanded && shownItem.type === "web_search"
            ? toolCallLines({ args: { query: shownItem.patterns?.join(", ") } })
            : null;
  const failedExitCode =
    call && shownItem.type === "command_execution" && shownItem.exitCode
      ? shownItem.exitCode
      : null;
  const fullDetail =
    expanded && !reasoning && !call && !row.workEntry.questionAnswer
      ? fetchedItem && !isRead
        ? formatItemFullDetail(row.projectedItem, fetchedItem)
        : row.getFullDetail()
      : null;
  const outputImages = expanded && fetchedItem ? turnItemOutputImages(fetchedItem) : [];
  const viewedImagePath = workEntryViewedImagePath(row.workEntry);
  const fetchedOutput =
    !expanded || streamsOutput
      ? null
      : shownItem.type === "file_search" || shownItem.type === "web_search"
        ? turnItemOutputText(shownItem)
        : fetchedItem
          ? (turnItemOutputText(fetchedItem) ??
            (outputImages.length > 0 || viewedImagePath ? null : gt("No output.")))
          : fetchedDetail.error
            ? gt("Couldn't load output: {error}", { error: fetchedDetail.error })
            : row.fetchesDetail
              ? fetchedDetail.data
                ? gt("Output is no longer available.")
                : gt("Loading output…")
              : null;
  const exitLine =
    failedExitCode === null ? null : (
      <Text className="mt-1.5 font-mono text-2xs leading-normal text-danger-foreground">
        exit {failedExitCode}
      </Text>
    );
  const toolPresentation = resolveWorkEntryToolPresentation(row.workEntry, undefined, messages);
  const previewText = row.groupStandIn?.label ?? workEntryRowLabel(row.workEntry, false, messages);
  const answerPreview = row.workEntry.questionAnswer
    ? getQuestionAnswerPreview(row.workEntry.questionAnswer)
    : null;
  const accessiblePreview = [previewText, answerPreview].filter(Boolean).join(": ");
  const displayText =
    row.groupStandIn?.label ?? workEntryRowLabel(row.workEntry, expanded, messages);
  const isSystemNotice = row.projectedItem.item.type === "system_notice";
  const isUsageLimit =
    row.projectedItem.item.type === "error" &&
    row.projectedItem.item.failure.class === "usage_limit" &&
    row.projectedItem.item.status !== "completed";
  const iconIsDestructive =
    !isSystemNotice && !isUsageLimit && (row.icon === "alert" || row.icon === "warning");
  const failed = row.status === "failure";
  const toolIcon = row.workEntry.toolIcon ?? row.workEntry.toolSource?.icon;
  const icon = reasoning ? "brain" : (toolPresentation?.icon ?? workRowSymbolName(row.icon));

  return (
    <Animated.View
      layout={WORK_LOG_LAYOUT_TRANSITION}
      className="overflow-hidden"
      {...(isFreshRow(row.createdAt) ? { entering: FadeIn.duration(200) } : {})}
    >
      <WorkLogPressable
        accessibilityRole={
          notifiedSubagentThreadId !== undefined
            ? "link"
            : canExpand || opensMcpSignIn
              ? "button"
              : undefined
        }
        accessibilityLabel={
          failed
            ? gt("{preview}, tool call failed", { preview: accessiblePreview })
            : mcpSignInTarget !== null && mcpSignedIn
              ? gt("{preview}, signed in", { preview: accessiblePreview })
              : accessiblePreview
        }
        accessibilityHint={
          notifiedSubagentThreadId !== undefined
            ? gt("Opens this agent's thread. Long press to copy.")
            : opensMcpSignIn
              ? gt("Opens the sign-in. Long press to copy.")
              : canExpand
                ? expanded
                  ? gt("Double tap to hide full details. Long press to copy.")
                  : gt("Double tap to show full details. Long press to copy.")
                : gt("Long press to copy.")
        }
        accessibilityState={canExpand ? { expanded } : undefined}
        onPress={() => {
          if (notifiedSubagentThreadId !== undefined) {
            openLinkedThread({
              environmentId: String(props.environmentId),
              threadId: String(notifiedSubagentThreadId),
            });
            return;
          }
          if (opensMcpSignIn) {
            void Haptics.selectionAsync();
            setMcpSignInOpen(true);
            return;
          }
          if (canExpand) {
            void Haptics.selectionAsync();
            props.onToggleRow(row.id, props.anchorKey, row.groupStandIn?.groupId);
          }
        }}
        onLongPress={() => props.onCopyRow(row.id, row.getCopyText())}
      >
        <WorkRowContent
          live={Boolean(row.live) && !expanded}
          environmentId={props.environmentId}
          icon={icon}
          iconSubtleColor={props.iconSubtleColor}
          label={displayText}
          themeAppearance={props.themeAppearance}
          toolIcon={toolIcon}
          failed={failed}
          warning={isUsageLimit}
          destructive={iconIsDestructive}
        >
          {answerPreview ? (
            <Text
              className={
                !expanded &&
                row.workEntry.questionAnswer &&
                hasQuestionAnswer(row.workEntry.questionAnswer)
                  ? "text-foreground"
                  : "text-foreground-muted"
              }
            >{`  ${answerPreview}`}</Text>
          ) : null}
        </WorkRowContent>

        <View className="shrink-0 flex-row items-center gap-px">
          {props.copied ? (
            <Text className="pr-1 font-t3-medium text-3xs text-adaptive-emerald-600-400">
              <T>Copied</T>
            </Text>
          ) : mcpSignInTarget !== null ? (
            <Text
              className={cn(
                "pr-1 font-t3-medium text-sm",
                mcpSignedIn ? "text-adaptive-emerald-600-400" : "text-primary",
              )}
            >
              {mcpSignedIn ? <T>Signed in</T> : <T>Sign in</T>}
            </Text>
          ) : null}
          {failed && toolIcon !== undefined ? (
            <View
              className="h-4 w-4 items-center justify-center"
              accessibilityElementsHidden
              importantForAccessibility="no-hide-descendants"
            >
              <SymbolView
                name="xmark"
                size={11}
                tintColorClassName="accent-danger-foreground/40"
                type="monochrome"
              />
            </View>
          ) : null}
          <View className="h-4 w-4 items-center justify-center">
            {canExpand ? (
              <ThreadDisclosureChevron
                expanded={expanded}
                collapsedDirection="down"
                size={11}
                tintColor={props.iconSubtleColor}
              />
            ) : null}
          </View>
        </View>
      </WorkLogPressable>
      {mcpSignInOpen && mcpSignInTarget !== null ? (
        <McpSignInSheet
          environmentId={props.environmentId}
          target={mcpSignInTarget}
          onClose={() => setMcpSignInOpen(false)}
        />
      ) : null}

      {expanded &&
      (reasoning ||
        fullDetail ||
        call ||
        fetchedOutput ||
        viewedImagePath ||
        outputImages.length > 0 ||
        row.workEntry.questionAnswer) ? (
        <Animated.View
          entering={WORK_LOG_DETAIL_ENTER_TRANSITION}
          exiting={WORK_LOG_DETAIL_EXIT_TRANSITION}
          layout={WORK_LOG_LAYOUT_TRANSITION}
          className={reasoning ? "ml-7 py-1" : "pb-1 pt-0.5"}
        >
          {row.workEntry.questionAnswer ? (
            <QuestionAnswerHistory
              environmentId={props.environmentId}
              answer={row.workEntry.questionAnswer}
            />
          ) : null}
          {viewedImagePath ? (
            <View className="pb-1.5">
              {props.renderImage({ href: viewedImagePath, alt: null, title: null })}
            </View>
          ) : null}
          <FilePreviewGallery
            value={outputImages.map((resource) => ({
              kind: "image",
              environmentId: props.environmentId,
              resource,
            }))}
          >
            {outputImages.map((resource) => (
              <View key={resource.index} className="pb-1.5">
                <ThreadMarkdownImage
                  thumbnailOnly
                  environmentId={props.environmentId}
                  resource={resource}
                  alt={null}
                  onPressPreview={props.onPressPreview}
                />
              </View>
            ))}
          </FilePreviewGallery>
          <WorkLogDetailScroll>
            {reasoning ? (
              props.renderReasoning(reasoning.text)
            ) : call ? (
              <WorkLogToolCall
                call={call}
                theme={props.themeAppearance}
                javaScriptRepl={
                  shownItem.type === "dynamic_tool" && isJavaScriptReplTool(shownItem.toolName)
                }
              />
            ) : fullDetail ? (
              <Text selectable className="font-mono text-2xs leading-normal text-foreground-muted">
                <WorkLogToolText text={fullDetail} theme={props.themeAppearance} />
              </Text>
            ) : null}
            {fetchedOutput ? (
              <ErrorText
                threadId={row.projectedItem.sourceThreadId}
                enabled={!!fetchedDetail.error && !fetchedItem}
                copyText={fetchedOutput}
                selectable
                className={cn(
                  "font-mono text-2xs leading-normal text-foreground-muted",
                  (!call || call.command || call.args || call.argsText) && "mt-1.5",
                )}
              >
                <WorkLogToolText text={fetchedOutput} theme={props.themeAppearance} />
              </ErrorText>
            ) : null}
            {streamsOutput ? null : exitLine}
          </WorkLogDetailScroll>
          {streamsOutput ? (
            <>
              <ThreadCommandOutput
                environmentId={props.environmentId}
                threadId={row.projectedItem.sourceThreadId}
                itemId={row.projectedItem.sourceItemId}
                themeAppearance={props.themeAppearance}
              />
              {exitLine}
            </>
          ) : null}
        </Animated.View>
      ) : null}
    </Animated.View>
  );
};

export function ThreadThinkingRow(props: {
  readonly rowSizing: ReturnType<typeof deriveThreadWorkLogSizing>;
  readonly iconSubtleColor: ColorValue;
  readonly label?: string;
  readonly waitingOnSubagents?: boolean | undefined;
  /** Replaces "Thinking" while the provider has not started a turn. */
  readonly providerStartingLabel?: string | undefined;
  /** The starting provider, whose logo replaces the thinking icon. */
  readonly providerStartingDriver?: string | undefined;
}) {
  const gt = useGT();
  const label = props.providerStartingLabel ?? props.label ?? gt("Thinking");
  const driver = props.providerStartingDriver;
  return (
    <View
      accessible
      accessibilityLabel={label}
      className="-mx-1 min-h-8 flex-row items-center px-1.5 py-0"
      style={{ minHeight: props.rowSizing.estimatedRowHeight }}
    >
      <ShimmeringWorkContent
        icon={props.waitingOnSubagents ? "robot" : "brain"}
        iconNode={
          driver === undefined ? undefined : (
            <View style={{ opacity: 0.7 }}>
              <ProviderIcon provider={driver} size={14} />
            </View>
          )
        }
        iconSubtleColor={props.iconSubtleColor}
        label={label}
        showIcon
      />
    </View>
  );
}
