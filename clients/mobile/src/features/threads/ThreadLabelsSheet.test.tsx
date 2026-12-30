import type { EnvironmentThreadShell } from "@t3tools/client-runtime/state/shell";
import { AuthSettingsWriteScope, EnvironmentId, ThreadId } from "@t3tools/contracts";
import * as Cause from "effect/Cause";
import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vite-plus/test";

import { makeRawThreadShell, makeThreadShellFixture } from "../../test-fixtures";

const state = vi.hoisted(() => ({
  threads: [] as EnvironmentThreadShell[],
  canOperate: true,
  canWriteSettings: true,
  target: { environmentId: "primary", id: "thread" } as {
    environmentId: string;
    id?: string;
    renameTag?: string;
  },
  settings: {
    hideTaggedThreads: true,
    hiddenThreadTags: ["Missing saved label"],
    folderThreadTags: [] as string[],
  },
  saveSettings: vi.fn(),
  renameLabel: vi.fn(),
  savePreferences: vi.fn(),
  command: vi.fn(),
}));
vi.mock("react-native", () => ({ View: ({ children }: { children?: ReactNode }) => children }));
vi.mock("react-native-safe-area-context", () => ({ useSafeAreaInsets: () => ({ bottom: 0 }) }));
vi.mock("@effect/atom-react", () => ({
  useAtomValue: (atom: string) =>
    atom === "target" ? { ...state.target } : atom === "settings" ? state.settings : state.threads,
}));
vi.mock("../../state/threads", () => ({
  environmentThreadShells: { threadShellsAtom: "threads" },
  threadEnvironment: { setTag: "set-tag" },
}));
vi.mock("../../state/session", () => ({
  useEnvironmentScope: (_environmentId: string, scope: string) =>
    scope === AuthSettingsWriteScope ? state.canWriteSettings : state.canOperate,
  readEnvironmentScope: (_environmentId: string, scope: string) =>
    scope === AuthSettingsWriteScope ? state.canWriteSettings : state.canOperate,
}));
vi.mock("../../state/thread-labels", () => ({ threadLabelsTargetAtom: "target" }));
vi.mock("../../state/atom-registry", () => ({
  appAtomRegistry: { set: () => {}, get: () => state.settings },
}));
vi.mock("../../state/server", () => ({
  serverEnvironment: {
    settingsValueAtom: () => "settings",
    updateSettings: "settings-command",
    renameThreadLabel: "rename-label-command",
  },
}));
vi.mock("../../state/preferences", () => ({
  saveMobilePreferences: "save-preferences-command",
}));
vi.mock("../../state/workspace", () => ({
  useWorkspaceEnvironments: () => [
    { environmentId: "remote", environmentLabel: "Remote workspace" },
  ],
}));
vi.mock("../../state/use-atom-command", () => ({
  useAtomCommand: (command: string) =>
    command === "settings-command"
      ? state.saveSettings
      : command === "rename-label-command"
        ? state.renameLabel
        : command === "save-preferences-command"
          ? state.savePreferences
          : state.command,
}));
vi.mock("../../components/ui/AppText", () => ({
  AppText: ({ children }: { children?: ReactNode }) => <span>{children}</span>,
}));
vi.mock("../../components/ui/Sheet", () => ({
  Sheet: ({ children }: { children?: ReactNode }) => children,
}));
vi.mock("../../native/NativeScrollViewMarker", () => ({
  NativeScrollView: ({ children }: { children?: ReactNode }) => children,
}));
vi.mock("../../components/ui/FormSection", () => ({
  FormField: ({
    value,
    onChangeText,
    editable,
  }: {
    value: string;
    onChangeText: (value: string) => void;
    editable: boolean;
  }) => (
    <input
      value={value}
      disabled={!editable}
      onChange={(event) => onChangeText(event.target.value)}
    />
  ),
}));
vi.mock("../../components/ui/Button", () => ({
  Button: ({
    label,
    disabled,
    onPress,
  }: {
    label: string;
    disabled?: boolean;
    onPress: () => void;
  }) => (
    <button disabled={disabled} onClick={onPress}>
      {label}
    </button>
  ),
}));
vi.mock("../../components/ui/ListToggleRow", () => ({
  ListToggleRow: ({
    label,
    value,
    disabled,
    onValueChange,
  }: {
    label: string;
    value: boolean;
    disabled: boolean;
    onValueChange: (value: boolean) => void;
  }) => (
    <button
      role="switch"
      aria-checked={value}
      disabled={disabled}
      onClick={() => onValueChange(!value)}
    >
      {label}
    </button>
  ),
}));

