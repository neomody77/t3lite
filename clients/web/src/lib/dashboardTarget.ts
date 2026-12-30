import type { EnvironmentId, ServerConfig } from "@t3tools/contracts";

export const DEFAULT_DASHBOARD_PAGE = "";

export interface DashboardTarget {
  readonly environmentId: EnvironmentId;
  readonly pluginId: "wiki";
  readonly pageId: "dashboard";
  readonly dashboardPage: string;
}

export function resolveActiveDashboardTarget(
  serverConfigs: ReadonlyMap<EnvironmentId, ServerConfig>,
): DashboardTarget | null {
  for (const [environmentId, config] of serverConfigs.entries()) {
    const wiki = config.plugins?.find((p) => p.id === "wiki" && p.enabled);
    if (!wiki) continue;
    const hasDashboardPage = wiki.sidebarPages.some((p) => p.id === "dashboard");
    if (!hasDashboardPage) continue;
    const raw = wiki.config?.dashboardPage;
    const dashboardPage = typeof raw === "string" ? raw.trim() : DEFAULT_DASHBOARD_PAGE;
    return {
      environmentId,
      pluginId: "wiki",
      pageId: "dashboard",
      dashboardPage,
    };
  }
  return null;
}
