import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vite-plus/test";

const mocks = vi.hoisted(() => ({
  clipboard: vi.fn(),
  alert: vi.fn(),
  props: {} as Record<string, unknown>,
  rowProps: {} as Record<string, unknown>,
}));
vi.mock("react-native", () => ({ Platform: { OS: "android" }, View: "div" }));
vi.mock("uniwind", () => ({ useResolveClassNames: () => ({ backgroundColor: "#eee" }) }));
vi.mock("./AppSymbol", () => ({ SymbolView: () => null }));
vi.mock("./RadioIndicator", () => ({ RadioIndicator: () => null }));
vi.mock("./ListRowLayout", () => ({ ListRowLayout: () => null }));
vi.mock("./RowPressable", () => ({
  RowPressable: (props: { children?: ReactNode }) => {
    mocks.rowProps = props;
    return <div>{props.children}</div>;
  },
}));
vi.mock("expo-clipboard", () => ({ setStringAsync: mocks.clipboard }));
vi.mock("expo-haptics", () => ({
  impactAsync: vi.fn().mockResolvedValue(undefined),
  ImpactFeedbackStyle: { Light: "light" },
}));
vi.mock("./Dialog", () => ({ alert: mocks.alert }));
vi.mock("./AppText", () => ({
  AppText: (props: { children?: ReactNode }) => {
    mocks.props = props;
    return <span>{props.children}</span>;
  },
}));

import { ErrorText, type ErrorTextProps } from "./ErrorText";
import { ListRow } from "./ListRow";
import { presentErrorAlert } from "./errorCopy";

function setup(props: ErrorTextProps) {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  mocks.clipboard.mockReset();
  mocks.alert.mockReset();
  const container = document.createElement("div");
  const root = createRoot(container);
  act(() => root.render(<ErrorText {...props} />));
  return {
    container,
    rerender: (props: ErrorTextProps) => act(() => root.render(<ErrorText {...props} />)),
    [Symbol.dispose]: () => act(() => root.unmount()),
  };
}

it("copies a repository row's visible error without invoking its navigation and preserves normal row presses", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  mocks.clipboard.mockReset().mockResolvedValue(true);
  mocks.alert.mockReset();
  const root = createRoot(document.createElement("div"));
  using _root = { [Symbol.dispose]: () => act(() => root.unmount()) };
  const navigate = vi.fn();
  act(() =>
    root.render(
      <ListRow
        label="Local repository"
        description={"Status failed\nvisible detail"}
        descriptionError
        onPress={navigate}
      />,
    ),
  );
  expect(mocks.rowProps.onPress).toBe(navigate);
  expect(mocks.rowProps.accessibilityActions).toContainEqual({ name: "copy", label: "Copy error" });
  await act(async () => {
    (mocks.rowProps.onLongPress as () => void)();
    await vi.dynamicImportSettled();
  });
  expect(mocks.clipboard).toHaveBeenLastCalledWith("Status failed\nvisible detail");
  expect(navigate).not.toHaveBeenCalled();
  (mocks.rowProps.onPress as () => void)();
  expect(navigate).toHaveBeenCalledOnce();
  act(() =>
    root.render(<ListRow label="Local repository" description="main · Clean" onPress={navigate} />),
  );
  expect(mocks.rowProps.onLongPress).toBeUndefined();
  expect(mocks.rowProps.accessibilityActions).toBeUndefined();
});

it("copies the current complete multiline error behind a line limit, on hold and via accessibility", async () => {
  const error = "Tailcat could not connect\nsecond line\n" + "details ".repeat(200);
  const retry = vi.fn();
  using screen = setup({
    children: error,
    numberOfLines: 1,
    onPress: retry,
    className: "text-danger-foreground",
  });
  mocks.clipboard.mockResolvedValue(true);
  expect(screen.container.textContent).toBe(error);
  expect(mocks.props).toMatchObject({
    numberOfLines: 1,
    className: "text-danger-foreground",
    onPress: retry,
    accessibilityLabel: error,
    accessibilityHint: "Long press to copy error.",
  });
  expect(mocks.props.accessibilityActions).toContainEqual({ name: "copy", label: "Copy error" });
  const stopPropagation = vi.fn();
  await act(async () => {
    (mocks.props.onLongPress as (event: unknown) => void)({ stopPropagation });
    await vi.dynamicImportSettled();
  });
  expect(stopPropagation).toHaveBeenCalledOnce();
  expect(mocks.clipboard).toHaveBeenLastCalledWith(error);
  expect(retry).not.toHaveBeenCalled();
  expect(mocks.alert).toHaveBeenLastCalledWith("Error copied", undefined);

  screen.rerender({ children: "new error\nlatest detail", numberOfLines: 1 });
  await act(async () => {
    (mocks.props.onAccessibilityAction as (event: unknown) => void)({
      nativeEvent: { actionName: "copy" },
    });
    await vi.dynamicImportSettled();
  });
  expect(mocks.clipboard).toHaveBeenLastCalledWith("new error\nlatest detail");
});

