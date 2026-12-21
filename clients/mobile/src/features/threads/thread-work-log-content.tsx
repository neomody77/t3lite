import { toolCallLines } from "@t3tools/client-runtime/work-log/item-detail";
import { WorkLogDetailScroll, WorkLogToolCall, WorkLogToolText } from "./work-log-tool-detail";
import { visibleAgentDetail, type NativeAgentActivity } from "./nativeAgentActivity";
import {
  WorkLogRows,
  WorkLogLabel,
  WorkLogBlock,
  WorkLogIconSlot,
  WorkLogPressable,
} from "./work-log-layout";
import * as Haptics from "expo-haptics";
import { useGT, useMessages } from "gt-react-native";
import { Image } from "expo-image";
import { type AppSymbolName, SymbolView } from "../../components/ui/AppSymbol";
import { MaskedView } from "@expo/ui/community/masked-view";
import { useIsFocused } from "@react-navigation/native";
import {
  useEffect,
  useId,
  useLayoutEffect,
  useState,
  type ComponentProps,
  type ReactNode,
} from "react";
import {
  Animated as NativeAnimated,
  type ColorValue,
  Pressable,
  StyleSheet,
  useAnimatedValue,
  useWindowDimensions,
  View,
} from "react-native";
import Svg, { Defs, LinearGradient, Rect, Stop } from "react-native-svg";
import { type EnvironmentId, type ToolActivityIcon } from "@t3tools/contracts";
import { toolActivityFaviconUrl } from "@t3tools/shared/favicon";
import { AppText as Text } from "../../components/ui/AppText";
import { T3Wordmark } from "../../components/T3Wordmark";
import { BrowserAppIcon } from "./BrowserAppIcon";
import { useAppActive, useReduceMotionEnabled } from "../../lib/appState";
import { cn } from "../../lib/cn";
import { deriveThreadWorkLogSizing } from "../../lib/layout";
import { type ThreadFeedActivity } from "../../lib/threadActivity";
import { type ToolGroupSummaryKind } from "@t3tools/client-runtime/work-log/presentation";
import Animated, {
  ReduceMotion,
  useAnimatedStyle,
  useSharedValue,
  withTiming,
} from "react-native-reanimated";
import { useAssetUrl } from "../../state/assets";
import { PullRequestGlyph } from "../pull-requests/pullRequestGlyphs";
import { startShimmerSteps } from "./work-shimmer-steps";
import { useAppearancePreferences } from "../settings/appearance/AppearancePreferencesProvider";
import { formatMessageTimestamp } from "./messageTimestamp";
import { rowStatusLabel } from "./threadAgentsPresentation";
const SHIMMER_WIDTH = 72;
const SHIMMER_ICON_AND_GAP_WIDTH = 30;
export const THREAD_DISCLOSURE_TRANSITION_MS = 180;
type WorkContentIcon =
  | AppSymbolName
  | "browser"
  | "computer"
  | "device"
  | "t3-code"
  | "pull-request";

export function WorkLogIcon(props: {
  readonly icon: WorkContentIcon;
  readonly color: ColorValue;
  readonly colorClassName?: string;
  readonly highlighted?: boolean;
}) {
  const colorClassName = props.highlighted ? "accent-foreground" : props.colorClassName;
  if (props.icon === "t3-code") {
    return <T3Wordmark {...(colorClassName ? { colorClassName } : { color: props.color })} />;
  }
  if (props.icon === "computer") {
    return (
      <BrowserAppIcon
        size={14}
        {...(colorClassName ? { colorClassName } : { color: props.color })}
      />
    );
  }
  return (
    <SymbolView
      name={
        props.icon === "pull-request"
          ? PullRequestGlyph.pullRequest
          : props.icon === "browser"
            ? { ios: "globe", android: "public" }
            : props.icon === "device"
              ? { ios: "iphone", android: "smartphone" }
              : props.icon
      }
      size={14}
      weight="medium"
      {...(colorClassName ? { tintColorClassName: colorClassName } : { tintColor: props.color })}
      type="monochrome"
    />
  );
}

