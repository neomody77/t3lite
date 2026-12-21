import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import {
  SettingsEnvironmentFilterProvider,
  useSettingsEnvironmentFilter,
} from "../settings/settings-environment-filter";
import { ClientDiagnosticsSection } from "./ClientDiagnosticsSection";

const api = vi.hoisted(() => ({
  subscribe: () => () => {},
  snapshot: vi.fn(),
  start: vi.fn(),
  clear: vi.fn(),
  stop: vi.fn(),
  allowOnce: vi.fn(),
  revoke: vi.fn(),
  upload: vi.fn(),
}));
const copyText = vi.hoisted(() => vi.fn(async () => true));
const alertMock = vi.hoisted(() => vi.fn());

vi.mock("@t3tools/client-runtime/diagnostics", () => ({
  clientDiagnostics: api,
  formatLocalDiagnostics: (entries: { at: number; event: string; route: string; detail?: string }[]) =>
    entries
      .map((e) => `${new Date(e.at).toISOString()}  ${e.event}  ${e.route}${e.detail ? `  ${e.detail}` : ""}`)
      .join("\n"),
}));
vi.mock("../../lib/copyTextWithHaptic", () => ({ tryCopyTextWithHaptic: copyText }));
vi.mock("../../components/ui/Dialog", () => ({ alert: alertMock }));
vi.mock("@t3tools/client-runtime/state/project-grouping", () => ({ buildProjectGroups: () => [] }));
vi.mock("../../state/project-grouping", () => ({ useMobileProjectGroupingSettings: () => ({}) }));
vi.mock("../../state/entities", () => ({ useProjects: () => [] }));
const servers = ["alpha", "beta"].map((environmentId) => ({
  environmentId,
  label: environmentId,
  serverConfig: {},
  connection: { phase: "connected" },
}));
let environments = servers;
vi.mock("../../state/environments", () => ({ useEnvironments: () => ({ environments }) }));
vi.mock("react-native", () => ({ View: "div" }));
vi.mock("../../components/ui/AppText", () => ({
  AppText: ({ children }: { children: ReactNode }) => <span>{children}</span>,
}));
vi.mock("../settings/components/SettingsSection", () => ({
  SettingsSection: ({ children }: { children: ReactNode }) => <section>{children}</section>,
}));
vi.mock("../../components/ui/ListActionRow", () => ({
  ListActionRow: ({
    label,
    disabled,
    onPress,
  }: {
    label: string;
    disabled: boolean;
    onPress: () => void;
  }) => (
    <button disabled={disabled} onClick={onPress}>
      {label}
    </button>
  ),
}));
vi.mock("../settings/components/SettingsSwitchRow", () => ({
  SettingsSwitchRow: ({
    label,
    disabled,
    onValueChange,
    value,
  }: {
    label: string;
    disabled: boolean;
    onValueChange: (v: boolean) => void;
    value: boolean;
  }) => (
    <button disabled={disabled} onClick={() => onValueChange(!value)}>
      {label}
    </button>
  ),
}));

const empty = {
  available: true,
  recording: true,
  expiresAt: 0,
  remote: false,
  sending: false,
  result: "idle" as const,
  code: "",
  events: [] as { atMs: number; event: string; route: string }[],
  entries: [] as { v: 1; at: number; event: string; route: string; detail?: string }[],
};
const buffered = {
  ...empty,
  events: [
    { atMs: 0, event: "connected", route: "rtc" },
    { atMs: 4, event: "error", route: "rtc" },
  ],
  entries: [
    { v: 1 as const, at: 1_700_000_000_000, event: "connected", route: "rtc" },
    {
      v: 1 as const,
      at: 1_700_000_000_004,
      event: "error",
      route: "rtc",
      detail: "send:rejected:refused",
    },
  ],
};

function FilterButtons() {
  const { availableTargets, toggleEnvironment } = useSettingsEnvironmentFilter();
  return availableTargets.map(({ environmentId }) => (
    <button key={environmentId} onClick={() => toggleEnvironment(environmentId)}>
      toggle {environmentId}
    </button>
  ));
}

function mount() {
  const container = document.createElement("div");
  const root = createRoot(container);
  const render = (snapshot: typeof empty | typeof buffered) => {
    api.snapshot.mockImplementation((id) => (id === "beta" ? snapshot : empty));
    act(() =>
      root.render(
        <SettingsEnvironmentFilterProvider open>
          <FilterButtons />
          <ClientDiagnosticsSection />
        </SettingsEnvironmentFilterProvider>,
      ),
    );
  };
  const button = (label: string) =>
    Array.from(container.querySelectorAll("button")).find((b) => b.textContent === label);
  const click = (label: string) => act(() => button(label)!.click());
  render(empty);
  return { render, button, click, container, unmount: () => act(() => root.unmount()) };
}

afterEach(() => {
  vi.clearAllMocks();
  environments = servers;
});

describe("client diagnostics always-on local log and consent", () => {
  it("allows previewing and copying local logs without a manual start and revokes without clearing on scope change", async () => {
    const ui = mount();
    ui.click("beta");
    ui.render(buffered);
    expect(ui.button("Start recording")).toBeUndefined();
    expect(ui.button("Preview report")?.disabled).toBe(false);
    expect(ui.button("Copy local log")?.disabled).toBe(false);
    ui.click("Preview report");
    expect(ui.container.textContent).toContain("send:rejected:refused");
    await act(async () => {
      ui.button("Copy local log")!.click();
    });
    expect(copyText).toHaveBeenCalledOnce();
    ui.render({ ...buffered, remote: true });
    expect(ui.button("Upload this report once")?.disabled).toBe(true);
    ui.click("toggle beta");
    expect(api.revoke).toHaveBeenCalledWith("beta");
    expect(api.stop).not.toHaveBeenCalled();
    expect(api.clear).not.toHaveBeenCalled();
    ui.unmount();
  });

  it("uploads only the exact previewed snapshot and clears only after explicit confirmation", () => {
    const ui = mount();
    ui.click("beta");
    ui.render(buffered);
    ui.click("Preview report");
    ui.render({
      ...buffered,
      entries: [
        ...buffered.entries,
        { v: 1, at: 1_700_000_000_010, event: "message", route: "rtc" },
      ],
    });
    expect(ui.container.textContent).not.toContain("message");
    ui.click("Upload this report once");
    expect(api.upload).toHaveBeenCalledTimes(1);
    expect(api.upload.mock.calls[0]?.[0]).toBe("beta");
    expect(api.upload.mock.calls[0]?.[1]).toBe(buffered);

    ui.click("Clear local log");
    expect(api.clear).not.toHaveBeenCalled();
    const buttons = alertMock.mock.calls[0]?.[2] as { text: string; onPress?: () => void }[];
    act(() => buttons.find((b) => b.text === "Clear")?.onPress?.());
    expect(api.clear).toHaveBeenCalledWith("beta");
    ui.unmount();
  });

  it("keeps local preview and copy available while disconnected, but disables upload and pull", () => {
    environments = [{ ...servers[1]!, connection: { phase: "backoff" } }];
    const ui = mount();
    ui.render({ ...buffered, available: false });
    expect(ui.button("Preview report")?.disabled).toBe(false);
    expect(ui.button("Copy local log")?.disabled).toBe(false);
    expect(ui.button("Allow one server pull")?.disabled).toBe(true);
    ui.click("Preview report");
    expect(ui.button("Upload this report once")?.disabled).toBe(true);
    ui.unmount();
  });
});
