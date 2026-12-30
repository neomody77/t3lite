import { describe, expect, it } from "vite-plus/test";

import {
  popPluginRouteHistory,
  pushPluginRouteHistory,
  resolvePluginBackStep,
  type PluginRouteState,
} from "./pluginRouteHistory";

const r = (path: string, params: Record<string, string> = {}): PluginRouteState => ({
  path,
  params,
});

describe("pluginRouteHistory", () => {
  it("pushes multi-level jumps and pops back step by step to root", () => {
    let stack = pushPluginRouteHistory([], r(""));
    stack = pushPluginRouteHistory(stack, r("Welcome.md"));
    stack = pushPluginRouteHistory(stack, r("boards/system-temperature.md"));
    stack = pushPluginRouteHistory(stack, r("__usage__"));
    expect(stack.map((item) => item.path)).toEqual([
      "",
      "Welcome.md",
      "boards/system-temperature.md",
      "__usage__",
    ]);

    const firstPop = popPluginRouteHistory(stack);
    expect(firstPop?.previous.path).toBe("boards/system-temperature.md");
    const secondPop = popPluginRouteHistory(firstPop!.stack);
    expect(secondPop?.previous.path).toBe("Welcome.md");
    const thirdPop = popPluginRouteHistory(secondPop!.stack);
    expect(thirdPop?.previous.path).toBe("");
    expect(popPluginRouteHistory(thirdPop!.stack)).toBeNull();
  });

  it("replaces top entry when replace is true and collapses consecutive duplicates", () => {
    let stack = pushPluginRouteHistory([r("Welcome.md")], r("boards/a.md"), { replace: true });
    expect(stack.map((item) => item.path)).toEqual(["boards/a.md"]);

    stack = pushPluginRouteHistory(stack, r("boards/a.md", { space: "global" }));
    stack = pushPluginRouteHistory(stack, r("boards/a.md", { space: "global" }));
    expect(stack.map((item) => item.path)).toEqual(["boards/a.md", "boards/a.md"]);
    expect(popPluginRouteHistory(stack)?.previous.params).toEqual({});
  });

  it("caps stack length at maxEntries", () => {
    let stack: PluginRouteState[] = [];
    for (let i = 0; i < 6; i += 1) {
      stack = pushPluginRouteHistory(stack, r(`page-${i}.md`), { maxEntries: 3 });
    }
    expect(stack.map((item) => item.path)).toEqual(["page-3.md", "page-4.md", "page-5.md"]);
  });
});

describe("resolvePluginBackStep", () => {
  it("prioritizes overlay over route stack and webview history", () => {
    expect(
      resolvePluginBackStep({
        hasOverlay: true,
        routeStack: [r(""), r("boards/system-temperature.md")],
        webCanGoBack: true,
      }),
    ).toEqual({ kind: "overlay" });
  });

  it("pops SPA route stack before webview history to avoid flashing about:blank", () => {
    const first = resolvePluginBackStep({
      hasOverlay: false,
      routeStack: [r(""), r("boards/system-temperature.md"), r("__usage__")],
      webCanGoBack: true,
    });
    expect(first).toEqual({
      kind: "route",
      stack: [r(""), r("boards/system-temperature.md")],
      previous: r("boards/system-temperature.md"),
    });

    const second = resolvePluginBackStep({
      hasOverlay: false,
      routeStack: first.kind === "route" ? first.stack : [],
      webCanGoBack: true,
    });
    expect(second).toEqual({
      kind: "route",
      stack: [r("")],
      previous: r(""),
    });
  });

  it("falls back to webview history or exit once at root route", () => {
    expect(
      resolvePluginBackStep({
        hasOverlay: false,
        routeStack: [r("")],
        webCanGoBack: true,
      }),
    ).toEqual({ kind: "webview" });
    expect(
      resolvePluginBackStep({
        hasOverlay: false,
        routeStack: [r("")],
        webCanGoBack: false,
      }),
    ).toEqual({ kind: "exit" });
  });
});