export function ThreadDisclosureChevron(props: {
  readonly expanded: boolean;
  readonly collapsedDirection: "right" | "down";
  readonly size: number;
  readonly tintColor: ColorValue;
}) {
  const expandedAngle = props.collapsedDirection === "right" ? 90 : 180;
  const rotation = useSharedValue(props.expanded ? expandedAngle : 0);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- drives the chevron's Reanimated rotation value when the expanded state changes
  useLayoutEffect(() => {
    rotation.set(
      withTiming(props.expanded ? expandedAngle : 0, {
        duration: THREAD_DISCLOSURE_TRANSITION_MS,
        reduceMotion: ReduceMotion.System,
      }),
    );
  }, [expandedAngle, props.expanded, rotation]);

  const rotationStyle = useAnimatedStyle(() => ({
    transform: [{ rotate: `${rotation.value}deg` }],
  }));

  return (
    <Animated.View
      accessible={false}
      accessibilityElementsHidden
      importantForAccessibility="no-hide-descendants"
      pointerEvents="none"
      style={[{ width: props.size, height: props.size }, rotationStyle]}
    >
      <SymbolView
        name={props.collapsedDirection === "right" ? "chevron.right" : "chevron.down"}
        size={props.size}
        tintColor={props.tintColor}
        type="monochrome"
      />
    </Animated.View>
  );
}

function ShimmerWorkContent(props: {
  readonly textClassName?: string;
  readonly compact?: boolean;
  readonly environmentId?: EnvironmentId;
  readonly highlighted: boolean;
  readonly icon: WorkContentIcon;
  readonly iconNode?: ReactNode;
  readonly iconSubtleColor: ColorValue;
  readonly label: string;
  readonly onTextLayout?: ComponentProps<typeof Text>["onTextLayout"];
  readonly showIcon: boolean;
  readonly themeAppearance?: "light" | "dark";
  readonly toolIcon?: ToolActivityIcon;
}) {
  return (
    <View className="flex-row items-center gap-1.5">
      {props.showIcon ? (
        <View className="h-6 w-6 shrink-0 items-center justify-center">
          {props.iconNode !== undefined ? (
            props.iconNode
          ) : props.toolIcon && props.environmentId ? (
            <ToolActivityIconView
              environmentId={props.environmentId}
              icon={props.toolIcon}
              fallback={props.icon}
              fallbackColor={props.iconSubtleColor}
              themeAppearance={props.themeAppearance ?? "light"}
            />
          ) : (
            <WorkLogIcon
              icon={props.icon}
              color={props.iconSubtleColor}
              highlighted={props.highlighted}
            />
          )}
        </View>
      ) : null}
      <Text
        className={cn(
          "min-w-0 shrink",
          props.compact ? "text-xs" : "text-sm",
          props.highlighted ? "text-foreground" : "text-foreground-muted",
          props.textClassName,
        )}
        numberOfLines={1}
        onTextLayout={props.onTextLayout}
      >
        {props.label}
      </Text>
    </View>
  );
}

