import { scopeProjectRef, scopeThreadRef } from "@t3tools/client-runtime/environment";
import {
  isAtomCommandInterrupted,
  squashAtomCommandFailure,
} from "@t3tools/client-runtime/state/runtime";
import { EnvironmentId, PluginId, ThreadId, type PluginSummary } from "@t3tools/contracts";
import type { HtmlRenderTheme } from "@t3tools/shared/htmlRender";
import { useAtomValue } from "@effect/atom-react";
import { useNavigate } from "@tanstack/react-router";
import { T, useGT } from "gt-react";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { useHandleNewThread } from "../../hooks/useHandleNewThread";
import { useHtmlRenderTheme } from "../../hooks/useHtmlRenderTheme";
import { isElectron } from "../../env";
import { cn, newProjectId } from "../../lib/utils";
import { ensureLocalApi } from "../../localApi";
import { useProjects, useVisibleThreadShells } from "../../state/entities";
import { useEnvironments } from "../../state/environments";
import { projectEnvironment } from "../../state/projects";
import { environmentServerConfigsAtom, serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";
import { buildThreadRouteParams } from "../../threadRoutes";
import { COLLAPSED_SIDEBAR_TITLEBAR_INSET_CLASS } from "../../workspaceTitlebar";
import { SidebarInset, useSidebar, WorkspaceSurfaceCard } from "../ui/sidebar";
import { WorkspacePageHeader } from "../WorkspacePageHeader";
import { toastManager } from "../ui/toast";
import { Spinner } from "../ui/spinner";

interface PluginRouteState {
  readonly path: string;
  readonly params: Readonly<Record<string, string>>;
}

const LAST_ROUTE_STORAGE_PREFIX = "t3lite:plugin-last-route:v1:";
const HTML_CACHE_STORAGE_PREFIX = "t3lite:plugin-html-cache:v1:";
const KV_CACHE_STORAGE_PREFIX = "t3lite:plugin-kv-cache:v1:";
const pluginHtmlMemoryCache = new Map<string, { html: string; title: string }>();
const pluginKvMemoryCache = new Map<string, unknown>();

function readCachedPluginHtml(key: string): { key: string; html: string; title: string } | null {
  const mem = pluginHtmlMemoryCache.get(key);
  if (mem) return { key, html: mem.html, title: mem.title };
  try {
    const raw = window.localStorage.getItem(`${HTML_CACHE_STORAGE_PREFIX}${key}`);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as unknown;
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
    const rec = parsed as Record<string, unknown>;
    if (typeof rec.html !== "string") return null;
    const entry = { html: rec.html, title: typeof rec.title === "string" ? rec.title : "" };
    pluginHtmlMemoryCache.set(key, entry);
    return { key, ...entry };
  } catch {
    return null;
  }
}

function saveCachedPluginHtml(key: string, html: string, title: string): void {
  pluginHtmlMemoryCache.set(key, { html, title });
  try {
    window.localStorage.setItem(
      `${HTML_CACHE_STORAGE_PREFIX}${key}`,
      JSON.stringify({ html, title }),
    );
  } catch {
    // Ignore storage quota or privacy mode errors.
  }
}

function readCachedPluginKv(key: string): unknown {
  if (pluginKvMemoryCache.has(key)) return pluginKvMemoryCache.get(key);
  try {
    const raw = window.localStorage.getItem(`${KV_CACHE_STORAGE_PREFIX}${key}`);
    if (raw === null) return null;
    const parsed = JSON.parse(raw) as unknown;
    pluginKvMemoryCache.set(key, parsed);
    return parsed;
  } catch {
    return null;
  }
}

function saveCachedPluginKv(key: string, value: unknown): void {
  if (value === undefined || value === null) {
    pluginKvMemoryCache.delete(key);
    try {
      window.localStorage.removeItem(`${KV_CACHE_STORAGE_PREFIX}${key}`);
    } catch {
      // Ignore storage quota or privacy mode errors.
    }
    return;
  }
  pluginKvMemoryCache.set(key, value);
  try {
    window.localStorage.setItem(`${KV_CACHE_STORAGE_PREFIX}${key}`, JSON.stringify(value));
  } catch {
    // Ignore storage quota or privacy mode errors.
  }
}

function normalizeRouteParams(raw: unknown): Record<string, string> {
  const out: Record<string, string> = {};
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return out;
  for (const [key, value] of Object.entries(raw as Record<string, unknown>)) {
    if (key === "env" || key === "page") continue;
    if (typeof value === "string") {
      const trimmed = value.trim();
      if (trimmed) out[key] = trimmed;
    } else if (typeof value === "number" || typeof value === "boolean") {
      out[key] = String(value);
    }
  }
  return out;
}

function normalizeRoutePath(raw: unknown): string {
  if (typeof raw !== "string") return "";
  return raw.trim().replace(/^\/+/, "");
}

function serializeRouteKey(route: PluginRouteState): string {
  const sortedEntries = Object.entries(route.params).toSorted(([a], [b]) => a.localeCompare(b));
  return JSON.stringify([route.path, sortedEntries]);
}

function readLastPluginRoute(storageKey: string): PluginRouteState | null {
  try {
    const raw = window.localStorage.getItem(`${LAST_ROUTE_STORAGE_PREFIX}${storageKey}`);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as unknown;
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
    const rec = parsed as Record<string, unknown>;
    const path = normalizeRoutePath(rec.path);
    const params = normalizeRouteParams(rec.params);
    if (!path && Object.keys(params).length === 0) return null;
    return { path, params };
  } catch {
    return null;
  }
}

function saveLastPluginRoute(storageKey: string, route: PluginRouteState): void {
  try {
    if (!route.path && Object.keys(route.params).length === 0) return;
    window.localStorage.setItem(
      `${LAST_ROUTE_STORAGE_PREFIX}${storageKey}`,
      JSON.stringify({ path: route.path, params: route.params }),
    );
  } catch {
    // Ignore storage quota or privacy mode errors.
  }
}

function buildPluginThemeMessage(theme: HtmlRenderTheme, sidebarInsetLeft: string) {
  const v = theme.variables;
  return {
    appearance: theme.appearance,
    variables: {
      ...v,
      "--t3-sidebar-inset-left": sidebarInsetLeft,
      "--t3-bg": v["--background"] ?? (theme.appearance === "dark" ? "#111113" : "#ffffff"),
      "--t3-surface":
        v["--card"] ?? v["--secondary"] ?? (theme.appearance === "dark" ? "#18181b" : "#f7f7f8"),
      "--t3-surface-2":
        v["--secondary"] ?? v["--muted"] ?? (theme.appearance === "dark" ? "#222226" : "#efeff1"),
      "--t3-text": v["--foreground"] ?? (theme.appearance === "dark" ? "#f4f4f5" : "#18181b"),
      "--t3-muted":
        v["--muted-foreground"] ?? (theme.appearance === "dark" ? "#a1a1aa" : "#71717a"),
      "--t3-border": v["--border"] ?? (theme.appearance === "dark" ? "#2c2c32" : "#e4e4e7"),
      "--t3-accent": v["--primary"] ?? v["--accent"] ?? "#3b82f6",
      "--t3-accent-fg": v["--primary-foreground"] ?? "#ffffff",
      "--t3-danger": v["--destructive"] ?? "#ef4444",
      "--t3-font-sans":
        v["--font-sans"] ?? '-apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif',
      "--t3-font-mono": v["--font-mono"] ?? "ui-monospace, SFMono-Regular, Menlo, monospace",
    },
  };
}

function errorTextOf(result: {
  readonly cause: Parameters<typeof squashAtomCommandFailure>[0]["cause"];
}) {
  const err = squashAtomCommandFailure(result);
  return err instanceof Error && err.message.trim() ? err.message : "Plugin request failed.";
}

export function PluginPageView(props: {
  readonly pluginId: string;
  readonly environmentId?: string | undefined;
  readonly pageId?: string | undefined;
  readonly routePath?: string | undefined;
  readonly routeParams?: Readonly<Record<string, string>> | undefined;
}) {
  const gt = useGT();
  const navigate = useNavigate();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const { environments } = useEnvironments();
  const projects = useProjects();
  const visibleThreads = useVisibleThreadShells();
  const visibleThreadsRef = useRef(visibleThreads);
  visibleThreadsRef.current = visibleThreads;
  const projectsRef = useRef(projects);
  projectsRef.current = projects;
  const theme = useHtmlRenderTheme();
  const { state: sidebarState, isMobile } = useSidebar();
  const needsSidebarTitlebarInset = isMobile;
  const insetProbeRef = useRef<HTMLDivElement>(null);
  const [sidebarInsetLeft, setSidebarInsetLeft] = useState<string>(() =>
    needsSidebarTitlebarInset ? "52px" : "0px",
  );
  const { handleNewThread, defaultProjectRef } = useHandleNewThread();
  const readPage = useAtomCommand(serverEnvironment.readPluginPage, { reportFailure: false });
  const callPlugin = useAtomCommand(serverEnvironment.callPlugin, { reportFailure: false });
  const createProject = useAtomCommand(projectEnvironment.create, { reportFailure: false });
  const updatePluginConfig = useAtomCommand(serverEnvironment.updatePluginConfig, {
    reportFailure: false,
  });
  const iframeRef = useRef<HTMLIFrameElement>(null);
  const lastReportedRouteKeyRef = useRef<string | null>(null);
  const originalDocumentTitleRef = useRef<string | null>(null);
  const [loadedHtml, setLoadedHtml] = useState<{ key: string; html: string; title: string } | null>(
    null,
  );
  const [loadError, setLoadError] = useState<{ key: string; message: string } | null>(null);
  const [frameReadyKey, setFrameReadyKey] = useState<string | null>(null);

  const matchingEnvIds = useMemo(() => {
    const ids: EnvironmentId[] = [];
    for (const [envId, cfg] of configs.entries()) {
      if (cfg.plugins?.some((p) => p.id === props.pluginId)) {
        ids.push(envId);
      }
    }
    return ids;
  }, [configs, props.pluginId]);

  const target = useMemo(() => {
    const entries = [...configs.entries()];
    const findMatch = (
      envId: EnvironmentId,
      configPlugins: ReadonlyArray<PluginSummary> | undefined,
    ) => {
      const plugin = configPlugins?.find((p) => p.id === props.pluginId);
      if (!plugin) return null;
      const page =
        (props.pageId ? plugin.sidebarPages.find((p) => p.id === props.pageId) : undefined) ??
        plugin.sidebarPages[0];
      if (!page) return null;
      return { environmentId: envId, plugin, page };
    };
    if (props.environmentId) {
      const envId = props.environmentId as EnvironmentId;
      const cfg = configs.get(envId);
      const exact = findMatch(envId, cfg?.plugins);
      if (exact) return exact;
    }
    for (const [envId, cfg] of entries) {
      const match = findMatch(envId, cfg.plugins);
      if (match) return match;
    }
    return null;
  }, [configs, props.environmentId, props.pageId, props.pluginId]);

  const shouldIncludeEnv = Boolean(
    target &&
      (matchingEnvIds.length > 1 ||
        (props.environmentId &&
          props.environmentId === target.environmentId &&
          matchingEnvIds[0] !== target.environmentId)),
  );

  const requestKey = target
    ? `${target.environmentId}:${target.plugin.id}:${target.page.id}:${target.plugin.enabled}`
    : null;
  const routeStorageKey = target
    ? `${target.environmentId}:${target.plugin.id}:${target.page.id}`
    : null;

  const explicitRoutePath = normalizeRoutePath(props.routePath);
  const explicitRouteParamsKey = JSON.stringify(
    Object.entries(props.routeParams ?? {}).toSorted(([a], [b]) => a.localeCompare(b)),
  );
  const effectiveRoute = useMemo<PluginRouteState>(() => {
    const params = normalizeRouteParams(Object.fromEntries(JSON.parse(explicitRouteParamsKey)));
    if (explicitRoutePath || Object.keys(params).length > 0) {
      return { path: explicitRoutePath, params };
    }
    return { path: "", params: {} };
  }, [explicitRoutePath, explicitRouteParamsKey]);
  const effectiveRouteKey = serializeRouteKey(effectiveRoute);
  const effectiveRouteRef = useRef<PluginRouteState>(effectiveRoute);
  useEffect(() => {
    effectiveRouteRef.current = effectiveRoute;
  }, [effectiveRoute]);

  const isWaitingForEnvironments = useMemo(() => {
    if (target) return false;
    if (configs.size === 0) return true;
    if (
      props.environmentId &&
      !configs.has(props.environmentId as EnvironmentId) &&
      environments.some(
        (env) =>
          env.environmentId === props.environmentId &&
          (env.connection.phase === "connecting" || env.connection.phase === "reconnecting"),
      )
    ) {
      return true;
    }
    return environments.some(
      (env) => env.connection.phase === "connecting" || env.connection.phase === "reconnecting",
    );
  }, [configs, environments, props.environmentId, target]);

  const pluginTheme = useMemo(
    () => buildPluginThemeMessage(theme, sidebarInsetLeft),
    [sidebarInsetLeft, theme],
  );
  const pluginThemeRef = useRef(pluginTheme);
  useEffect(() => {
    pluginThemeRef.current = pluginTheme;
  }, [pluginTheme]);
  const currentError = loadError?.key === requestKey ? loadError.message : null;
  const cachedHtml = requestKey && target?.plugin.enabled ? readCachedPluginHtml(requestKey) : null;
  const html =
    loadedHtml?.key === requestKey ? loadedHtml.html : (cachedHtml?.html ?? null);
  const hasFrame = Boolean(target && target.plugin.enabled && !currentError && html !== null);

  useLayoutEffect(() => {
    const measure = () => {
      if (!needsSidebarTitlebarInset) {
        setSidebarInsetLeft("0px");
        return;
      }
      const probe = insetProbeRef.current;
      const px = probe ? Number.parseFloat(window.getComputedStyle(probe).paddingLeft) : Number.NaN;
      setSidebarInsetLeft(Number.isFinite(px) && px > 0 ? `${Math.round(px)}px` : "52px");
    };
    measure();
    window.addEventListener("resize", measure);
    document.addEventListener("fullscreenchange", measure);
    return () => {
      window.removeEventListener("resize", measure);
      document.removeEventListener("fullscreenchange", measure);
    };
  }, [hasFrame, needsSidebarTitlebarInset]);
  const envProjects = useMemo(
    () =>
      target
        ? projects
            .filter((p) => p.environmentId === target.environmentId)
            .map((p) => ({ id: p.id, title: p.title, workspaceRoot: p.workspaceRoot }))
        : [],
    [projects, target],
  );

  useEffect(() => {
    originalDocumentTitleRef.current = document.title;
    return () => {
      if (originalDocumentTitleRef.current !== null) {
        document.title = originalDocumentTitleRef.current;
      }
    };
  }, []);

  useEffect(() => {
    if (!target || !requestKey || !target.plugin.enabled) return;
    let cancelled = false;
    void readPage({
      environmentId: target.environmentId,
      input: { pluginId: target.plugin.id as PluginId, pageId: target.page.id },
    }).then((result) => {
      if (cancelled) return;
      if (result._tag === "Success") {
        setLoadError(null);
        saveCachedPluginHtml(requestKey, result.value.html, result.value.title);
        setLoadedHtml((prev) =>
          prev?.key === requestKey &&
          prev.html === result.value.html &&
          prev.title === result.value.title
            ? prev
            : { key: requestKey, html: result.value.html, title: result.value.title },
        );
      } else if (!isAtomCommandInterrupted(result)) {
        if (!readCachedPluginHtml(requestKey)) {
          setLoadError({ key: requestKey, message: errorTextOf(result) });
        }
      }
    });
    return () => {
      cancelled = true;
    };
  }, [readPage, requestKey, target]);

  const postToFrame = (message: unknown) => {
    iframeRef.current?.contentWindow?.postMessage(message, "*");
  };

  useEffect(() => {
    if (!target || !requestKey || frameReadyKey !== requestKey) return;
    postToFrame({
      __t3Plugin: 1,
      type: "context",
      context: {
        pluginId: target.plugin.id,
        pageId: target.page.id,
        environmentId: target.environmentId,
        config: target.plugin.config,
        projects: envProjects,
        theme: pluginThemeRef.current,
        route: effectiveRouteRef.current,
      },
    });
  }, [envProjects, frameReadyKey, requestKey, target]);

  useEffect(() => {
    if (!target || !requestKey || frameReadyKey !== requestKey) return;
    postToFrame({
      __t3Plugin: 1,
      type: "theme",
      theme: pluginTheme,
    });
  }, [frameReadyKey, pluginTheme, requestKey, target]);

  useEffect(() => {
    if (!target || !requestKey || frameReadyKey !== requestKey) return;
    if (lastReportedRouteKeyRef.current === effectiveRouteKey) return;
    lastReportedRouteKeyRef.current = effectiveRouteKey;
    postToFrame({
      __t3Plugin: 1,
      type: "route",
      route: effectiveRoute,
    });
  }, [effectiveRoute, effectiveRouteKey, frameReadyKey, requestKey, target]);

  useEffect(() => {
    if (!target || !requestKey || !routeStorageKey) return;
    const onMessage = (event: MessageEvent) => {
      if (event.source !== iframeRef.current?.contentWindow) return;
      const msg = event.data;
      if (!msg || typeof msg !== "object" || msg.__t3Plugin !== 1) return;

      if (msg.type === "ready") {
        lastReportedRouteKeyRef.current = serializeRouteKey(effectiveRouteRef.current);
        setFrameReadyKey(requestKey);
        postToFrame({
          __t3Plugin: 1,
          type: "context",
          context: {
            pluginId: target.plugin.id,
            pageId: target.page.id,
            environmentId: target.environmentId,
            config: target.plugin.config,
            projects: envProjects,
            theme: pluginThemeRef.current,
            route: effectiveRouteRef.current,
          },
        });
        return;
      }

      if (msg.type === "getContext") {
        postToFrame({
          __t3Plugin: 1,
          type: "callResult",
          id: msg.id,
          result: {
            pluginId: target.plugin.id,
            pageId: target.page.id,
            environmentId: target.environmentId,
            config: target.plugin.config,
            projects: envProjects,
            theme: pluginThemeRef.current,
            route: effectiveRouteRef.current,
          },
        });
        return;
      }

      if (msg.type === "call") {
        void callPlugin({
          environmentId: target.environmentId,
          input: {
            pluginId: target.plugin.id as PluginId,
            method: String(msg.method ?? ""),
            ...(msg.params === undefined ? {} : { params: msg.params }),
          },
        }).then((result) => {
          if (result._tag === "Success") {
            postToFrame({
              __t3Plugin: 1,
              type: "callResult",
              id: msg.id,
              result: result.value.result,
            });
          } else {
            postToFrame({
              __t3Plugin: 1,
              type: "callResult",
              id: msg.id,
              error: errorTextOf(result),
            });
          }
        });
        return;
      }

      if (msg.type === "hostAction") {
        const action = String(msg.action ?? "");
        const payload = (msg.payload ?? {}) as Record<string, unknown>;
        if (action === "openThread") {
          const threadId = typeof payload.threadId === "string" ? payload.threadId.trim() : "";
          if (!threadId) {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              error: "threadId is required",
            });
            return;
          }
          const envIdRaw =
            typeof payload.environmentId === "string" && payload.environmentId.trim()
              ? (payload.environmentId.trim() as EnvironmentId)
              : target.environmentId;
          void navigate({
            to: "/$environmentId/$threadId",
            params: buildThreadRouteParams(scopeThreadRef(envIdRaw, ThreadId.make(threadId))),
          });
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        if (action === "openPlugin") {
          const nextPluginId =
            typeof payload.pluginId === "string" && payload.pluginId.trim()
              ? payload.pluginId.trim()
              : "";
          if (!nextPluginId) {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              error: "pluginId is required",
            });
            return;
          }
          const nextPageId =
            typeof payload.pageId === "string" && payload.pageId.trim()
              ? payload.pageId.trim()
              : undefined;
          const nextPath = normalizeRoutePath(payload.path);
          const nextParams = normalizeRouteParams(payload.params);
          const search: Record<string, string> = {
            ...(nextPageId && nextPageId !== nextPluginId ? { page: nextPageId } : {}),
            ...nextParams,
          };
          if (nextPath) {
            void navigate({
              to: "/plugins/$pluginId/$",
              params: { pluginId: nextPluginId, _splat: nextPath },
              search,
            });
          } else {
            void navigate({
              to: "/plugins/$pluginId",
              params: { pluginId: nextPluginId },
              search,
            });
          }
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        if (action === "setDashboard") {
          const dashboardPage =
            typeof payload.dashboardPage === "string" ? payload.dashboardPage.trim() : "";
          const wikiPlugin = configs.get(target.environmentId)?.plugins?.find((p) => p.id === "wiki");
          const nextConfig = { ...(wikiPlugin?.config ?? {}), dashboardPage };
          void updatePluginConfig({
            environmentId: target.environmentId,
            input: { pluginId: PluginId.make("wiki"), config: nextConfig },
          }).then((res) => {
            if (res._tag === "Success") {
              postToFrame({
                __t3Plugin: 1,
                type: "hostActionResult",
                id: msg.id,
                result: { ok: true, dashboardPage },
              });
            } else {
              postToFrame({
                __t3Plugin: 1,
                type: "hostActionResult",
                id: msg.id,
                error: errorTextOf(res),
              });
            }
          });
          return;
        }
        if (action === "listWorkingSessions") {
          const limit = Math.max(10, Math.min(200, Number(payload.limit) || 60));
          const projTitles = new Map(
            projectsRef.current.map((p) => [`${p.environmentId}:${p.id}`, p.title]),
          );
          const activeSet = new Set(["preparing", "queued", "starting", "running", "waiting"]);
          let running = 0;
          let waiting = 0;
          const sessions = visibleThreadsRef.current
            .filter((t) => t.archivedAt == null)
            .map((t) => {
              const status = String(t.latestRun?.status ?? t.source.status ?? "idle");
              const hasPendingApproval = Boolean(t.hasPendingApprovals || t.hasPendingUserInput);
              const isWorking = activeSet.has(status) || hasPendingApproval;
              if (status === "waiting" || hasPendingApproval) waiting += 1;
              else if (isWorking) running += 1;
              const updatedAtIso =
                typeof t.updatedAt === "string"
                  ? t.updatedAt
                  : t.updatedAt && typeof t.updatedAt === "object" && "toJSON" in t.updatedAt
                    ? String((t.updatedAt as { toJSON: () => string }).toJSON())
                    : "";
              return {
                id: t.id,
                environmentId: t.environmentId,
                projectId: t.projectId,
                projectTitle: projTitles.get(`${t.environmentId}:${t.projectId}`) ?? "",
                title: t.title,
                status,
                hasPendingApproval,
                model: t.modelSelection?.model ?? "",
                branch: t.branch ?? "",
                updatedAt: updatedAtIso,
                isWorking,
              };
            })
            .toSorted((a, b) => {
              if (a.isWorking !== b.isWorking) return a.isWorking ? -1 : 1;
              return (Date.parse(b.updatedAt) || 0) - (Date.parse(a.updatedAt) || 0);
            })
            .slice(0, limit);
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { available: true, sessions, counts: { running, waiting, total: sessions.length } },
          });
          return;
        }
        if (action === "addProject") {
          const workspaceRoot =
            typeof payload.workspaceRoot === "string" ? payload.workspaceRoot.trim() : "";
          if (!workspaceRoot) {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              error: "workspaceRoot is required",
            });
            return;
          }
          const existing = envProjects.find((p) => p.workspaceRoot === workspaceRoot);
          if (existing) {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              result: { ok: true, project: existing, created: false },
            });
            return;
          }
          const title =
            (typeof payload.title === "string" && payload.title.trim()) ||
            workspaceRoot.split(/[\\/]/).filter(Boolean).pop() ||
            "Project";
          const projectId = newProjectId();
          void createProject({
            environmentId: target.environmentId,
            input: { projectId, title, workspaceRoot },
          }).then((res) => {
            if (res._tag === "Success") {
              postToFrame({
                __t3Plugin: 1,
                type: "hostActionResult",
                id: msg.id,
                result: { ok: true, projectId, created: true },
              });
            } else {
              postToFrame({
                __t3Plugin: 1,
                type: "hostActionResult",
                id: msg.id,
                error: errorTextOf(res),
              });
            }
          });
          return;
        }
        if (action === "startThread") {
          const requestedProjectId =
            typeof payload.projectId === "string" ? payload.projectId.trim() : "";
          const matchProject = requestedProjectId
            ? envProjects.find((p) => p.id === requestedProjectId)
            : envProjects[0];
          const projectRef = matchProject
            ? scopeProjectRef(target.environmentId, matchProject.id)
            : defaultProjectRef;
          if (!projectRef) {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              error: gt("No project available to start a thread."),
            });
            return;
          }
          const prompt = typeof payload.prompt === "string" ? payload.prompt : undefined;
          void handleNewThread(projectRef, prompt === undefined ? undefined : { prompt });
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        if (action === "notify") {
          const message = typeof payload.message === "string" ? payload.message : "";
          const tone =
            payload.tone === "error" || payload.tone === "success" || payload.tone === "warning"
              ? payload.tone
              : "info";
          if (message) {
            toastManager.add({ type: tone, title: message });
          }
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        if (action === "openExternal") {
          const url = typeof payload.url === "string" ? payload.url.trim() : "";
          if (!/^(?:https?|mailto):/i.test(url)) {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              error: gt("Only http, https, and mailto URLs can be opened externally."),
            });
            return;
          }
          void ensureLocalApi().shell.openExternal(url);
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        if (action === "saveFile") {
          const base64 = typeof payload.base64 === "string" ? payload.base64.replace(/\s+/g, "") : "";
          if (!base64 || base64.length > 20_000_000) {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              error: gt("Invalid or oversized file payload."),
            });
            return;
          }
          const rawName = typeof payload.filename === "string" ? payload.filename : "attachment";
          const safeName =
            rawName
              .split(/[\\/]/)
              .pop()
              ?.replace(/[\x00-\x1f\x7f<>:"|?*]/g, "_")
              .trim() || "attachment";
          const mimeType =
            typeof payload.mimeType === "string" && payload.mimeType.trim()
              ? payload.mimeType.trim()
              : "application/octet-stream";
          try {
            const binary = atob(base64);
            const bytes = new Uint8Array(binary.length);
            for (let i = 0; i < binary.length; i += 1) {
              bytes[i] = binary.charCodeAt(i);
            }
            const blobUrl = URL.createObjectURL(new Blob([bytes], { type: mimeType }));
            const anchor = document.createElement("a");
            anchor.href = blobUrl;
            anchor.download = safeName;
            document.body.appendChild(anchor);
            anchor.click();
            anchor.remove();
            setTimeout(() => URL.revokeObjectURL(blobUrl), 30_000);
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              result: { ok: true },
            });
          } catch {
            postToFrame({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msg.id,
              error: gt("Could not decode file payload."),
            });
          }
          return;
        }
        if (action === "cacheGet") {
          const cacheKey = typeof payload.key === "string" ? payload.key.trim() : "";
          const fullKey = `${target.environmentId}:${target.plugin.id}:${cacheKey}`;
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: cacheKey ? readCachedPluginKv(fullKey) : null,
          });
          return;
        }
        if (action === "cacheSet") {
          const cacheKey = typeof payload.key === "string" ? payload.key.trim() : "";
          if (cacheKey) {
            const fullKey = `${target.environmentId}:${target.plugin.id}:${cacheKey}`;
            saveCachedPluginKv(fullKey, payload.value);
          }
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        if (action === "setHeader" || action === "setBackState") {
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        if (action === "setRoute") {
          const nextPath = normalizeRoutePath(payload.path);
          const nextParams = normalizeRouteParams(payload.params);
          const nextRoute: PluginRouteState = { path: nextPath, params: nextParams };
          saveLastPluginRoute(routeStorageKey, nextRoute);
          lastReportedRouteKeyRef.current = serializeRouteKey(nextRoute);
          if (typeof payload.title === "string" && payload.title.trim()) {
            document.title = payload.title.trim();
          }
          const search: Record<string, string> = {
            ...(shouldIncludeEnv ? { env: target.environmentId } : {}),
            ...(target.page.id === target.plugin.id ? {} : { page: target.page.id }),
            ...nextParams,
          };
          if (nextPath) {
            void navigate({
              to: "/plugins/$pluginId/$",
              params: { pluginId: target.plugin.id, _splat: nextPath },
              search,
              replace: Boolean(payload.replace),
            });
          } else {
            void navigate({
              to: "/plugins/$pluginId",
              params: { pluginId: target.plugin.id },
              search,
              replace: Boolean(payload.replace),
            });
          }
          postToFrame({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msg.id,
            result: { ok: true },
          });
          return;
        }
        postToFrame({
          __t3Plugin: 1,
          type: "hostActionResult",
          id: msg.id,
          error: `Unsupported host action: ${action}`,
        });
      }
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [
    callPlugin,
    defaultProjectRef,
    envProjects,
    gt,
    handleNewThread,
    navigate,
    requestKey,
    routeStorageKey,
    shouldIncludeEnv,
    target,
  ]);

  if (!target) {
    return (
      <SidebarInset className="h-dvh min-h-0 overflow-hidden overscroll-y-none">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-x-hidden bg-background md:bg-sidebar">
          <WorkspacePageHeader electron={isElectron} className="border-b border-border md:border-b-0" />
          <WorkspaceSurfaceCard>
            {isWaitingForEnvironments ? (
              <div className="flex h-full flex-1 items-center justify-center">
                <Spinner className="size-5 text-muted-foreground" />
              </div>
            ) : (
              <div className="flex h-full flex-1 flex-col items-center justify-center gap-2 p-6 text-center text-muted-foreground">
                <p className="text-sm font-medium text-foreground">
                  <T>Plugin not found</T>
                </p>
                <p className="text-xs">
                  <T>Check Settings → Plugins to verify this plugin is installed and enabled.</T>
                </p>
              </div>
            )}
          </WorkspaceSurfaceCard>
        </div>
      </SidebarInset>
    );
  }

  const renderShell = (body: React.ReactNode) => (
    <SidebarInset className="h-dvh min-h-0 overflow-hidden overscroll-y-none">
      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-x-hidden bg-background md:bg-sidebar">
        <WorkspacePageHeader electron={isElectron} className="border-b border-border md:border-b-0">
          <span className="truncate text-sm font-medium text-foreground">{target.page.title}</span>
        </WorkspacePageHeader>
        <WorkspaceSurfaceCard className="relative">{body}</WorkspaceSurfaceCard>
      </div>
    </SidebarInset>
  );

  if (!target.plugin.enabled) {
    return renderShell(
      <div className="flex h-full flex-1 flex-col items-center justify-center gap-2 p-6 text-center text-muted-foreground">
        <p className="text-sm font-medium text-foreground">
          <T>{target.plugin.name} is disabled</T>
        </p>
        <p className="text-xs">
          <T>Enable it in Settings → Plugins to open this page.</T>
        </p>
      </div>,
    );
  }

  if (currentError) {
    return renderShell(
      <div className="flex h-full flex-1 flex-col items-center justify-center gap-2 p-6 text-center">
        <p className="text-sm font-medium text-destructive">
          <T>Failed to load {target.page.title}</T>
        </p>
        <p className="max-w-md text-xs text-muted-foreground">{currentError}</p>
      </div>,
    );
  }

  if (html === null) {
    return renderShell(
      <div className="flex h-full flex-1 items-center justify-center">
        <Spinner className="size-5 text-muted-foreground" />
      </div>,
    );
  }

  return renderShell(
    <>
      <div
        ref={insetProbeRef}
        aria-hidden="true"
        className={cn(
          "pointer-events-none invisible absolute top-0 left-0 h-0 w-0 overflow-hidden",
          COLLAPSED_SIDEBAR_TITLEBAR_INSET_CLASS,
        )}
      />
      <iframe
        ref={iframeRef}
        title={target.page.title}
        sandbox="allow-scripts allow-forms allow-modals allow-downloads"
        srcDoc={html}
        className="h-full w-full flex-1 border-0 bg-background"
      />
    </>,
  );
}
