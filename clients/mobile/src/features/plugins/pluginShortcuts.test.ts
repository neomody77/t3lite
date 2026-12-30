import { EnvironmentId, PluginId, type ServerConfig } from "@t3tools/contracts";
import { describe, expect, it } from "vite-plus/test";

import {
  DEFAULT_PINNED_PLUGIN_SHORTCUTS,
  isPluginShortcutPinned,
  resolveMobilePluginIcon,
  resolvePinnedPluginPages,
  togglePluginShortcut,
} from "./pluginShortcuts";

function makeConfig(
  plugins: ReadonlyArray<{
    id: string;
    enabled: boolean;
    title: string;
    icon?: string;
    order?: number;
  }>,
): ServerConfig {
  return {
    plugins: plugins.map((p) => ({
      id: PluginId.make(p.id),
      name: p.title,
      version: "1.0.0",
      enabled: p.enabled,
      status: p.enabled ? "running" : "disabled",
      hasRuntime: true,
      hasMcp: false,
      sidebarPages: [
        {
          id: p.id,
          title: p.title,
          entry: "ui/index.html",
          ...(p.icon ? { icon: p.icon } : {}),
          ...(p.order === undefined ? {} : { order: p.order }),
        },
      ],
      settingsSchema: [],
      config: {},
    })),
  } as unknown as ServerConfig;
}

describe("pluginShortcuts", () => {
  it("defaults to pinning workspace, crontab, github, and legacy board", () => {
    expect(DEFAULT_PINNED_PLUGIN_SHORTCUTS).toEqual(["wiki", "cron", "github", "board"]);
    expect(isPluginShortcutPinned("board", undefined)).toBe(true);
    expect(isPluginShortcutPinned("wiki", undefined)).toBe(true);
    expect(isPluginShortcutPinned("cron", undefined)).toBe(true);
    expect(isPluginShortcutPinned("github", undefined)).toBe(true);
    expect(isPluginShortcutPinned("other", undefined)).toBe(false);
  });

  it("toggles pinned plugin ids cleanly", () => {
    expect(togglePluginShortcut("other", undefined)).toEqual([
      "wiki",
      "cron",
      "github",
      "board",
      "other",
    ]);
    expect(togglePluginShortcut("board", undefined)).toEqual(["wiki", "cron", "github"]);
    expect(togglePluginShortcut("wiki", ["board", "wiki"])).toEqual(["board"]);
  });

  it("resolves deduplicated enabled pinned pages sorted by order then title", () => {
    const configs = new Map<EnvironmentId, ServerConfig>([
      [
        EnvironmentId.make("env-1"),
        makeConfig([
          { id: "cron", enabled: true, title: "Crontab", icon: "clock", order: 20 },
          { id: "wiki", enabled: true, title: "Wiki", icon: "book-open", order: 10 },
          { id: "board", enabled: false, title: "Boards", icon: "layout-dashboard", order: 15 },
        ]),
      ],
      [
        EnvironmentId.make("env-2"),
        makeConfig([{ id: "wiki", enabled: true, title: "Wiki 2", icon: "book-open", order: 5 }]),
      ],
    ]);

    const pages = resolvePinnedPluginPages(configs, ["cron", "wiki", "board"]);
    expect(pages.map((p) => p.pluginId)).toEqual(["wiki", "cron"]);
    expect(pages[0]?.environmentId).toBe("env-1");
  });

  it("maps plugin icons to supported SF symbols", () => {
    expect(resolveMobilePluginIcon("layout-dashboard")).toBe("square.split.2x1");
    expect(resolveMobilePluginIcon("kanban")).toBe("square.split.2x1");
    expect(resolveMobilePluginIcon("clock")).toBe("clock");
    expect(resolveMobilePluginIcon("chart-bar")).toBe("chart.bar.xaxis");
    expect(resolveMobilePluginIcon("git-pull-request")).toBe("arrow.triangle.pull");
    expect(resolveMobilePluginIcon("git-branch")).toBe("arrow.triangle.branch");
    expect(resolveMobilePluginIcon("unknown")).toBe("doc.text");
  });

  it("exposes all sidebarPages from multi-page plugins such as wiki and dashboard", () => {
    const configs = new Map<EnvironmentId, ServerConfig>([
      [
        EnvironmentId.make("env-1"),
        {
          plugins: [
            {
              id: PluginId.make("wiki"),
              name: "Workspace",
              version: "0.3.0",
              enabled: true,
              status: "running",
              hasRuntime: true,
              hasMcp: false,
              sidebarPages: [
                { id: "wiki", title: "Workspace", icon: "book-open", entry: "ui/index.html", order: 10 },
                { id: "dashboard", title: "Dashboard", icon: "layout-dashboard", entry: "ui/index.html", order: 5 },
              ],
              settingsSchema: [],
              config: {},
            },
          ],
        } as unknown as ServerConfig,
      ],
    ]);

    const pages = resolvePinnedPluginPages(configs, ["wiki"]);
    expect(pages.map((p) => `${p.pluginId}:${p.pageId}`)).toEqual(["wiki:dashboard", "wiki:wiki"]);
  });
});