export function ShimmeringWorkContent(props: {
  readonly className?: string;
  readonly textClassName?: string;
  readonly compact?: boolean;
  readonly environmentId?: EnvironmentId;
  readonly icon: WorkContentIcon;
  readonly iconNode?: ReactNode;
  readonly iconSubtleColor: ColorValue;
  readonly label: string;
  readonly showIcon: boolean;
  readonly themeAppearance?: "light" | "dark";
  readonly toolIcon?: ToolActivityIcon;
}) {
  const [availableWidth, setAvailableWidth] = useState(0);
  const [textWidth, setTextWidth] = useState(0);
  const appIsActive = useAppActive();
  const reducedMotion = useReduceMotionEnabled();
  const screenIsFocused = useIsFocused();
  // Native from creation, so each setValue updates the view without a React render.
  const progress = useAnimatedValue(0, { useNativeDriver: true });
  const gradientId = `work-shimmer-${useId().replaceAll(":", "")}`;
  const contentWidth = Math.min(
    availableWidth,
    (props.showIcon ? SHIMMER_ICON_AND_GAP_WIDTH : 0) + Math.ceil(textWidth),
  );

  // Uses a native Animated value instead of Reanimated, whose per-frame commits
  // starve React's while commit pausing is disabled (package.json). See
  // docs/internals/16_performance-regressions.md.
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- steps the native shimmer value on timers while visible and active, and stops them on cleanup
  useEffect(() => {
    progress.setValue(0);
    if (contentWidth <= 0 || reducedMotion || !appIsActive || !screenIsFocused) return;
    return startShimmerSteps(progress);
  }, [appIsActive, contentWidth, progress, reducedMotion, screenIsFocused]);

  // The React Compiler memoizes these, so re-renders don't rebuild the native
  // animation nodes.
  const sweepTranslateX = progress.interpolate({
    inputRange: [0, 1],
    outputRange: [-SHIMMER_WIDTH, contentWidth],
  });
  const counterSweepTranslateX = progress.interpolate({
    inputRange: [0, 1],
    outputRange: [SHIMMER_WIDTH, -contentWidth],
  });

  return (
    <View
      className={cn("min-w-0 flex-1 overflow-hidden", props.className)}
      onLayout={(event) => setAvailableWidth(event.nativeEvent.layout.width)}
    >
      <ShimmerWorkContent
        textClassName={props.textClassName}
        compact={props.compact}
        environmentId={props.environmentId}
        highlighted={false}
        icon={props.icon}
        iconNode={props.iconNode}
        iconSubtleColor={props.iconSubtleColor}
        label={props.label}
        showIcon={props.showIcon}
        themeAppearance={props.themeAppearance}
        toolIcon={props.toolIcon}
        onTextLayout={(event) => setTextWidth(event.nativeEvent.lines[0]?.width ?? 0)}
      />
      {!reducedMotion && appIsActive && screenIsFocused && contentWidth > 0 ? (
        <NativeAnimated.View
          pointerEvents="none"
          accessible={false}
          accessibilityElementsHidden
          importantForAccessibility="no-hide-descendants"
          style={{
            position: "absolute",
            top: 0,
            bottom: 0,
            left: 0,
            overflow: "hidden",
            width: SHIMMER_WIDTH,
            transform: [{ translateX: sweepTranslateX }],
          }}
        >
          <MaskedView
            style={StyleSheet.absoluteFill}
            maskElement={
              <Svg width="100%" height="100%">
                <Defs>
                  <LinearGradient id={gradientId} x1="0%" x2="100%" y1="0%" y2="0%">
                    <Stop offset="0" stopColor="white" stopOpacity={0} />
                    <Stop offset="0.15" stopColor="white" stopOpacity={0.12} />
                    <Stop offset="0.35" stopColor="white" stopOpacity={0.55} />
                    <Stop offset="0.5" stopColor="white" stopOpacity={1} />
                    <Stop offset="0.65" stopColor="white" stopOpacity={0.55} />
                    <Stop offset="0.85" stopColor="white" stopOpacity={0.12} />
                    <Stop offset="1" stopColor="white" stopOpacity={0} />
                  </LinearGradient>
                </Defs>
                <Rect width="100%" height="100%" fill={`url(#${gradientId})`} />
              </Svg>
            }
          >
            <NativeAnimated.View
              style={{ width: availableWidth, transform: [{ translateX: counterSweepTranslateX }] }}
            >
              <ShimmerWorkContent
                textClassName={props.textClassName}
                compact={props.compact}
                environmentId={props.environmentId}
                highlighted
                icon={props.icon}
                iconNode={props.iconNode}
                iconSubtleColor={props.iconSubtleColor}
                label={props.label}
                showIcon={props.showIcon}
                themeAppearance={props.themeAppearance}
                toolIcon={props.toolIcon}
              />
            </NativeAnimated.View>
          </MaskedView>
        </NativeAnimated.View>
      ) : null}
    </View>
  );
}

