import type { EnvironmentId, ServerConfig } from "@t3tools/contracts";

import type { AppSymbolName } from "../../components/ui/AppSymbol";

export const DEFAULT_PINNED_PLUGIN_SHORTCUTS = ["wiki", "cron", "github", "board"] as const;

export interface MobilePluginShortcutPage {
  readonly environmentId: EnvironmentId;
  readonly pluginId: string;
  readonly pageId: string;
  readonly title: string;
  readonly icon?: string | undefined;
  readonly order: number;
}

export function resolveMobilePluginIcon(icon?: string): Extract<AppSymbolName, string> {
  switch (icon?.trim().toLowerCase()) {
    case "chart-bar":
    case "bar-chart":
    case "usage":
      return "chart.bar.xaxis";
    case "clock":
    case "timer":
      return "clock";
    case "layout-dashboard":
    case "dashboard":
    case "board":
    case "kanban":
    case "columns":
      return "square.split.2x1";
    case "git-pull-request":
    case "pull-request":
    case "github":
      return "arrow.triangle.pull";
    case "git-branch":
      return "arrow.triangle.branch";
    case "terminal":
      return "terminal";
    default:
      return "doc.text";
  }
}

export function isPluginShortcutPinned(
  pluginId: string,
  pinned: readonly string[] | undefined,
): boolean {
  const effective = pinned ?? DEFAULT_PINNED_PLUGIN_SHORTCUTS;
  return effective.includes(pluginId);
}

export function togglePluginShortcut(
  pluginId: string,
  pinned: readonly string[] | undefined,
): readonly string[] {
  const current = [...(pinned ?? DEFAULT_PINNED_PLUGIN_SHORTCUTS)];
  if (current.includes(pluginId)) {
    return current.filter((id) => id !== pluginId);
  }
  return [...current, pluginId];
}

export function resolveAllEnabledPluginPages(
  serverConfigs: ReadonlyMap<EnvironmentId, ServerConfig>,
): readonly MobilePluginShortcutPage[] {
  const seen = new Set<string>();
  const pages: MobilePluginShortcutPage[] = [];
  for (const [environmentId, config] of serverConfigs.entries()) {
    for (const plugin of config.plugins ?? []) {
      if (!plugin.enabled) continue;
      for (const page of plugin.sidebarPages) {
        const key = `${plugin.id}:${page.id}`;
        if (seen.has(key)) continue;
        seen.add(key);
        pages.push({
          environmentId,
          pluginId: plugin.id,
          pageId: page.id,
          title: page.title,
          icon: page.icon,
          order: page.order ?? 100,
        });
      }
    }
  }
  return pages.sort((a, b) => a.order - b.order || a.title.localeCompare(b.title));
}

export function resolvePinnedPluginPages(
  serverConfigs: ReadonlyMap<EnvironmentId, ServerConfig>,
  pinned: readonly string[] | undefined,
): readonly MobilePluginShortcutPage[] {
  const effective = new Set(pinned ?? DEFAULT_PINNED_PLUGIN_SHORTCUTS);
  if (effective.size === 0) return [];
  const seen = new Set<string>();
  const pages: MobilePluginShortcutPage[] = [];
  for (const [environmentId, config] of serverConfigs.entries()) {
    for (const plugin of config.plugins ?? []) {
      if (!plugin.enabled) continue;
      for (const page of plugin.sidebarPages) {
        const key = `${plugin.id}:${page.id}`;
        if (!effective.has(plugin.id) && !effective.has(key)) continue;
        if (seen.has(key)) continue;
        seen.add(key);
        pages.push({
          environmentId,
          pluginId: plugin.id,
          pageId: page.id,
          title: page.title,
          icon: page.icon,
          order: page.order ?? 100,
        });
      }
    }
  }
  return pages.sort((a, b) => a.order - b.order || a.title.localeCompare(b.title));
}
