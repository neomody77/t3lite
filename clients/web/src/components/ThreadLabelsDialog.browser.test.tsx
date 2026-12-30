import "~/index.css";
import { AuthSettingsWriteScope, EnvironmentId, ThreadId } from "@t3tools/contracts";
import * as Cause from "effect/Cause";
import type { ComponentProps } from "react";
import { expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";

const state = vi.hoisted(() => ({
  allowed: true,
  canWriteSettings: true,
  settings: { hideTaggedThreads: true, hiddenThreadTags: ["Missing saved label"] },
  saveSettings: vi.fn(),
  renameLabel: vi.fn(),
  shell: { source: { tags: ["Existing"] as string[] } },
  listeners: new Set<() => void>(),
  save: vi.fn(),
}));
vi.mock(import("../state/entities"), async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    useThreadShell: (() =>
      useSyncExternalStore(
        (listener) => {
          state.listeners.add(listener);
          return () => {
            state.listeners.delete(listener);
          };
        },
        () => state.shell,
      )) as never,
    useThreadShells: (() => [
      { environmentId: "remote", source: { tags: ["Existing", "待验收"] } },
      { environmentId: "other", source: { tags: ["Other environment"] } },
    ]) as never,
  };
});
vi.mock(import("../state/session"), () => ({
  useEnvironmentScope: (_environmentId, scope) =>
    scope === AuthSettingsWriteScope ? state.canWriteSettings : state.allowed,
  readEnvironmentScope: (_environmentId, scope) =>
    scope === AuthSettingsWriteScope ? state.canWriteSettings : state.allowed,
}));
vi.mock("@effect/atom-react", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    useAtomValue: () =>
      useSyncExternalStore(
        (listener) => {
          state.listeners.add(listener);
          return () => {
            state.listeners.delete(listener);
          };
        },
        () => state.settings,
      ),
  };
});
vi.mock(
  import("../state/environments"),
  () =>
    ({
      useEnvironmentIdentities: () => [{ environmentId: "remote", label: "Remote workspace" }],
    }) as never,
);
vi.mock(
  import("../state/server"),
  () =>
    ({
      serverEnvironment: {
        settingsValueAtom: () => "settings",
        updateSettings: "settings-command",
        renameThreadLabel: "rename-label-command",
      },
    }) as never,
);
vi.mock(
  import("../rpc/atomRegistry"),
  () => ({ appAtomRegistry: { get: () => state.settings } }) as never,
);
vi.mock(import("../state/threads"), () => ({ threadEnvironment: { setTag: {} } }) as never);
vi.mock(import("../state/use-atom-command"), () => ({
  useAtomCommand: (command) =>
    (command as unknown) === "settings-command"
      ? state.saveSettings
      : (command as unknown) === "rename-label-command"
        ? state.renameLabel
        : state.save,
}));

vi.mock(
  import("./sidebar/SidebarThreadHeader"),
  () =>
    ({
      SidebarHeaderIconButton: ({
        label,
        ...props
      }: { label: string } & ComponentProps<"button">) => <button aria-label={label} {...props} />,
    }) as never,
);

import { act, render } from "../../test/render";
import {
  openThreadLabelFilters,
  openThreadLabelsDialog,
  ThreadLabelsDialogHost,
} from "./ThreadLabelsDialog";
import { SidebarLabelFilters } from "./sidebar/SidebarLabelFilters";

const threadRef = {
  environmentId: EnvironmentId.make("remote"),
  threadId: ThreadId.make("same-id"),
};
function setup() {
  state.allowed = true;
  state.canWriteSettings = true;
  state.settings = { hideTaggedThreads: true, hiddenThreadTags: ["Missing saved label"] };
  state.saveSettings.mockReset().mockImplementation(async ({ input }) => {
    state.settings = { ...state.settings, ...input.patch };
    for (const listener of state.listeners) listener();
    return { _tag: "Success", value: state.settings };
  });
  state.renameLabel.mockReset().mockImplementation(async ({ input }) => {
    state.settings = {
      ...state.settings,
      hiddenThreadTags: state.settings.hiddenThreadTags.map((tag) =>
        tag === input.oldTag ? input.newTag : tag,
      ),
    };
    state.shell = {
      source: {
        tags: state.shell.source.tags.map((tag) => (tag === input.oldTag ? input.newTag : tag)),
      },
    };
    for (const listener of state.listeners) listener();
    return {
      _tag: "Success",
      value: {
        oldTag: input.oldTag,
        newTag: input.newTag,
        renamedThreadCount: 1,
        settings: state.settings,
      },
    };
  });
  state.shell = { source: { tags: ["Existing"] } };
  state.save.mockReset().mockResolvedValue({ _tag: "Success", value: { sequence: 1 } });
  openThreadLabelsDialog(threadRef);
}

