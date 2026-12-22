import {
  NAVIGATION_TAB_LABELS,
  selectedNavigationTab,
  visibleNavigationTabs,
} from "./navigation-tab-order";
import { requireNativeView } from "expo";
import { msg, useGT, useMessages } from "gt-react-native";
import { CommonActions, useNavigation } from "@react-navigation/native";
import { useAtomValue } from "@effect/atom-react";
import { useState } from "react";
import {
  Keyboard,
  Modal,
  Pressable,
  processColor,
  Text,
  useWindowDimensions,
  View,
  type NativeSyntheticEvent,
  type ViewProps,
} from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { SymbolView } from "../../../components/ui/AppSymbol";
import { useAndroidControlSizing } from "../../../components/ui/useAndroidControlSizing";
import { useToolbarLayout } from "../../../components/ui/useToolbarLayout";
import { rootNavigationRef } from "../../../lib/rootNavigation";
import { environmentServerConfigsAtom } from "../../../state/server";
import { useWorkspaceConnectionState } from "../../../state/workspace";
import {
  resolveAllEnabledPluginPages,
  resolveMobilePluginIcon,
} from "../../plugins/pluginShortcuts";
import { androidWorkspaceNavigationColors } from "./android-workspace-navigation-colors";
import {
  androidWorkspaceTabNavigationState,
  type AndroidWorkspaceNavigationTab,
} from "./android-workspace-tabs";
import { useAppearancePreferences } from "../../settings/appearance/AppearancePreferencesProvider";
import { useSoftKeyboardShowing } from "../../keyboard/useSoftKeyboardShowing";
import { useAdaptiveWorkspaceLayout } from "../adaptive-workspace-context";
import { useAndroidWorkspaceRoot } from "./AndroidWorkspaceTabsProvider";
import { useNavigationTabOrder, useHiddenNavigationTabs } from "./navigation-tabs";
import { useWorkspaceTabs } from "./WorkspaceTabsContext";
import { FLOATING_TABS, floatingTabsMetrics } from "./floating-workspace-tabs";

// Matches RAIL_WIDTH in the native rail.
export const ANDROID_WORKSPACE_RAIL_WIDTH = 72;

interface NativeNavigationProps extends ViewProps {
  readonly rail: boolean;
  readonly floating: boolean;
  readonly tabs: readonly string[];
  readonly tabTitles: Readonly<Record<string, string>>;
  readonly expandedTabTitles: Readonly<Record<string, string>>;
  readonly newThreadTitle: string;
  readonly selectedTab: AndroidWorkspaceNavigationTab;
  readonly dark: boolean;
  readonly textScale: number;
  readonly newEnabled: boolean;
  readonly safeAreaTop: number;
  readonly safeAreaBottom: number;
  readonly headerHeight: number;
  readonly containerColor: number;
  readonly selectedColor: number;
  readonly indicatorColor: number;
  readonly unselectedColor: number;
  readonly actionColor: number;
  readonly actionContentColor: number;
  readonly onTabSelected: (
    event: NativeSyntheticEvent<{ readonly tab: AndroidWorkspaceNavigationTab }>,
  ) => void;
  readonly onNewThread: () => void;
  readonly onOverlayChange: (event: NativeSyntheticEvent<{ readonly overlay: boolean }>) => void;
}

const TAB_TITLES = {
  ...NAVIGATION_TAB_LABELS,
  threads: msg("Chats", { $context: "navigation tab, list of chat threads" }),
  settings: msg("Settings"),
};

const NativeNavigation = requireNativeView<NativeNavigationProps>("T3WorkspaceNavigation");

function nativeColor(value: string) {
  const color = processColor(value);
  return typeof color === "number" ? color : 0;
}

