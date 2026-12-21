import { NativeAgentDetails } from "./NativeAgentDetails";
import type { NativeAgentTarget } from "./NativeAgentDetailsButton";
import { ThreadAgentsSheet } from "./ThreadAgentsSheet";
import { EnvironmentId, RunId, ThreadId } from "@t3tools/contracts";
import * as DateTime from "effect/DateTime";
import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vite-plus/test";
import type { ThreadFeedActivity, ThreadFeedEntry } from "../../lib/threadActivity";
import { ThreadSubagentGroup } from "./thread-subagent-group";

const state = vi.hoisted(() => ({
  agents: [] as unknown[],
  target: null as NativeAgentTarget | null,
  change: () => {},
  operate: false,
  interrupt: vi.fn(async () => ({ _tag: "Success" })),
  toggled: [] as Array<[string, string]>,
}));

vi.mock("react-native-safe-area-context", () => ({
  SafeAreaProvider: "div",
  SafeAreaView: "div",
  useSafeAreaInsets: () => ({ bottom: 0 }),
}));
vi.mock("expo-haptics", () => ({ selectionAsync: async () => {} }));
vi.mock("react-native-gesture-handler", () => ({
  GestureDetector: ({ children }: { children: ReactNode }) => children,
}));
vi.mock("@legendapp/list/react-native", () => ({
  LegendList: ({
    data,
    renderItem,
    ListEmptyComponent,
  }: {
    data: Array<{ key: string }>;
    renderItem: (info: { item: { key: string } }) => ReactNode;
    ListEmptyComponent?: ReactNode;
  }) =>
    data.length === 0 ? (
      <>{ListEmptyComponent ?? null}</>
    ) : (
      <div>
        {data.map((item) => (
          <div key={item.key}>{renderItem({ item })}</div>
        ))}
      </div>
    ),
}));
vi.mock("../../native/NativeScrollViewMarker", () => ({
  NativeScrollView: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));
vi.mock("../layout/workspace-inspector-sheet", async () => {
  const { createContext } = await import("react");
  return { InspectorSheetContext: createContext(null) };
});
vi.mock("../../components/ui/TreeRow", () => ({
  TREE_TEXT_INSET: 0,
  TreeBranch: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  TreeRow: ({
    title,
    meta,
    footer,
    onPress,
    stop,
  }: {
    title: string;
    meta?: ReactNode;
    footer?: ReactNode;
    onPress?: () => void;
    stop?: { accessibilityLabel: string; disabled: boolean; onPress: () => void } | null;
  }) => (
    <div>
      {onPress ? (
        <button role="button" onClick={onPress}>
          {title}
        </button>
      ) : (
        <span>{title}</span>
      )}
      <div>{meta}</div>
      {footer ? <div>{footer}</div> : null}
      {stop ? (
        <button role="button" disabled={stop.disabled} onClick={stop.onPress}>
          {stop.accessibilityLabel}
        </button>
      ) : null}
    </div>
  ),
}));
vi.mock("./ThreadWorkflowGroup", () => ({
  ThreadWorkflowGroup: () => null,
  MetaSeparator: () => <span>·</span>,
}));
vi.mock("../../components/ui/ScreenContent", () => ({ ScreenContent: "div" }));
vi.mock("../../components/ui/SheetHeader", () => ({
  SheetHeader: ({ title, onClose }: { title: string; onClose: () => void }) => (
    <button onClick={onClose}>{title}</button>
  ),
}));
vi.mock("../../components/ui/SheetPane", () => ({ SheetPane: "div" }));
vi.mock("../../components/ui/ListSection", () => ({ LIST_SECTION_RADIUS: 12 }));
vi.mock("react-native", () => ({
  Platform: { OS: "ios", isPad: false, select: (obj: Record<string, unknown>) => obj.ios ?? obj.default },
  StyleSheet: { hairlineWidth: 0.5, create: <T,>(styles: T) => styles },
  findNodeHandle: () => null,
  useWindowDimensions: () => ({ width: 390, height: 844, fontScale: 1 }),
  ScrollView: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  Modal: ({ children }: { children: ReactNode }) => <div role="dialog">{children}</div>,
  View: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  Pressable: ({
    children,
    onPress,
    disabled,
    accessibilityRole,
    accessibilityHint,
  }: {
    children: ReactNode;
    onPress?: () => void;
    disabled?: boolean;
    accessibilityRole?: string;
    accessibilityHint?: string;
  }) => (
    <button role={accessibilityRole} disabled={disabled} title={accessibilityHint} onClick={onPress}>
      {children}
    </button>
  ),
}));
vi.mock("@effect/atom-react", () => ({
  useAtomMount: () => {},
  useAtomValue: (atom: string, select?: (value: unknown) => unknown) => {
    if (atom === "agents") {
      const value = { projection: { subagents: state.agents, turnItems: [] } };
      return select ? select(value) : value;
    }
    if (atom === "subagents-source") {
      const value = { runs: [], subagents: state.agents };
      return select ? select(value) : value;
    }
    if (atom === "descendant-subagents") {
      return select ? select([]) : [];
    }
    if (atom === "family") {
      const value = { _tag: "Success", value: { _tag: "settled" } };
      return select ? select(value) : value;
    }
    if (atom === "permission") return state.operate;
    return select ? select(null) : null;
  },
}));
vi.mock("@react-navigation/native", () => ({
  StackActions: {
    replace: (name: string, target: NativeAgentTarget) => ({ name, target }),
    push: (name: string, target: NativeAgentTarget) => ({ name, target }),
  },
  useNavigation: () => ({
    navigate: (name: string, target: NativeAgentTarget) => {
      expect(name).toBe("NativeAgentDetails");
      state.target = target;
      state.change();
    },
    dispatch: ({ name, target }: { name: string; target: NativeAgentTarget }) => {
      expect(name).toBe("NativeAgentDetails");
      state.target = target;
      state.change();
    },
    goBack: () => {
      state.target = null;
      state.change();
    },
  }),
}));
vi.mock("../../components/ui/AppBar", () => ({
  AppBar: ({ title, onBack }: { title: string; onBack?: () => void }) => (
    <button onClick={onBack}>{title}</button>
  ),
}));
vi.mock("../../components/ui/AppText", () => ({
  AppText: ({ children }: { children: ReactNode }) => <span>{children}</span>,
}));
vi.mock("../../components/ui/ErrorText", () => ({
  ErrorText: ({ children }: { children: ReactNode }) => <span>{children}</span>,
}));
vi.mock("../../components/ui/AppSymbol", () => ({ SymbolView: () => null }));
vi.mock("../../components/ProviderIcon", () => ({
  ProviderIcon: () => null,
  ProviderInstanceIcon: () => null,
}));
vi.mock("../../components/ui/Dialog", () => ({
  confirm: ({ onConfirm }: { onConfirm: () => void }) => onConfirm(),
  alert: () => {},
}));
vi.mock("../../components/ui/IconButton", () => ({
  IconButton: ({
    onPress,
    accessibilityLabel,
  }: {
    onPress: () => void;
    accessibilityLabel: string;
  }) => <button onClick={onPress}>{accessibilityLabel}</button>,
}));
vi.mock("../../state/server", () => ({ serverEnvironment: { configValueAtom: () => "config" } }));
vi.mock("../../state/entities", () => ({
  useServerConfigs: () => new Map(),
  useEnvironmentServerConfig: () => null,
  useProjects: () => [],
  useQuietThreadShell: () => null,
  useProject: () => null,
}));
vi.mock("../../state/linkedThread", () => ({
  useLinkedThreadReach: () => ({ ownConnection: () => undefined, isLinked: () => false }),
}));
vi.mock("../../state/threads", () => ({
  environmentThreadDetails: {
    threadAtom: () => "agents",
    turnSubagentsAtom: () => "turn",
    subagentsSourceAtom: () => "subagents-source",
  },
  environmentThreadShells: {
    descendantSubagentsAtom: () => "descendant-subagents",
    quietThreadShellAtom: () => "shell",
  },
  threadFamilies: {
    familyAtom: () => "family",
    mountAtom: () => "mount",
  },
  threadEnvironment: { interruptTurn: "interrupt" },
}));
vi.mock("../../state/orchestration", () => ({
  orchestrationEnvironment: { stopWorkflow: { permissionAtom: () => "permission" } },
}));
vi.mock("../../state/session", () => ({
  useEnvironmentScope: () => state.operate,
}));
vi.mock("../../state/use-atom-command", () => ({
  useAtomCommand: (command: string) => (command === "interrupt" ? state.interrupt : undefined),
}));
vi.mock("./use-visible-second-clock", () => ({
  useVisibleSecondClock: () => 60000,
  useVisibleElapsedClock: () => 60000,
}));
vi.mock("./thread-inspector-navigation", () => ({ useOpenThreadInspector: () => () => false }));
vi.mock("./useOpenLinkedThread", () => ({ useOpenLinkedThreadRead: () => () => {} }));
vi.mock("./work-log-layout", () => ({
  WorkLogBlock: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  WorkLogIconSlot: ({ children }: { children: ReactNode }) => <span>{children}</span>,
  WorkLogPressable: ({
    children,
    onPress,
    disabled,
    accessibilityRole,
  }: {
    children: ReactNode;
    onPress?: () => void;
    disabled?: boolean;
    accessibilityRole?: string;
  }) => (
    <button role={accessibilityRole} disabled={disabled} onClick={onPress}>
      {children}
    </button>
  ),
}));
vi.mock("./NativeAgentMessages", () => ({
  NativeAgentPrompt: ({ text }: { text: string }) => <div data-prompt>{text}</div>,
  NativeAgentReply: ({ text }: { text: string }) => <div data-reply>{text}</div>,
}));
vi.mock("./thread-work-log-content", () => ({
  NativeAgentWorkLog: ({
    rows,
    active,
    truncated,
  }: {
    rows: readonly { label: string; status: string }[];
    active: boolean;
    truncated: boolean;
  }) => (
    <div data-work={active ? "live" : "done"} data-truncated={String(truncated)}>
      {rows.map((row) => row.label).join("\n")}
    </div>
  ),
}));

it("renders inline subagent rows with Show more disclosure, opens NativeAgentDetails, and stops permitted agents in the sheet", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  state.toggled = [];
  state.target = null;
  state.operate = false;
  state.interrupt.mockClear();

  const items = ["A", "B"].map((id) => ({
    type: "subagent" as const,
    id,
    subagentId: id,
    threadId: ThreadId.make("parent"),
    runId: RunId.make("run"),
    title: id,
    origin: "provider_native" as const,
    childThreadId: null,
    driver: "claudeAgent" as const,
    status: "running" as const,
    canStop: true,
    prompt: `Inspect ${id}`,
    progress: `Read ${id}\nEdit ${id}`,
    result: null,
    startedAt: DateTime.makeUnsafe(0),
    updatedAt: DateTime.makeUnsafe(1000),
    completedAt: null,
  }));
  const entry = {
    type: "activity-group" as const,
    id: "group-1",
    createdAt: "2026-01-01T00:00:00Z",
    runId: RunId.make("run"),
    activities: items.map((item) => ({ projectedItem: { item } })) as unknown as ThreadFeedActivity[],
    agentToggle: {
      groupId: "agents:run",
      count: 1,
      expanded: false,
      summary: "2 running",
    },
  } satisfies Extract<ThreadFeedEntry, { type: "activity-group" }>;
  state.agents = items;

  function Stack({ children }: { children: ReactNode }) {
    return (
      <>
        {children}
        {state.target ? (
          <div data-detail>
            <NativeAgentDetails route={{ params: state.target }} />
          </div>
        ) : null}
      </>
    );
  }
  const host = document.createElement("div");
  const root = createRoot(host);
  let sheet = false;
  const render = () =>
    act(() =>
      root.render(
        <Stack>
          {sheet ? (
            <ThreadAgentsSheet
              route={{
                params: {
                  environmentId: EnvironmentId.make("local"),
                  threadId: ThreadId.make("parent"),
                },
              }}
            />
          ) : (
            <ThreadSubagentGroup
              entry={entry}
              environmentId={EnvironmentId.make("local")}
              onToggle={(groupId, anchorKey) => state.toggled.push([groupId, anchorKey])}
            />
          )}
        </Stack>,
      ),
    );
  state.change = render;
  const findButton = (predicate: (el: HTMLButtonElement) => boolean) =>
    [...host.querySelectorAll("button")].find(predicate)!;

  try {
    render();
    expect(host.textContent).toContain("B");
    expect(host.textContent).toContain("Show 1 more");
    act(() => findButton((el) => el.textContent === "Show 1 more").click());
    expect(state.toggled).toEqual([["agents:run", "group-1"]]);

    const detail = () => host.querySelector("[data-detail]")?.textContent;
    act(() => findButton((el) => el.textContent?.startsWith("B") ?? false).click());
    expect(state.target).toEqual({
      environmentId: "local",
      threadId: "parent",
      runId: "run",
      subagentId: "B",
    });
    expect(detail()).toContain("Inspect B");
    expect(detail()).toContain("Read B\nEdit B");

    // Verify ThreadAgentsSheet tree opens NativeAgentDetails and stops permitted agents
    state.target = null;
    state.operate = true;
    sheet = true;
    render();
    expect(host.textContent).toContain("Agents");
    expect(host.textContent).toContain("Stop agent A");
    await act(async () => findButton((el) => el.textContent === "Stop agent A").click());
    expect(state.interrupt.mock.calls).toEqual([
      [{ environmentId: "local", input: { threadId: "parent", subagentId: "A" } }],
    ]);
    act(() => findButton((el) => el.textContent === "A").click());
    expect(detail()).toContain("Inspect A");
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});
