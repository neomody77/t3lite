import "../../index.css";
import { expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { act, render } from "../../../test/render";
import { ClientDiagnosticsSettings, useDiagnosticsScopeChange } from "./ClientDiagnosticsSettings";

const { state, api, empty } = vi.hoisted(() => {
  const empty = {
    available: false,
    recording: true,
    sending: false,
    remote: false,
    expiresAt: 0,
    result: "idle",
    code: "",
    events: [] as { atMs: number; event: string; route: string }[],
    entries: [] as { v: 1; at: number; event: string; route: string; detail?: string }[],
  };
  const state = { ids: ["second"], report: { ...empty, available: true } };
  const listeners = new Set<() => void>();
  const api = {
    emit: () => listeners.forEach((listener) => listener()),
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    snapshot: (id: string) => (id === "second" ? state.report : empty),
    start: vi.fn(),
    clear: vi.fn(),
    stop: vi.fn(),
    allowOnce: vi.fn(),
    revoke: vi.fn(),
    upload: vi.fn(),
  };
  return { state, api, empty };
});
vi.mock("@t3tools/client-runtime/diagnostics", async (original) => ({
  ...(await original<object>()),
  clientDiagnostics: api,
}));
vi.mock("./SettingsScopeContext", () => ({
  useOptionalSettingsScope: () => null,
  useSettingsScope: () => ({
    scope: { environmentIds: state.ids },
    environment: state.ids.length ? { environmentId: state.ids.at(-1), label: "Test host" } : null,
  }),
}));

function Panel() {
  useDiagnosticsScopeChange();
  return <ClientDiagnosticsSettings />;
}
const button = (name: string) => page.getByRole("button", { name, exact: true });
const buffered = {
  ...empty,
  available: true,
  events: [{ atMs: 0, event: "connected", route: "rtc" }],
  entries: [
    {
      v: 1 as const,
      at: 1_700_000_000_000,
      event: "connected",
      route: "rtc",
      detail: "phase:connected",
    },
  ],
};
function reset() {
  vi.clearAllMocks();
  state.ids = ["second"];
  state.report = { ...empty, available: true };
}

it("shows buffered logs without manual start and revokes without clearing on scope change", async () => {
  reset();
  state.report = buffered;
  await using screen = await render(<Panel />);
  expect(screen.container.textContent).toContain("phase:connected");
  await userEvent.click(button("Review and upload…"));
  state.ids = ["first"];
  await screen.rerender(<Panel key={state.ids.join()} />);
  expect(api.revoke).toHaveBeenCalledWith("second");
  expect(api.clear).not.toHaveBeenCalled();
  expect(api.upload).not.toHaveBeenCalled();
  await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
});

it("uploads exactly the confirmed snapshot while live events continue", async () => {
  reset();
  state.report = buffered;
  await using screen = await render(<Panel />);
  await userEvent.click(button("Review and upload…"));
  const dialog = page.getByRole("dialog");
  expect(dialog.element().textContent).toContain("Test host (second)");
  state.report = {
    ...buffered,
    entries: [
      ...buffered.entries,
      { v: 1, at: 1_700_000_000_025, event: "later", route: "ws" },
    ],
  };
  await act(() => api.emit());
  expect(screen.container.textContent).toContain("later");
  expect(dialog.element().textContent).not.toContain("later");
  expect(api.upload).not.toHaveBeenCalled();
  await userEvent.click(button("Upload once"));
  expect(api.upload).toHaveBeenCalledTimes(1);
  expect(api.upload.mock.calls[0]?.[1]).toBe(buffered);
  expect(api.allowOnce).not.toHaveBeenCalled();
});

it("requires a second action to allow a pull and supports immediate revocation", async () => {
  reset();
  state.report = buffered;
  await using _screen = await render(<Panel />);
  const toggle = page.getByRole("switch");
  await expect.element(toggle).not.toBeChecked();
  await userEvent.click(toggle);
  await userEvent.click(button("Cancel"));
  expect(api.allowOnce).not.toHaveBeenCalled();
  await userEvent.click(toggle);
  await userEvent.click(button("Allow once"));
  expect(api.allowOnce).toHaveBeenCalledWith("second");
  state.report = { ...buffered, expiresAt: 1900000900000, remote: true };
  await act(() => api.emit());
  await userEvent.click(toggle);
  expect(api.revoke).toHaveBeenCalledWith("second");
  expect(api.upload).not.toHaveBeenCalled();
});

it("keeps local rolling log viewable when disconnected while disabling upload and pull", async () => {
  reset();
  state.report = { ...buffered, available: false };
  await using screen = await render(<Panel />);
  expect(screen.container.textContent).toContain("Disconnected — showing local rolling log.");
  expect(screen.container.textContent).toContain("phase:connected");
  await expect.element(button("Review and upload…")).toBeDisabled();
  await expect.element(page.getByRole("switch")).toBeDisabled();
  await expect.element(button("Copy local log")).toBeEnabled();
});

it("reports outcomes, disables concurrent uploads, and clears local log explicitly", async () => {
  reset();
  state.report = { ...buffered, remote: true };
  await using screen = await render(<Panel />);
  await expect.element(button("Review and upload…")).toBeDisabled();
  for (const [result, message] of [
    ["pulled", "Server retrieved"],
    ["uploaded", "Report uploaded"],
    ["failed", "transfer failed"],
    ["expired", "Pull access expired"],
  ] as const) {
    state.report = { ...buffered, result };
    await act(() => api.emit());
    expect(screen.container.textContent).toContain(message);
  }
  await userEvent.click(button("Clear local log"));
  expect(api.clear).toHaveBeenCalledWith("second");
});