import { ThreadLabelsHost } from "./ThreadLabelsSheet";

function thread(id: string, tags: string[], environmentId = "primary") {
  return makeThreadShellFixture({
    id: ThreadId.make(id),
    environmentId: EnvironmentId.make(environmentId),
    source: makeRawThreadShell({ tags }),
  });
}

function setup() {
  state.threads = [
    thread("thread", ["current"]),
    thread("nearby", ["suggestion"]),
    thread("foreign", ["foreign"], "other"),
  ];
  state.canOperate = true;
  state.canWriteSettings = true;
  state.target = { environmentId: "primary", id: "thread" };
  state.settings = {
    hideTaggedThreads: true,
    hiddenThreadTags: ["Missing saved label"],
    folderThreadTags: [],
  };
  state.saveSettings.mockReset().mockImplementation(async ({ input }) => {
    state.settings = { ...state.settings, ...input.patch };
    return { _tag: "Success", value: state.settings };
  });
  state.command.mockReset().mockResolvedValue({ _tag: "Success" });
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  const root = createRoot(container);
  const render = () => act(() => root.render(<ThreadLabelsHost />));
  const button = (label: string) => {
    const result = [...container.querySelectorAll("button")].find(
      (item) => item.textContent === label,
    );
    if (!result) throw new Error(`Missing button: ${label}`);
    return result;
  };
  return {
    container,
    render,
    button,
    setInput: (value: string) =>
      act(() => {
        const input = container.querySelector("input")!;
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(
          input,
          value,
        );
        input.dispatchEvent(new Event("input", { bubbles: true }));
      }),
    [Symbol.dispose]: () => {
      act(() => root.unmount());
      vi.unstubAllGlobals();
    },
  };
}

it("uses live source labels and environment suggestions, removes one atomically, and undoes only that label", async () => {
  using screen = setup();
  await screen.render();
  expect(screen.button("current").getAttribute("aria-checked")).toBe("true");
  expect(screen.button("suggestion").getAttribute("aria-checked")).toBe("false");
  expect(screen.container.textContent).not.toContain("foreign");
  expect(screen.container.textContent).not.toContain("Sidebar folders");
  screen.setInput("x".repeat(65));
  expect(screen.button("Add label").disabled).toBe(true);
  screen.setInput("  Release Ready  ");
  await act(() => screen.button("Add label").click());
  expect(state.command).toHaveBeenLastCalledWith({
    environmentId: "primary",
    input: { threadId: "thread", tag: "Release Ready", tagged: true },
  });
  expect(screen.container.querySelector("input")!.value).toBe("");

  state.threads = [thread("thread", ["current", "remote change"]), ...state.threads.slice(1)];
  await screen.render();
  expect(screen.button("remote change").getAttribute("aria-checked")).toBe("true");
  await act(() => screen.button("current").click());
  expect(state.command).toHaveBeenLastCalledWith({
    environmentId: "primary",
    input: { threadId: "thread", tag: "current", tagged: false },
  });
  state.threads = [thread("thread", ["remote change"]), ...state.threads.slice(1)];
  await screen.render();
  await act(() => screen.button("Undo").click());
  expect(state.command).toHaveBeenLastCalledWith({
    environmentId: "primary",
    input: { threadId: "thread", tag: "current", tagged: true },
  });
});

it("blocks duplicate pending writes, reports errors for retry, and honors revoked permission", async () => {
  using screen = setup();
  let finish!: (value: unknown) => void;
  state.command.mockReturnValueOnce(
    new Promise((resolve) => {
      finish = resolve;
    }),
  );
  await screen.render();
  act(() => screen.button("suggestion").click());
  expect(screen.button("suggestion").disabled).toBe(true);
  act(() => screen.button("suggestion").click());
  expect(state.command).toHaveBeenCalledTimes(1);
  await act(() =>
    finish({ _tag: "Failure", cause: Cause.fail(new Error("Server rejected label")) }),
  );
  expect(screen.container.textContent).toContain("Server rejected label");
  expect(screen.button("suggestion").disabled).toBe(false);
  await act(() => screen.button("suggestion").click());
  expect(state.command).toHaveBeenCalledTimes(2);

  state.canOperate = false;
  await act(() => screen.button("current").click());
  expect(state.command).toHaveBeenCalledTimes(2);
  await screen.render();
  expect(screen.button("current").disabled).toBe(true);
  act(() => screen.button("current").click());
  expect(state.command).toHaveBeenCalledTimes(2);
});