export function workRowSymbolName(icon: ThreadFeedActivity["icon"]): WorkContentIcon {
  switch (icon) {
    case "agent":
      return "robot";
    case "alert":
      return { ios: "exclamationmark.triangle", android: "error" };
    case "browser":
      return { ios: "safari", android: "public" };
    case "check":
      return { ios: "checkmark", android: "check" };
    case "command":
      return { ios: "terminal", android: "terminal" };
    case "computer":
      return "computer";
    case "code":
      return "chevron.left.forwardslash.chevron.right";
    case "edit":
      return { ios: "square.and.pencil", android: "edit" };
    case "eye":
      return { ios: "eye", android: "visibility" };
    case "globe":
      return { ios: "globe", android: "public" };
    case "search":
      return "magnifyingglass";
    case "stop":
      return "stop.fill";
    case "hammer":
      return { ios: "hammer", android: "construction" };
    case "lock":
      return { ios: "lock", android: "lock" };
    case "message":
      return { ios: "bubble.left", android: "chat_bubble" };
    case "warning":
      return { ios: "xmark", android: "close" };
    case "wrench":
      return { ios: "wrench", android: "build" };
    case "zap":
      return { ios: "bolt", android: "bolt" };
  }
}

export function WorkRowContent(props: {
  readonly live: boolean;
  readonly environmentId?: EnvironmentId;
  readonly icon: WorkContentIcon;
  readonly iconSubtleColor: ColorValue;
  readonly label: string;
  readonly themeAppearance: "light" | "dark";
  readonly toolIcon?: ToolActivityIcon;
  readonly failed: boolean;
  readonly warning?: boolean;
  readonly destructive?: boolean;
  readonly children?: ReactNode;
}) {
  const {
    icon,
    label: displayText,
    toolIcon,
    failed,
    warning: isUsageLimit,
    destructive: iconIsDestructive,
  } = props;
  return props.live ? (
    <ShimmeringWorkContent
      environmentId={props.environmentId}
      icon={icon}
      iconSubtleColor={props.iconSubtleColor}
      label={displayText}
      showIcon
      themeAppearance={props.themeAppearance}
      toolIcon={toolIcon}
    />
  ) : (
    <>
      <WorkLogIconSlot>
        {toolIcon && props.environmentId ? (
          <ToolActivityIconView
            environmentId={props.environmentId}
            icon={toolIcon}
            fallback={icon}
            fallbackColor={props.iconSubtleColor}
            themeAppearance={props.themeAppearance}
          />
        ) : (
          <WorkLogIcon
            icon={icon}
            color={props.iconSubtleColor}
            colorClassName={
              isUsageLimit
                ? "accent-warning-foreground"
                : iconIsDestructive
                  ? "accent-adaptive-rose-600-400"
                  : failed
                    ? icon === "t3-code"
                      ? "accent-danger-foreground"
                      : "accent-danger-foreground/40"
                    : undefined
            }
          />
        )}
      </WorkLogIconSlot>
      <WorkLogLabel tone={isUsageLimit ? "warning" : iconIsDestructive ? "danger" : "default"}>
        {props.children === undefined ? (
          displayText
        ) : (
          <>
            {displayText}
            {props.children}
          </>
        )}
      </WorkLogLabel>
    </>
  );
}
export function ThreadWorkGroupToggle(props: {
  readonly environmentId?: EnvironmentId;
  readonly rowSizing: ReturnType<typeof deriveThreadWorkLogSizing>;
  readonly expanded: boolean;
  readonly hiddenCount?: number;
  readonly iconSubtleColor: import("react-native").ColorValue;
  readonly summary: string;
  readonly summaryKind: ToolGroupSummaryKind;
  readonly summaryToolIcon?: "browser" | "device" | "t3-code" | "pull-request" | "brain";
  readonly themeAppearance: "light" | "dark";
  readonly toolSurface?: import("@t3tools/contracts").ToolActivitySurface;
  readonly toolIcon?: ToolActivityIcon;
  readonly hasFailure: boolean;
  readonly shimmer: boolean;
  readonly thought?: string | undefined;
  readonly onToggle: () => void;
}) {
  const gt = useGT();
  const statusLabel = props.hasFailure
    ? gt("{preview}, tool call failed", { preview: props.summary })
    : props.summary;
  const accessibilityLabel = props.thought ? `${props.thought} ${statusLabel}` : statusLabel;
  const icon =
    props.summaryToolIcon ??
    (props.toolSurface
      ? workRowSymbolName(props.toolSurface)
      : toolGroupSummarySymbolName(props.summaryKind));

  return (
    <WorkLogBlock layout="group-header">
      {props.thought ? (
        <Pressable
          accessible={false}
          onPress={props.onToggle}
          className="flex-row items-start gap-1.5 rounded-md px-0.5 active:bg-subtle"
        >
          <WorkLogIconSlot>
            <WorkLogIcon icon="brain" color={props.iconSubtleColor} />
          </WorkLogIconSlot>
          <Text
            selectable={false}
            numberOfLines={4}
            ellipsizeMode="tail"
            className="min-w-0 flex-1 py-0.5 text-sm text-foreground-muted"
          >
            {props.thought}
          </Text>
        </Pressable>
      ) : null}
      <View className="flex-row items-center">
        <View className="min-w-0 flex-1">
          <WorkLogPressable
            accessibilityRole="button"
            accessibilityState={{ expanded: props.expanded }}
            accessibilityLabel={accessibilityLabel}
            accessibilityHint={
              props.hiddenCount === undefined
                ? undefined
                : props.expanded
                  ? gt(
                      "{count, plural, one {Double tap to hide {count} tool call.} other {Double tap to hide {count} tool calls.}}",
                      { count: props.hiddenCount },
                    )
                  : gt(
                      "{count, plural, one {Double tap to show {count} tool call.} other {Double tap to show {count} tool calls.}}",
                      { count: props.hiddenCount },
                    )
            }
            onPress={() => {
              void Haptics.selectionAsync();
              props.onToggle();
            }}
            rowSizing={props.rowSizing}
          >
            {props.shimmer ? (
              <ShimmeringWorkContent
                environmentId={props.environmentId}
                icon={icon}
                iconSubtleColor={props.iconSubtleColor}
                label={props.summary}
                showIcon
                themeAppearance={props.themeAppearance}
                toolIcon={props.toolIcon}
              />
            ) : (
              <>
                <WorkLogIconSlot>
                  {props.environmentId ? (
                    <ToolActivityIconView
                      environmentId={props.environmentId}
                      icon={props.toolIcon}
                      fallback={icon}
                      fallbackColor={props.iconSubtleColor}
                      themeAppearance={props.themeAppearance}
                    />
                  ) : (
                    <WorkLogIcon icon={icon} color={props.iconSubtleColor} />
                  )}
                </WorkLogIconSlot>
                <WorkLogLabel>{props.summary}</WorkLogLabel>
              </>
            )}
            <ThreadDisclosureChevron
              expanded={props.expanded}
              collapsedDirection="down"
              size={11}
              tintColor={props.iconSubtleColor}
            />
          </WorkLogPressable>
        </View>
      </View>
    </WorkLogBlock>
  );
}