it("adds and removes one label in the target environment while preserving concurrent labels", async () => {
  setup();
  await using _screen = await render(<ThreadLabelsDialogHost />);
  await expect
    .element(page.getByRole("checkbox", { name: "Other environment" }))
    .not.toBeInTheDocument();
  await expect
    .element(page.getByRole("heading", { name: "Sidebar folders" }))
    .not.toBeInTheDocument();
  await page.getByRole("checkbox", { name: "待验收" }).click();
  expect(state.save).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { threadId: "same-id", tag: "待验收", tagged: true },
  });
  await act(() => {
    state.shell = { source: { tags: ["Existing", "待验收", "Concurrent"] } };
    for (const listener of state.listeners) listener();
  });
  await expect.element(page.getByRole("checkbox", { name: "Concurrent" })).toBeChecked();
  await page.getByRole("checkbox", { name: "Existing", exact: true }).click();
  expect(state.save).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { threadId: "same-id", tag: "Existing", tagged: false },
  });
  await page.getByRole("button", { name: "Done", exact: true }).click();
});

it("keeps input and the dialog on failure, shows pending work, and rejects revoked permission", async () => {
  setup();
  await using screen = await render(<ThreadLabelsDialogHost />);
  let complete: ((value: unknown) => void) | undefined;
  state.save.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        complete = resolve;
      }),
  );
  await page.getByRole("textbox", { name: "New label" }).fill("  Ready  ");
  await page.getByRole("button", { name: "Add", exact: true }).click();
  await expect.element(page.getByRole("status")).toHaveTextContent("Saving label…");
  await expect.element(page.getByRole("button", { name: "Done", exact: true })).toBeDisabled();
  await act(() => complete?.({ _tag: "Failure", cause: Cause.fail(new Error("Offline")) }));
  await expect.element(page.getByRole("alert")).toHaveTextContent("Offline");
  await expect.element(page.getByRole("textbox", { name: "New label" })).toHaveValue("  Ready  ");
  expect(state.save).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { threadId: "same-id", tag: "Ready", tagged: true },
  });

  state.allowed = false;
  // The retained handler must check current permission even before the next render.
  await page.getByRole("checkbox", { name: "Existing", exact: true }).click();
  expect(state.save).toHaveBeenCalledOnce();
  await screen.rerender(<ThreadLabelsDialogHost />);
  await expect
    .element(page.getByRole("checkbox", { name: "Existing", exact: true }))
    .toBeDisabled();
  await page.getByRole("button", { name: "Done", exact: true }).click();
});