it("restores saved exclusions without a visible thread and independently gates environment settings writes", async () => {
  using screen = setup();
  state.target = { environmentId: "remote" };
  state.canOperate = false;
  await screen.render();
  expect(screen.container.textContent).toContain("connected to Remote workspace");
  expect(screen.container.querySelector("input")).toBeNull();
  expect(screen.button("Exclude Missing saved label").getAttribute("aria-checked")).toBe("true");
  await act(() => screen.button("Enable label exclusions").click());
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { patch: { hideTaggedThreads: false } },
  });
  expect(state.settings.hiddenThreadTags).toEqual(["Missing saved label"]);
  await screen.render();
  expect(screen.button("Exclude Missing saved label").getAttribute("aria-checked")).toBe("true");
  await act(() => screen.button("Enable label exclusions").click());
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { patch: { hideTaggedThreads: true } },
  });
  await screen.render();
  let finish!: (value: unknown) => void;
  state.saveSettings.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        finish = resolve;
      }),
  );
  act(() => screen.button("Clear exclusions").click());
  expect(screen.button("Clear exclusions").disabled).toBe(true);
  act(() => screen.button("Clear exclusions").click());
  expect(state.saveSettings).toHaveBeenCalledTimes(3);
  await act(() => finish({ _tag: "Failure", cause: Cause.fail(new Error("Settings rejected")) }));
  expect(screen.container.textContent).toContain("Settings rejected");
  expect(screen.button("Exclude Missing saved label").getAttribute("aria-checked")).toBe("true");
  state.canWriteSettings = false;
  await act(() => screen.button("Clear exclusions").click());
  expect(state.saveSettings).toHaveBeenCalledTimes(3);
  await screen.render();
  expect(screen.button("Clear exclusions").disabled).toBe(true);
  state.canWriteSettings = true;
  await screen.render();
  await act(() => screen.button("Exclude Missing saved label").click());
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { patch: { hiddenThreadTags: [] } },
  });
  expect(state.command).not.toHaveBeenCalled();
});

it("folds newly created labels into sidebar folders by default and lets users toggle or clear folders", async () => {
  using screen = setup();
  await screen.render();
  screen.setInput("Later");
  await act(() => screen.button("Add label").click());
  expect(state.command).toHaveBeenLastCalledWith({
    environmentId: "primary",
    input: { threadId: "thread", tag: "Later", tagged: true },
  });
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "primary",
    input: { patch: { folderThreadTags: ["Later"] } },
  });
  await screen.render();
  await act(() => screen.button("Manage folders & filters").click());
  expect(screen.button("Fold Later").getAttribute("aria-checked")).toBe("true");
  await act(() => screen.button("Fold suggestion").click());
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "primary",
    input: { patch: { folderThreadTags: ["Later", "suggestion"] } },
  });
  await screen.render();
  await act(() => screen.button("Clear folders").click());
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "primary",
    input: { patch: { folderThreadTags: [] } },
  });
});

it("renames a label inline and updates expanded folder preferences", async () => {
  using screen = setup();
  state.settings.folderThreadTags = ["suggestion"];
  state.renameLabel.mockReset().mockResolvedValue({
    _tag: "Success",
    value: {
      oldTag: "suggestion",
      newTag: "Renamed",
      renamedThreadCount: 1,
      settings: { ...state.settings, folderThreadTags: ["Renamed"] },
    },
  });
  state.savePreferences.mockReset().mockResolvedValue({ _tag: "Success", value: undefined });
  state.target = { environmentId: "primary", renameTag: "suggestion" };
  await screen.render();
  screen.setInput("Renamed");
  await act(() => screen.button("Save").click());
  expect(state.renameLabel).toHaveBeenCalledWith({
    environmentId: "primary",
    input: { oldTag: "suggestion", newTag: "Renamed" },
  });
  expect(state.savePreferences).toHaveBeenCalledOnce();
});