function ToolActivityIconView(props: {
  readonly environmentId: EnvironmentId;
  readonly icon?: ToolActivityIcon;
  readonly fallback: WorkContentIcon;
  readonly fallbackColor: ColorValue;
  readonly themeAppearance: "light" | "dark";
}) {
  // A server-provided logo can still carry the old app branding.
  if (props.fallback === "t3-code" || !props.icon) {
    return <WorkLogIcon icon={props.fallback} color={props.fallbackColor} />;
  }
  if (props.icon._tag === "website") {
    const source = toolActivityFaviconUrl(props.icon, props.themeAppearance, 32);
    return source ? (
      <ToolActivityImage
        key={source}
        source={source}
        fallback={props.fallback}
        color={props.fallbackColor}
        themeAppearance={props.themeAppearance}
      />
    ) : (
      <WorkLogIcon icon={props.fallback} color={props.fallbackColor} />
    );
  }
  if (props.icon._tag === "themed-logo") {
    const source =
      props.themeAppearance === "dark"
        ? (props.icon.logoUrlDark ?? props.icon.logoUrl)
        : props.icon.logoUrl;
    return (
      <ToolActivityImage
        key={source}
        source={source}
        fallback={props.fallback}
        color={props.fallbackColor}
        themeAppearance={props.themeAppearance}
      />
    );
  }
  return (
    <NativeAppToolActivityIcon
      environmentId={props.environmentId}
      app={props.icon.app}
      fallback={props.fallback}
      color={props.fallbackColor}
      themeAppearance={props.themeAppearance}
    />
  );
}