export function AndroidWorkspaceNavigation(props: {
  readonly onNewThread: () => void;
  readonly rail?: boolean;
  readonly floating?: boolean;
  readonly fillWidth?: boolean;
  readonly paneWidth?: number;
  readonly onSelect?: () => void;
  /** The rail needs the whole workspace while it widens over the list. */
  readonly onOverlayChange?: (overlay: boolean) => void;
}) {
  const workspace = useWorkspaceTabs()!;
  const gt = useGT();
  const m = useMessages();
  const order = useNavigationTabOrder();
  const hidden = useHiddenNavigationTabs();
  const root = useAndroidWorkspaceRoot();
  const navigation = useNavigation();
  const insets = useSafeAreaInsets();
  const toolbar = useToolbarLayout();
  const connectionState = useWorkspaceConnectionState();
  const keyboardVisible = useSoftKeyboardShowing();
  const { layout } = useAdaptiveWorkspaceLayout();
  const { themeAppearance, themeVariables: colors } = useAppearancePreferences();
  const { scale, fabSize } = useAndroidControlSizing();
  const window = useWindowDimensions();
  const rail = Boolean(props.rail);
  const floating = !rail && Boolean(props.floating);
  const tabs = [...visibleNavigationTabs(order, hidden, rail ? 5 : 4), "settings" as const];
  const { containerColor, indicatorColor, selectedColor, unselectedColor } =
    androidWorkspaceNavigationColors(colors, rail, floating);
  const selectedTab = selectedNavigationTab(
    order,
    workspace.state.selectedTab,
    root?.settingsOpen ?? false,
    hidden,
    rail ? 5 : 4,
  );
  // FloatingWorkspaceTabs starts the bar at the left inset, so a cutout narrows the room.
  const barWidth =
    (props.paneWidth ?? window.width) -
    (Math.max(insets.left, FLOATING_TABS.edge) - FLOATING_TABS.edge);
  const metrics = floatingTabsMetrics(tabs.length, scale, fabSize, barWidth, props.fillWidth);
  if (!rail && keyboardVisible) return null;

  return (
    <View
      style={
        // The rail draws its own surface and pads the system bars; while open it spans the
        // workspace, so the rest of it must stay transparent.
        rail
          ? { flex: 1 }
          : floating
            ? undefined
            : { backgroundColor: containerColor, paddingBottom: insets.bottom }
      }
    >
      <NativeNavigation
        rail={rail}
        floating={floating}
        tabs={tabs}
        tabTitles={Object.fromEntries(tabs.map((tab) => [tab, m(TAB_TITLES[tab])]))}
        expandedTabTitles={{ pullRequests: gt("Pull requests") }}
        newThreadTitle={gt("New thread")}
        selectedTab={selectedTab}
        dark={themeAppearance === "dark"}
        textScale={scale}
        newEnabled={connectionState.hasConnections}
        safeAreaTop={toolbar.paddingTop}
        safeAreaBottom={insets.bottom}
        headerHeight={toolbar.height}
        containerColor={nativeColor(containerColor)}
        selectedColor={nativeColor(selectedColor)}
        indicatorColor={nativeColor(indicatorColor)}
        unselectedColor={nativeColor(unselectedColor)}
        actionColor={nativeColor(colors["--color-primary"])}
        actionContentColor={nativeColor(colors["--color-primary-foreground"])}
        onTabSelected={(event) => {
          Keyboard.dismiss();
          const tab = event.nativeEvent.tab;
          if (tab !== "settings") workspace.dispatch({ type: "select", tab });
          // Reset the root stack even when a nested settings navigator has focus.
          // The provider renders inside the root stack's layout, so the container's root state is
          // that stack's current state.
          const rootState = rootNavigationRef.getRootState();
          if (root && rootState) {
            navigation.dispatch({
              ...CommonActions.reset(
                androidWorkspaceTabNavigationState(rootState, tab, layout.usesSplitView),
              ),
              target: root.key,
            });
          }
          props.onSelect?.();
        }}
        onNewThread={() => {
          Keyboard.dismiss();
          props.onNewThread();
        }}
        onOverlayChange={(event) => props.onOverlayChange?.(event.nativeEvent.overlay)}
        style={
          rail
            ? { flex: 1 }
            : floating
              ? {
                  width: metrics.pill + 2 * FLOATING_TABS.shadow,
                  height: metrics.height + 2 * FLOATING_TABS.shadow,
                }
              : { height: 80 * Math.max(1, scale) }
        }
      />
    </View>
  );
}

