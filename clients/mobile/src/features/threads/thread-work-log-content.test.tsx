import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vite-plus/test";
import { NativeAgentWorkLog } from "./thread-work-log-content";
import { formatMessageTimestamp } from "./messageTimestamp";

const { shimmer } = vi.hoisted(() => ({
  shimmer: vi.fn(() => ({ setValue: vi.fn(), interpolate: vi.fn() })),
}));
vi.mock("../../lib/highlights", () => ({
  highlightCommand: () => null,
  highlightCode: () => null,
}));
vi.mock("react-native", () => ({
  ScrollView: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  View: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  Pressable: ({
    onPress,
    children,
    accessibilityState,
  }: {
    onPress: () => void;
    children: ReactNode;
    accessibilityState: { expanded: boolean };
  }) => (
    <button onClick={onPress} aria-expanded={accessibilityState.expanded}>
      {children}
    </button>
  ),
  useAnimatedValue: shimmer,
  useWindowDimensions: () => ({ fontScale: 1 }),
}));
vi.mock("react-native-reanimated", () => ({
  default: { View: () => null },
  useSharedValue: () => ({ set: vi.fn() }),
  useAnimatedStyle: () => ({}),
  withTiming: vi.fn(),
  ReduceMotion: { System: 0 },
}));
vi.mock("react-native-svg", () => ({}));
vi.mock("expo-image", () => ({}));
vi.mock("expo-haptics", () => ({ selectionAsync: vi.fn() }));
vi.mock("@expo/ui/community/masked-view", () => ({}));
vi.mock("@react-navigation/native", () => ({ useIsFocused: () => true }));
vi.mock("../../lib/appState", () => ({
  useAppActive: () => true,
  useReduceMotionEnabled: () => true,
}));
vi.mock("../../state/assets", () => ({}));
vi.mock("../../components/T3Wordmark", () => ({}));
vi.mock("./BrowserAppIcon", () => ({}));
vi.mock("../../components/ui/AppSymbol", () => ({
  SymbolView: ({ name }: { name: { android?: string } }) => <i data-icon={name.android} />,
}));
vi.mock("../../components/ui/AppText", () => ({
  AppText: ({ children }: { children: ReactNode }) => <span>{children}</span>,
}));
vi.mock("../../components/ui/ErrorText", () => ({
  ErrorText: ({ enabled, children }: { enabled: boolean; children: ReactNode }) => (
    <span data-error={enabled}>{children}</span>
  ),
}));
vi.mock("../settings/appearance/AppearancePreferencesProvider", () => ({
  useAppearancePreferences: () => ({
    appearance: { baseFontSize: 14 },
    themeAppearance: "dark",
    themeVariables: { "--color-icon-subtle": "white" },
  }),
}));

it("discloses 32 snapshot rows without inventing tool details or animating stale work", async () => {
  const host = document.createElement("div");
  const root = createRoot(host);
  const rows = Array.from({ length: 32 }, (_, i) => ({
    id: String(i),
    label: `snapshot ${i}`,
    kind: i === 0 ? ("progress" as const) : ("tool" as const),
    status:
      i === 0
        ? ("info" as const)
        : i === 1
          ? ("failed" as const)
          : i === 31
            ? ("running" as const)
            : ("completed" as const),
    at: i === 0 ? "" : "2026-01-01T10:00:00Z",
    ...(i === 1 ? { endedAt: "2026-01-01T10:03:00Z" } : {}),
  }));
  const click = async (index: number) => act(() => host.querySelectorAll("button")[index]!.click());
  try {
    await act(() => root.render(<NativeAgentWorkLog active={false} rows={[]} truncated={false} />));
    expect(host.textContent).toBe("");
    await act(() => root.render(<NativeAgentWorkLog active={false} rows={rows} truncated />));
    expect(host.querySelectorAll("button")).toHaveLength(1);
    expect(host.textContent).toContain("snapshot 31");
    await click(0);
    expect(host.querySelectorAll("button")).toHaveLength(1);
    expect(host.textContent).toContain("Only recent steps are available.");
    expect(host.textContent).toContain("snapshot 0Progress");
    const start = formatMessageTimestamp("2026-01-01T10:00:00Z");
    const end = formatMessageTimestamp("2026-01-01T10:03:00Z");
    expect(host.textContent).toContain(`${start} – ${end} · Tool · Failed`);
    expect(host.querySelector("[data-error=true]")?.textContent).toBe("snapshot 1");
    expect(host.querySelectorAll("[data-icon=build]")).toHaveLength(31);
    expect(shimmer).not.toHaveBeenCalled();
    await act(() => root.render(<NativeAgentWorkLog active rows={rows} truncated={false} />));
    expect(shimmer).toHaveBeenCalled();
    expect(host.textContent).not.toContain("Only recent");
    await click(0);
    expect(host.querySelectorAll("button")).toHaveLength(1);
  } finally {
    await act(() => root.unmount());
  }
});

it("discloses real command, file, edit and search data without repeating the label", async () => {
  const host = document.createElement("div");
  const root = createRoot(host);
  const rows = [
    { label: "Bash", detail: { command: "pwd", output: "/tmp", exitCode: 0, truncated: true } },
    {
      label: "Read",
      detail: { filePath: "src/file.ts", offset: 0, limit: 10, content: "line one" },
    },
    { label: "Edit", detail: { oldText: "old\nsecond", newText: "new" } },
    { label: "Grep", detail: { pattern: "target", output: "match" } },
    { label: "Empty", detail: { command: " ", truncated: true } },
    { label: "Repeat", detail: { output: "Repeat" } },
  ].map((row, i) => ({
    ...row,
    id: String(i),
    kind: "tool" as const,
    status: "completed" as const,
    at: "",
  }));
  const click = async (index: number) => act(() => host.querySelectorAll("button")[index]!.click());
  try {
    await act(() =>
      root.render(<NativeAgentWorkLog active={false} rows={rows} truncated={false} />),
    );
    await click(0);
    expect(host.querySelectorAll("button")).toHaveLength(5);
    expect(host.textContent).not.toContain("pwd");
    await click(1);
    expect(host.textContent?.match(/Bash/g)).toHaveLength(1);
    for (const text of ["pwd", "/tmp", "exit 0", "Details truncated."])
      expect(host.textContent).toContain(text);
    await click(2);
    expect(host.textContent).not.toContain("pwd");
    for (const text of ["src/file.ts", "offset0", "limit10", "line one"])
      expect(host.textContent).toContain(text);
    await click(3);
    expect(host.textContent).toContain("- old\n- second+ new");
    await click(4);
    expect(host.textContent).toContain("pattern targetmatch");
    await click(4);
    expect(host.textContent).not.toContain("match");
  } finally {
    await act(() => root.unmount());
  }
});
