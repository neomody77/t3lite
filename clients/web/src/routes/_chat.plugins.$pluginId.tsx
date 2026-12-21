import { Outlet, createFileRoute, useMatch } from "@tanstack/react-router";

import { PluginPageView } from "../components/plugins/PluginPageView";

export interface PluginRouteSearch {
  env?: string;
  page?: string;
  space?: string;
}

function validatePluginSearch(search: Record<string, unknown>): PluginRouteSearch {
  const result: PluginRouteSearch = {};
  if (typeof search.env === "string" && search.env.trim()) result.env = search.env.trim();
  if (typeof search.page === "string" && search.page.trim()) result.page = search.page.trim();
  if (typeof search.space === "string" && search.space.trim()) result.space = search.space.trim();
  return result;
}

function decodeSplatPath(rawSplat: string | undefined): string {
  if (!rawSplat) return "";
  const cleaned = rawSplat.replace(/^\/+/, "");
  if (!cleaned) return "";
  return cleaned
    .split("/")
    .map((segment) => {
      try {
        return decodeURIComponent(segment);
      } catch {
        return segment;
      }
    })
    .join("/");
}

function PluginRouteComponent() {
  const { pluginId } = Route.useParams();
  const search = Route.useSearch();
  const splatMatch = useMatch({ from: "/_chat/plugins/$pluginId/$", shouldThrow: false });
  const routePath = decodeSplatPath(splatMatch?.params._splat);
  const routeParams: Record<string, string> = {};
  if (typeof window !== "undefined") {
    const rawParams = new URLSearchParams(window.location.search);
    for (const [key, value] of rawParams.entries()) {
      if (key === "env" || key === "page" || !value.trim()) continue;
      routeParams[key] = value.trim();
    }
  }
  if (search.space) {
    routeParams.space = search.space;
  }
  return (
    <>
      <PluginPageView
        pluginId={pluginId}
        environmentId={search.env}
        pageId={search.page}
        routePath={routePath}
        routeParams={routeParams}
      />
      <Outlet />
    </>
  );
}

export const Route = createFileRoute("/_chat/plugins/$pluginId")({
  validateSearch: validatePluginSearch,
  component: PluginRouteComponent,
});