export function FloatingWorkspaceTabs(props: {
  readonly fillWidth?: boolean;
  readonly onNewThread: () => void;
  readonly paneWidth?: number;
  readonly onSelect?: () => void;
}) {
  const gt = useGT();
  const insets = useSafeAreaInsets();
  const navigation = useNavigation();
  const keyboardVisible = useSoftKeyboardShowing();
  const serverConfigs = useAtomValue(environmentServerConfigsAtom);
  const { themeVariables: colors } = useAppearancePreferences();
  const { scale, fabSize } = useAndroidControlSizing();
  const window = useWindowDimensions();
  const order = useNavigationTabOrder();
  const hidden = useHiddenNavigationTabs();
  const [pluginsMenuOpen, setPluginsMenuOpen] = useState(false);
  const tabsCount = visibleNavigationTabs(order, hidden, 4).length + 1;
  const allPluginPages = resolveAllEnabledPluginPages(serverConfigs);

  const barWidth =
    (props.paneWidth ?? window.width) -
    (Math.max(insets.left, FLOATING_TABS.edge) - FLOATING_TABS.edge);
  const baseMetrics = floatingTabsMetrics(tabsCount, scale, fabSize, barWidth, false);
  const pillGap = 8;
  const showPluginsButton = !keyboardVisible && allPluginPages.length > 0;
  const { containerColor, unselectedColor } = androidWorkspaceNavigationColors(colors, false, true);
  const menuLeft = Math.max(insets.left, FLOATING_TABS.edge) + baseMetrics.pill + pillGap;
  const menuBottom = insets.bottom + FLOATING_TABS.bottom + baseMetrics.height + 10;

  return (
    <View
      pointerEvents="box-none"
      style={{
        position: "absolute",
        left: Math.max(insets.left, FLOATING_TABS.edge) - FLOATING_TABS.shadow,
        right: 0,
        bottom: insets.bottom + FLOATING_TABS.bottom - FLOATING_TABS.shadow,
        flexDirection: "row",
        alignItems: "center",
      }}
    >
      <AndroidWorkspaceNavigation
        {...props}
        fillWidth={showPluginsButton ? false : props.fillWidth}
        floating
      />
      {showPluginsButton ? (
        <Pressable
          accessibilityRole="button"
          accessibilityLabel={gt("Plugins")}
          onPress={() => {
            Keyboard.dismiss();
            setPluginsMenuOpen(true);
          }}
          style={({ pressed }) => ({
            marginLeft: pillGap - FLOATING_TABS.shadow,
            width: baseMetrics.height,
            height: baseMetrics.height,
            borderRadius: baseMetrics.height / 2,
            backgroundColor: containerColor,
            alignItems: "center",
            justifyContent: "center",
            borderWidth: 1,
            borderColor: colors["--color-border"],
            elevation: 6,
            shadowColor: "#000000",
            shadowOpacity: 0.14,
            shadowRadius: 8,
            shadowOffset: { width: 0, height: 3 },
            opacity: pressed ? 0.72 : 1,
          })}
        >
          <SymbolView
            name="square.grid.2x2"
            size={20}
            tintColor={pluginsMenuOpen ? colors["--color-foreground"] : unselectedColor}
          />
        </Pressable>
      ) : null}
      <Modal
        visible={pluginsMenuOpen}
        transparent
        animationType="fade"
        statusBarTranslucent
        onRequestClose={() => setPluginsMenuOpen(false)}
      >
        <Pressable
          style={{ flex: 1 }}
          onPress={() => setPluginsMenuOpen(false)}
        >
          <View
            style={{
              position: "absolute",
              left: Math.min(menuLeft, Math.max(16, window.width - 216)),
              bottom: menuBottom,
              minWidth: 184,
              maxWidth: 240,
              borderRadius: 16,
              backgroundColor: containerColor,
              borderWidth: 1,
              borderColor: colors["--color-border"],
              paddingVertical: 6,
              elevation: 10,
              shadowColor: "#000000",
              shadowOpacity: 0.18,
              shadowRadius: 14,
              shadowOffset: { width: 0, height: 6 },
            }}
          >
            {allPluginPages.map((item) => (
              <Pressable
                key={`${item.environmentId}:${item.pluginId}:${item.pageId}`}
                accessibilityRole="button"
                accessibilityLabel={item.title}
                onPress={() => {
                  setPluginsMenuOpen(false);
                  Keyboard.dismiss();
                  navigation.navigate("PluginPage", {
                    environmentId: String(item.environmentId),
                    pluginId: item.pluginId,
                    pageId: item.pageId,
                    title: item.title,
                  });
                }}
                style={({ pressed }) => ({
                  flexDirection: "row",
                  alignItems: "center",
                  gap: 12,
                  paddingHorizontal: 14,
                  paddingVertical: 11,
                  backgroundColor: pressed ? colors["--color-secondary"] : "transparent",
                })}
              >
                <SymbolView
                  name={resolveMobilePluginIcon(item.icon)}
                  size={18}
                  tintColor={colors["--color-foreground"]}
                />
                <Text
                  numberOfLines={1}
                  style={{
                    flexShrink: 1,
                    fontSize: 15,
                    fontWeight: "500",
                    color: colors["--color-foreground"],
                  }}
                >
                  {item.title}
                </Text>
              </Pressable>
            ))}
          </View>
        </Pressable>
      </Modal>
    </View>
  );
}
