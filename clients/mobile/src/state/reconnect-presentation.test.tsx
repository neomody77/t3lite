import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { useReconnectPresentation, useReconnectValue } from "./reconnect-presentation";

const app = vi.hoisted(() => ({ active: true }));
vi.mock("../lib/appState", () => ({ useAppActive: () => app.active }));
let container: HTMLDivElement;
let root: Root;
function Screen({
  id,
  ready,
  denied,
  value,
}: {
  id: string;
  ready: boolean;
  denied: boolean;
  value: string | null;
}) {
  const { visible, paused, showNotice } = useReconnectPresentation(id, ready, denied);
  const label = useReconnectValue(id, value, paused);
  return (
    <>
      {showNotice ? <span>retry</span> : null}
      {visible && label ? <input aria-label={label} disabled={paused} /> : null}
    </>
  );
}
function render(
  ready: boolean,
  id = "a",
  denied = false,
  value: string | null = ready ? "flow" : null,
) {
  act(() => root.render(<Screen id={id} ready={ready} denied={denied} value={value} />));
}
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  app.active = true;
  container = document.createElement("div");
  root = createRoot(container);
  render(true);
});
afterEach(() => {
  act(() => root.unmount());
  vi.useRealTimers();
  vi.unstubAllGlobals();
});
it("keeps the mounted input, counting only foreground time before a notice", () => {
  const input = container.querySelector("input")!;
  input.value = "fixture";
  app.active = false;
  render(false);
  act(() => vi.advanceTimersByTime(30000));
  app.active = true;
  render(false);
  act(() => vi.advanceTimersByTime(600));
  expect(container.textContent).toBe("");
  expect(input.disabled).toBe(true);
  render(true);
  expect(container.querySelector("input")).toBe(input);
  expect(input.value).toBe("fixture");
  expect(input.disabled).toBe(false);
  render(false);
  act(() => vi.advanceTimersByTime(1600));
  expect(container.textContent).toBe("retry");
  expect(container.querySelector("input")).toBe(input);
  render(true);
  expect(container.textContent).toBe("");
});
it("forgets a prior grant immediately on denial or environment switch", () => {
  render(false, "a", true);
  expect(container.querySelector("input")).toBeNull();
  render(false);
  expect(container.querySelector("input")).toBeNull();
  render(true);
  render(false, "b");
  expect(container.querySelector("input")).toBeNull();
  render(true, "b", false, "new");
  expect(container.querySelector("input")?.getAttribute("aria-label")).toBe("new");
});