function NativeAppToolActivityIcon(props: {
  readonly environmentId: EnvironmentId;
  readonly app: Extract<ToolActivityIcon, { readonly _tag: "native-app" }>["app"];
  readonly fallback: WorkContentIcon;
  readonly color: ColorValue;
  readonly themeAppearance: "light" | "dark";
}) {
  const source = useAssetUrl(props.environmentId, {
    _tag: "native-app-icon",
    app: props.app,
  });
  return source ? (
    <ToolActivityImage
      key={source}
      source={source}
      fallback={props.fallback}
      color={props.color}
      themeAppearance={props.themeAppearance}
    />
  ) : (
    <WorkLogIcon icon={props.fallback} color={props.color} />
  );
}

function ToolActivityImage(props: {
  readonly source: string;
  readonly fallback: WorkContentIcon;
  readonly color: ColorValue;
  readonly themeAppearance: "light" | "dark";
}) {
  const [loaded, setLoaded] = useState(false);
  const [failed, setFailed] = useState(false);
  return (
    <View className="h-4 w-4 items-center justify-center overflow-hidden rounded-[3px] bg-screen">
      {!loaded || failed ? <WorkLogIcon icon={props.fallback} color={props.color} /> : null}
      {!failed ? (
        <View
          style={[
            StyleSheet.absoluteFill,
            props.themeAppearance === "light" ? { filter: [{ brightness: 0.7 }] } : undefined,
          ]}
        >
          <Image
            source={props.source}
            cachePolicy="memory-disk"
            contentFit="contain"
            style={[
              StyleSheet.absoluteFill,
              { opacity: loaded ? (props.themeAppearance === "dark" ? 0.7 : 1) : 0 },
            ]}
            onLoad={() => setLoaded(true)}
            onError={() => setFailed(true)}
          />
        </View>
      ) : null}
    </View>
  );
}

function toolGroupSummarySymbolName(kind: ToolGroupSummaryKind): AppSymbolName {
  switch (kind) {
    case "pull-request":
    case "link-pr":
    case "unlink-pr":
    case "list-prs":
    case "watch-pr":
    case "unwatch-pr":
      return PullRequestGlyph.pullRequest;
    case "read":
      return { ios: "eye", android: "visibility" };
    case "edit":
      return { ios: "square.and.pencil", android: "edit" };
    case "thread-create":
      return { ios: "bubble.left", android: "chat" };
    case "command":
      return { ios: "terminal", android: "terminal" };
    case "device":
      return { ios: "iphone", android: "smartphone" };
    case "browser":
    case "search":
      return { ios: "globe", android: "public" };
    case "code-search":
      return "magnifyingglass";
    case "other":
      return { ios: "wrench", android: "build" };
    case "reasoning":
      return { ios: "brain", android: "psychology" };
    case "agent-tool":
      return "robot";
    case "tone-tool":
      return { ios: "bolt", android: "bolt" };
    case "dynamic-tool":
    case "update":
    case "mixed":
      return { ios: "hammer", android: "construction" };
  }
}

type AgentToolDetail = NonNullable<NativeAgentActivity["detail"]>;

function AgentWorkDetail({ detail, theme }: { detail: AgentToolDetail; theme: "light" | "dark" }) {
  const gt = useGT();
  const {
    command,
    filePath,
    offset,
    limit,
    pattern,
    content,
    oldText,
    newText,
    output,
    exitCode,
    truncated,
  } = detail;
  const args = toolCallLines({ args: { filePath, offset, limit, pattern, content } });
  return (
    <WorkLogDetailScroll>
      {command ? <WorkLogToolCall call={toolCallLines({ command })} theme={theme} /> : null}
      {args.args ? <WorkLogToolCall call={args} theme={theme} /> : null}
      {oldText ? (
        <Text selectable className="font-mono text-2xs leading-normal text-danger-foreground">
          {oldText.replace(/^/gm, "- ")}
        </Text>
      ) : null}
      {newText ? (
        <Text
          selectable
          className="font-mono text-2xs leading-normal text-adaptive-emerald-600-400"
        >
          {newText.replace(/^/gm, "+ ")}
        </Text>
      ) : null}
      {output ? (
        <Text selectable className="mt-1.5 font-mono text-2xs leading-normal text-foreground-muted">
          <WorkLogToolText text={output} theme={theme} />
        </Text>
      ) : null}
      {exitCode !== undefined ? (
        <Text
          className={cn(
            "mt-1.5 font-mono text-2xs leading-normal",
            exitCode ? "text-danger-foreground" : "text-foreground-muted",
          )}
        >
          exit {exitCode}
        </Text>
      ) : null}
      {truncated ? (
        <Text className="text-3xs text-foreground-muted">{gt("Details truncated.")}</Text>
      ) : null}
    </WorkLogDetailScroll>
  );
}