it("reports failed clipboard writes without losing the error or rejecting the event handler", async () => {
  using screen = setup({ children: "Visible error" });
  using _log = vi.spyOn(console, "error").mockImplementation(() => {});
  for (const result of [() => Promise.resolve(false), () => Promise.reject(new Error("denied"))]) {
    mocks.clipboard.mockImplementationOnce(result);
    await act(async () => {
      (mocks.props.onLongPress as (event: unknown) => void)({ stopPropagation: vi.fn() });
      await vi.dynamicImportSettled();
    });
    expect(screen.container.textContent).toBe("Visible error");
    expect(mocks.alert).toHaveBeenLastCalledWith("Could not copy error", "Try again.");
  }
});

it("keeps non-error states and their accessibility actions unchanged", () => {
  const accessibilityActions = [{ name: "activate", label: "Retry" }];
  using _screen = setup({ children: "Connecting…", enabled: false, accessibilityActions });
  expect(mocks.props.accessibilityActions).toEqual(accessibilityActions);
  expect(mocks.props.onLongPress).toBeUndefined();
  expect(mocks.props.accessibilityHint).toBeUndefined();
  expect(mocks.clipboard).not.toHaveBeenCalled();
});

it("adds a copy action for exactly the displayed error alert while retaining retry/cancel actions", async () => {
  using _screen = setup({ children: "unused" });
  mocks.clipboard.mockResolvedValue(true);
  const retry = { text: "Retry", onPress: vi.fn() };
  const cancel = { text: "Cancel", style: "cancel" as const };
  const options = { cancelable: true };
  presentErrorAlert(mocks.alert, "Could not import", "line 1\nline 2", [cancel, retry], options);
  const [title, message, buttons, passedOptions] = mocks.alert.mock.calls[0]!;
  expect([title, message, passedOptions]).toEqual(["Could not import", "line 1\nline 2", options]);
  expect(buttons.slice(1)).toEqual([cancel, retry]);
  expect(buttons[0].text).toBe("Copy error");
  await act(async () => buttons[0].onPress());
  expect(mocks.clipboard).toHaveBeenCalledWith("Could not import\n\nline 1\nline 2");
  expect(retry.onPress).not.toHaveBeenCalled();
});

it("keeps the source thread on a delayed long press and leaves visible text unchanged", async () => {
  using screen = setup({ children: "Failed", threadId: "first" });
  mocks.clipboard.mockResolvedValue(true);
  expect(screen.container.textContent).toBe("Failed");
  expect(mocks.props.accessibilityLabel).toBe("Failed");
  const hold = mocks.props.onLongPress as (event: unknown) => void;
  screen.rerender({ children: "Failed", threadId: "second" });
  await act(async () => {
    hold({ stopPropagation: vi.fn() });
    await vi.dynamicImportSettled();
  });
  expect(mocks.clipboard).toHaveBeenLastCalledWith("Failed\nthreadId: first");
});

it("copies the settle alert's own thread after another alert opens", async () => {
  using _screen = setup({ children: "unused" });
  mocks.clipboard.mockResolvedValue(true);
  const reason = "Thread has a queued user message. Send or remove it before settling.";
  presentErrorAlert(
    mocks.alert,
    "Could not settle thread",
    reason,
    undefined,
    undefined,
    "list-item",
  );
  const [title, message, buttons] = mocks.alert.mock.calls[0]!;
  expect([title, message]).toEqual(["Could not settle thread", reason]);
  presentErrorAlert(mocks.alert, "Other", reason, undefined, undefined, "other");
  await act(async () => buttons[0].onPress());
  expect(mocks.clipboard).toHaveBeenCalledWith(
    `Could not settle thread\n\n${reason}\nthreadId: list-item`,
  );
});