it("opens environment filters without a visible thread and restores saved exclusions after disabling", async () => {
  setup();
  state.allowed = false;
  openThreadLabelFilters(EnvironmentId.make("remote"));
  await using screen = await render(
    <>
      <SidebarLabelFilters
        environments={[
          { environmentId: EnvironmentId.make("primary"), label: "Primary workspace" },
          { environmentId: EnvironmentId.make("remote"), label: "Remote workspace" },
        ]}
      />
      <ThreadLabelsDialogHost />
    </>,
  );
  await expect
    .element(
      page.getByText(
        "Hidden-label filters are shared by all clients connected to Remote workspace.",
      ),
    )
    .toBeVisible();
  await expect.element(page.getByRole("textbox", { name: "New label" })).not.toBeInTheDocument();
  await expect
    .element(page.getByRole("checkbox", { name: "Exclude Missing saved label", exact: true }))
    .toBeChecked();
  await page.getByRole("checkbox", { name: "Exclude Existing", exact: true }).click();
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { patch: { hiddenThreadTags: ["Missing saved label", "Existing"] } },
  });
  await page.getByRole("checkbox", { name: "Enable label exclusions" }).click();
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { patch: { hideTaggedThreads: false } },
  });
  await expect
    .element(page.getByRole("checkbox", { name: "Exclude Existing", exact: true }))
    .toBeChecked();
  await page.getByRole("button", { name: "Done", exact: true }).click();
  await page.getByRole("button", { name: "Labels…", exact: true }).click();
  await page.getByRole("menuitem", { name: "Remote workspace", exact: true }).click();
  await expect
    .element(page.getByRole("checkbox", { name: "Enable label exclusions" }))
    .not.toBeChecked();
  await expect
    .element(page.getByRole("checkbox", { name: "Exclude Missing saved label", exact: true }))
    .toBeChecked();
  await page.getByRole("checkbox", { name: "Enable label exclusions" }).click();
  await page.getByRole("checkbox", { name: "Exclude Missing saved label", exact: true }).click();
  expect(state.saveSettings).toHaveBeenLastCalledWith({
    environmentId: "remote",
    input: { patch: { hiddenThreadTags: ["Existing"] } },
  });
  await page.getByRole("button", { name: "Clear exclusions" }).click();
  expect(state.settings.hiddenThreadTags).toEqual([]);
  expect(state.save).not.toHaveBeenCalled();
  await screen.rerender(<ThreadLabelsDialogHost />);
  await page.getByRole("button", { name: "Done", exact: true }).click();
});

it("gates settings writes separately, blocks pending duplicates, and preserves filters on failure", async () => {
  setup();
  await using screen = await render(<ThreadLabelsDialogHost />);
  let complete: ((value: unknown) => void) | undefined;
  state.saveSettings.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        complete = resolve;
      }),
  );
  await page.getByRole("button", { name: "Manage folders & filters" }).click();
  await page.getByRole("checkbox", { name: "Exclude Existing", exact: true }).click();
  await expect.element(page.getByRole("status")).toHaveTextContent("Saving label filters…");
  await expect
    .element(page.getByRole("checkbox", { name: "Exclude Existing", exact: true }))
    .toBeDisabled();
  await expect.element(page.getByRole("checkbox", { name: "Existing", exact: true })).toBeEnabled();
  await expect.element(page.getByRole("button", { name: "Done", exact: true })).toBeDisabled();
  await act(() =>
    complete?.({ _tag: "Failure", cause: Cause.fail(new Error("Settings rejected")) }),
  );
  await expect.element(page.getByRole("alert")).toHaveTextContent("Settings rejected");
  await expect
    .element(page.getByRole("checkbox", { name: "Exclude Missing saved label", exact: true }))
    .toBeChecked();
  state.canWriteSettings = false;
  await page.getByRole("checkbox", { name: "Exclude Existing", exact: true }).click();
  expect(state.saveSettings).toHaveBeenCalledOnce();
  await screen.rerender(<ThreadLabelsDialogHost />);
  await expect
    .element(page.getByRole("checkbox", { name: "Exclude Existing", exact: true }))
    .toBeDisabled();
  await page.getByRole("checkbox", { name: "Existing", exact: true }).click();
  expect(state.save).toHaveBeenCalledOnce();
  await page.getByRole("button", { name: "Done", exact: true }).click();
});

it("renames a label inline through server.renameThreadLabel", async () => {
  setup();
  await using screen = await render(<ThreadLabelsDialogHost />);
  await page.getByRole("button", { name: "Manage folders & filters" }).click();
  await page.getByRole("button", { name: "Rename Existing", exact: true }).click();
  const input = page.getByRole("textbox", { name: "Rename Existing", exact: true });
  await input.fill("Renamed");
  await page.getByRole("button", { name: "Save label name", exact: true }).click();
  expect(state.renameLabel).toHaveBeenCalledWith({
    environmentId: "remote",
    input: { oldTag: "Existing", newTag: "Renamed" },
  });
  await page.getByRole("button", { name: "Done", exact: true }).click();
});