export function NativeAgentWorkLog({
  rows,
  active,
  truncated,
}: {
  readonly rows: readonly NativeAgentActivity[];
  readonly active: boolean;
  readonly truncated: boolean;
}) {
  const gt = useGT();
  const messages = useMessages();
  const [expanded, setExpanded] = useState(false);
  const [openId, setOpenId] = useState<string | null>(null);
  const { appearance, themeAppearance, themeVariables } = useAppearancePreferences();
  const iconSubtleColor = themeVariables["--color-icon-subtle"];
  const { fontScale } = useWindowDimensions();
  const rowSizing = deriveThreadWorkLogSizing({ baseFontSize: appearance.baseFontSize, fontScale });
  const latest = rows.at(-1);
  if (!latest) return null;
  const failed = rows.some((row) => row.status === "failed");
  const summary = [
    gt("Progress"),
    rows.length,
    failed ? rowStatusLabel("failed", messages) : null,
    expanded ? null : latest.label,
  ]
    .filter(Boolean)
    .join(" · ");
  return (
    <WorkLogBlock>
      <ThreadWorkGroupToggle
        rowSizing={rowSizing}
        expanded={expanded}
        iconSubtleColor={iconSubtleColor}
        summary={summary}
        summaryKind="agent-tool"
        themeAppearance={themeAppearance}
        hasFailure={false}
        shimmer={active && !expanded}
        onToggle={() => setExpanded((value) => !value)}
      />
      {expanded ? (
        <WorkLogRows>
          {truncated ? (
            <Text className="text-xs leading-4 text-foreground-muted">
              {gt("Only recent steps are available.")}
            </Text>
          ) : null}
          {rows.map((row) => {
            const detail = visibleAgentDetail(row);
            const canExpand = !!detail;
            const open = canExpand && openId === row.id;
            const start = formatMessageTimestamp(row.at);
            const end = row.endedAt && formatMessageTimestamp(row.endedAt);
            const metadata = [
              start && end && end !== start ? `${start} – ${end}` : start || end,
              row.kind === "tool" ? gt("Tool") : gt("Progress"),
              row.status === "info" ? null : rowStatusLabel(row.status, messages),
            ]
              .filter(Boolean)
              .join(" · ");
            return (
              <View key={row.id}>
                <WorkLogPressable
                  rowSizing={rowSizing}
                  {...(canExpand
                    ? {
                        accessibilityRole: "button" as const,
                        accessibilityLabel: metadata + ": " + row.label,
                        accessibilityState: { expanded: open },
                        onPress: () => setOpenId(open ? null : row.id),
                      }
                    : {})}
                >
                  <WorkRowContent
                    live={active && row.status === "running" && !open}
                    icon={workRowSymbolName(row.kind === "tool" ? "wrench" : "message")}
                    iconSubtleColor={iconSubtleColor}
                    label={row.label}
                    themeAppearance={themeAppearance}
                    failed={row.status === "failed"}
                    destructive={row.status === "failed"}
                  />
                  {canExpand ? (
                    <ThreadDisclosureChevron
                      expanded={open}
                      collapsedDirection="right"
                      size={11}
                      tintColor={iconSubtleColor}
                    />
                  ) : null}
                </WorkLogPressable>
                <View className="pl-8">
                  <Text className="text-xs leading-4 tabular-nums text-foreground-muted">
                    {metadata}
                  </Text>
                  {open && detail ? (
                    <AgentWorkDetail detail={detail} theme={themeAppearance} />
                  ) : null}
                </View>
              </View>
            );
          })}
        </WorkLogRows>
      ) : null}
    </WorkLogBlock>
  );
}
