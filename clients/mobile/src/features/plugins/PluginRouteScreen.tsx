import {
  isAtomCommandInterrupted,
  squashAtomCommandFailure,
} from "@t3tools/client-runtime/state/runtime";
import { EnvironmentId, PluginId, ProjectId, type PluginSummary } from "@t3tools/contracts";
import { useAtomValue } from "@effect/atom-react";
import { useNavigation, usePreventRemove, type StaticScreenProps } from "@react-navigation/native";
import { T, useGT } from "gt-react-native";
import { useEffect, useMemo, useRef, useState } from "react";
import { Platform, View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import { WebView, type WebViewMessageEvent } from "react-native-webview";

import { AppActivityIndicator } from "../../components/ui/AppActivityIndicator";
import { AppBar } from "../../components/ui/AppBar";
import type { AppBarAction, AppBarMenu, AppBarMenuItem } from "../../components/ui/AppBar.types";
import type { AppSymbolName } from "../../components/ui/AppSymbol";
import { AppText as Text } from "../../components/ui/AppText";
import * as Dialog from "../../components/ui/Dialog";
import { shareGeneratedBase64Attachment } from "../../lib/attachmentDownload";
import { mobileHtmlRenderTheme } from "../../lib/htmlRenderTheme";
import { tryOpenExternalUrl } from "../../lib/openExternalUrl";
import { uuidv4 } from "../../lib/uuid";
import { useProjects } from "../../state/entities";
import { projectEnvironment } from "../../state/projects";
import { environmentServerConfigsAtom, serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";
import { useAppearancePreferences } from "../settings/appearance/AppearancePreferencesProvider";
import { useHardwareBack } from "../../lib/backHandler";
import {
  pushPluginRouteHistory,
  resolvePluginBackStep,
  serializePluginRouteKey,
  type PluginRouteState,
} from "./pluginRouteHistory";

const lastPluginRouteByKey = new Map<string, PluginRouteState>();
const pluginHtmlMemoryCache = new Map<string, { html: string; title: string }>();
const pluginKvMemoryCache = new Map<string, unknown>();

function normalizeRoutePath(raw: unknown): string {
  if (typeof raw !== "string") return "";
  return raw.trim().replace(/^\/+/, "");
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

type PluginRouteScreenProps = StaticScreenProps<{
  readonly environmentId: string;
  readonly pluginId: string;
  readonly pageId?: string;
  readonly title?: string;
  readonly routePath?: string;
  readonly routeParams?: Readonly<Record<string, string>>;
}>;

interface PluginHeaderAction {
  readonly id: string;
  readonly label: string;
  readonly icon: Extract<AppSymbolName, string>;
  readonly overflow: boolean;
  readonly disabled: boolean;
  readonly selected: boolean;
  readonly destructive: boolean;
}

interface PluginHeaderState {
  readonly title?: string;
  readonly subtitle?: string | null;
  readonly actions: readonly PluginHeaderAction[];
}

const PLUGIN_HEADER_ICONS: Record<string, Extract<AppSymbolName, string>> = {
  menu: "line.3.horizontal",
  edit: "pencil",
  rename: "square.and.pencil",
  save: "checkmark",
  cancel: "xmark",
  plus: "plus",
  thread: "plus.bubble",
  preview: "eye",
  refresh: "arrow.clockwise",
  delete: "trash",
  search: "magnifyingglass",
};

function resolvePluginHeaderIcon(icon: unknown): Extract<AppSymbolName, string> {
  if (typeof icon !== "string") return "ellipsis";
  return PLUGIN_HEADER_ICONS[icon.trim().toLowerCase()] ?? "ellipsis";
}

function parsePluginHeader(payload: Record<string, unknown>): PluginHeaderState {
  const title =
    typeof payload.title === "string" && payload.title.trim() ? payload.title.trim() : undefined;
  const subtitle =
    typeof payload.subtitle === "string"
      ? payload.subtitle.trim() || null
      : payload.subtitle === null
        ? null
        : undefined;
  const rawActions = Array.isArray(payload.actions) ? payload.actions : [];
  const actions: PluginHeaderAction[] = [];
  for (const raw of rawActions) {
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) continue;
    const item = raw as Record<string, unknown>;
    const id = typeof item.id === "string" ? item.id.trim() : "";
    const label = typeof item.label === "string" ? item.label.trim() : "";
    if (!id || !label) continue;
    actions.push({
      id,
      label,
      icon: resolvePluginHeaderIcon(item.icon),
      overflow: Boolean(item.overflow),
      disabled: Boolean(item.disabled),
      selected: Boolean(item.selected),
      destructive: Boolean(item.destructive),
    });
  }
  return {
    ...(title === undefined ? {} : { title }),
    ...(subtitle === undefined ? {} : { subtitle }),
    actions,
  };
}

function parsePluginMessage(raw: string): Record<string, unknown> | null {
  try {
    const parsed: unknown = JSON.parse(raw);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>;
    }
    return null;
  } catch {
    return null;
  }
}

function errorTextOf(result: {
  readonly cause: Parameters<typeof squashAtomCommandFailure>[0]["cause"];
}) {
  const err = squashAtomCommandFailure(result);
  return err instanceof Error && err.message.trim() ? err.message : "Plugin request failed.";
}

export function PluginRouteScreen({ route }: PluginRouteScreenProps) {
  const gt = useGT();
  const navigation = useNavigation();
  const insets = useSafeAreaInsets();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const projects = useProjects();
  const { themeId, themeAppearance, themeVariables, systemColorsActive } =
    useAppearancePreferences();
  const readPage = useAtomCommand(serverEnvironment.readPluginPage, { reportFailure: false });
  const callPlugin = useAtomCommand(serverEnvironment.callPlugin, { reportFailure: false });
  const createProject = useAtomCommand(projectEnvironment.create, { reportFailure: false });
  const updatePluginConfig = useAtomCommand(serverEnvironment.updatePluginConfig, {
    reportFailure: false,
  });
  const webViewRef = useRef<WebView<object> | null>(null);
  const lastReportedRouteKeyRef = useRef<string | null>(null);
  const lastExternalRouteKeyRef = useRef<string | null>(null);
  const routeHistoryRef = useRef<PluginRouteState[]>([]);
  const webCanGoBackRef = useRef(false);
  const pluginHasOverlayRef = useRef(false);
  const [canGoBackInPlugin, setCanGoBackInPlugin] = useState(false);
  const [loaded, setLoaded] = useState<{ key: string; html: string; title: string } | null>(null);
  const [loadError, setLoadError] = useState<{ key: string; message: string } | null>(null);
  const [webViewReadyKey, setWebViewReadyKey] = useState<string | null>(null);
  const [headerState, setHeaderState] = useState<{
    key: string;
    header: PluginHeaderState;
  } | null>(null);

  const envId = EnvironmentId.make(route.params.environmentId);
  const target = useMemo(() => {
    const config = configs.get(envId);
    const plugin: PluginSummary | undefined = config?.plugins?.find(
      (p) => p.id === route.params.pluginId,
    );
    if (!plugin) return null;
    const page =
      (route.params.pageId
        ? plugin.sidebarPages.find((p) => p.id === route.params.pageId)
        : undefined) ?? plugin.sidebarPages[0];
    if (!page) return null;
    return { plugin, page };
  }, [configs, envId, route.params.pageId, route.params.pluginId]);

  const requestKey = target
    ? `${route.params.environmentId}:${target.plugin.id}:${target.page.id}:${target.plugin.enabled}`
    : null;
  const routeStorageKey = target
    ? `${route.params.environmentId}:${target.plugin.id}:${target.page.id}`
    : null;

  const explicitRoutePath = normalizeRoutePath(route.params.routePath);
  const explicitRouteParamsKey = JSON.stringify(
    Object.entries(route.params.routeParams ?? {}).sort(([a], [b]) => a.localeCompare(b)),
  );
  const effectiveRoute = useMemo<PluginRouteState>(() => {
    const params = normalizeRouteParams(Object.fromEntries(JSON.parse(explicitRouteParamsKey)));
    if (explicitRoutePath || Object.keys(params).length > 0) {
      return { path: explicitRoutePath, params };
    }
    return { path: "", params: {} };
  }, [explicitRoutePath, explicitRouteParamsKey]);
  const effectiveRouteKey = serializePluginRouteKey(effectiveRoute);
  const effectiveRouteRef = useRef<PluginRouteState>(effectiveRoute);
  useEffect(() => {
    effectiveRouteRef.current = effectiveRoute;
  }, [effectiveRoute]);

  const syncCanGoBack = () => {
    setCanGoBackInPlugin(
      pluginHasOverlayRef.current || webCanGoBackRef.current || routeHistoryRef.current.length > 1,
    );
  };

  useEffect(() => {
    lastExternalRouteKeyRef.current = null;
    routeHistoryRef.current = [effectiveRouteRef.current];
    webCanGoBackRef.current = false;
    pluginHasOverlayRef.current = false;
    setCanGoBackInPlugin(false);
  }, [requestKey]);

  const pluginTheme = useMemo(() => {
    const theme = mobileHtmlRenderTheme({
      themeId,
      appearance: themeAppearance,
      variables: themeVariables,
      systemColors: systemColorsActive,
      platform: Platform.OS,
    });
    const v = theme.variables;
    return {
      appearance: theme.appearance,
      variables: {
        ...v,
        "--t3-bg": v["--background"] ?? (theme.appearance === "dark" ? "#111113" : "#ffffff"),
        "--t3-surface":
          v["--card"] ?? v["--secondary"] ?? (theme.appearance === "dark" ? "#18181b" : "#f7f7f8"),
        "--t3-surface-2":
          v["--secondary"] ??
          v["--muted"] ??
          (theme.appearance === "dark" ? "#222226" : "#efeff1"),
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
  }, [systemColorsActive, themeAppearance, themeId, themeVariables]);

  const envProjects = useMemo(
    () =>
      projects
        .filter((p) => p.environmentId === envId)
        .map((p) => ({ id: p.id, title: p.title, workspaceRoot: p.workspaceRoot })),
    [envId, projects],
  );

  useEffect(() => {
    if (!target || !requestKey || !target.plugin.enabled) return;
    let cancelled = false;
    void readPage({
      environmentId: envId,
      input: { pluginId: target.plugin.id as PluginId, pageId: target.page.id },
    }).then((res) => {
      if (cancelled) return;
      if (res._tag === "Success") {
        setLoadError(null);
        pluginHtmlMemoryCache.set(requestKey, { html: res.value.html, title: res.value.title });
        setLoaded((prev) =>
          prev?.key === requestKey &&
          prev.html === res.value.html &&
          prev.title === res.value.title
            ? prev
            : { key: requestKey, html: res.value.html, title: res.value.title },
        );
      } else if (!isAtomCommandInterrupted(res)) {
        if (!pluginHtmlMemoryCache.has(requestKey)) {
          setLoadError({ key: requestKey, message: errorTextOf(res) });
        }
      }
    });
    return () => {
      cancelled = true;
    };
  }, [envId, readPage, requestKey, target]);

  const sendToWebView = (msg: unknown) => {
    const serialized = JSON.stringify(msg).replace(/</g, "\\u003c");
    webViewRef.current?.injectJavaScript(
      `window.__t3PluginReceive && window.__t3PluginReceive(${serialized}); true;`,
    );
  };

  useEffect(() => {
    if (!target || !requestKey || webViewReadyKey !== requestKey) return;
    sendToWebView({
      __t3Plugin: 1,
      type: "context",
      context: {
        pluginId: target.plugin.id,
        pageId: target.page.id,
        environmentId: route.params.environmentId,
        config: target.plugin.config,
        projects: envProjects,
        theme: pluginTheme,
        platform: Platform.OS,
        nativeHeader: true,
        route: effectiveRouteRef.current,
      },
    });
  }, [envProjects, pluginTheme, requestKey, route.params.environmentId, target, webViewReadyKey]);

  useEffect(() => {
    if (!requestKey || webViewReadyKey !== requestKey) return;
    if (lastExternalRouteKeyRef.current === effectiveRouteKey) return;
    lastExternalRouteKeyRef.current = effectiveRouteKey;
    lastReportedRouteKeyRef.current = effectiveRouteKey;
    routeHistoryRef.current = pushPluginRouteHistory(routeHistoryRef.current, effectiveRoute);
    syncCanGoBack();
    sendToWebView({
      __t3Plugin: 1,
      type: "route",
      route: effectiveRoute,
    });
  }, [effectiveRoute, effectiveRouteKey, requestKey, webViewReadyKey]);

  const handleMessage = (event: WebViewMessageEvent) => {
    if (!target || !requestKey || !routeStorageKey) return;
    const msg = parsePluginMessage(event.nativeEvent.data);
    if (!msg || msg.__t3Plugin !== 1) return;

    const msgType = msg.type;
    const msgId = msg.id;

    if (msgType === "ready") {
      const initialRouteKey = serializePluginRouteKey(effectiveRouteRef.current);
      lastExternalRouteKeyRef.current = initialRouteKey;
      lastReportedRouteKeyRef.current = initialRouteKey;
      if (routeHistoryRef.current.length === 0) {
        routeHistoryRef.current = [effectiveRouteRef.current];
      }
      setWebViewReadyKey(requestKey);
      sendToWebView({
        __t3Plugin: 1,
        type: "context",
        context: {
          pluginId: target.plugin.id,
          pageId: target.page.id,
          environmentId: route.params.environmentId,
          config: target.plugin.config,
          projects: envProjects,
          theme: pluginTheme,
          platform: Platform.OS,
          nativeHeader: true,
          route: effectiveRouteRef.current,
        },
      });
      return;
    }

    if (msgType === "getContext") {
      sendToWebView({
        __t3Plugin: 1,
        type: "callResult",
        id: msgId,
        result: {
          pluginId: target.plugin.id,
          pageId: target.page.id,
          environmentId: route.params.environmentId,
          config: target.plugin.config,
          projects: envProjects,
          theme: pluginTheme,
          platform: Platform.OS,
          nativeHeader: true,
          route: effectiveRouteRef.current,
        },
      });
      return;
    }

    if (msgType === "call") {
      void callPlugin({
        environmentId: envId,
        input: {
          pluginId: target.plugin.id as PluginId,
          method: String(msg.method ?? ""),
          ...(msg.params === undefined ? {} : { params: msg.params }),
        },
      }).then((res) => {
        if (res._tag === "Success") {
          sendToWebView({ __t3Plugin: 1, type: "callResult", id: msgId, result: res.value.result });
        } else {
          sendToWebView({ __t3Plugin: 1, type: "callResult", id: msgId, error: errorTextOf(res) });
        }
      });
      return;
    }

    if (msgType === "hostAction") {
      const action = String(msg.action ?? "");
      const payload = (msg.payload ?? {}) as Record<string, unknown>;
      if (action === "openThread") {
        const threadId = typeof payload.threadId === "string" ? payload.threadId.trim() : "";
        if (!threadId) {
          sendToWebView({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msgId,
            error: "threadId is required",
          });
          return;
        }
        const targetEnvId =
          typeof payload.environmentId === "string" && payload.environmentId.trim()
            ? payload.environmentId.trim()
            : route.params.environmentId;
        navigation.navigate("Thread", {
          environmentId: targetEnvId,
          threadId,
        });
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "openPlugin") {
        const nextPluginId =
          typeof payload.pluginId === "string" && payload.pluginId.trim()
            ? payload.pluginId.trim()
            : "";
        if (!nextPluginId) {
          sendToWebView({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msgId,
            error: "pluginId is required",
          });
          return;
        }
        const nextPageId =
          typeof payload.pageId === "string" && payload.pageId.trim()
            ? payload.pageId.trim()
            : undefined;
        const routePath = normalizeRoutePath(payload.path);
        const routeParams = normalizeRouteParams(payload.params);
        navigation.navigate("PluginPage", {
          environmentId: route.params.environmentId,
          pluginId: nextPluginId,
          ...(nextPageId ? { pageId: nextPageId } : {}),
          ...(routePath ? { routePath } : {}),
          ...(Object.keys(routeParams).length > 0 ? { routeParams } : {}),
        });
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "setDashboard") {
        const dashboardPage =
          typeof payload.dashboardPage === "string" ? payload.dashboardPage.trim() : "";
        const wikiPlugin = configs.get(envId)?.plugins?.find((p) => p.id === "wiki");
        const nextConfig = { ...(wikiPlugin?.config ?? {}), dashboardPage };
        void updatePluginConfig({
          environmentId: envId,
          input: { pluginId: PluginId.make("wiki"), config: nextConfig },
        }).then((res) => {
          if (res._tag === "Success") {
            sendToWebView({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msgId,
              result: { ok: true, dashboardPage },
            });
          } else {
            sendToWebView({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msgId,
              error: errorTextOf(res),
            });
          }
        });
        return;
      }
      if (action === "listWorkingSessions") {
        // Mobile falls back cleanly to workspace.overview.sessions on the server bridge.
        sendToWebView({
          __t3Plugin: 1,
          type: "hostActionResult",
          id: msgId,
          result: { supported: false },
        });
        return;
      }
      if (action === "addProject") {
        const workspaceRoot =
          typeof payload.workspaceRoot === "string" ? payload.workspaceRoot.trim() : "";
        if (!workspaceRoot) {
          sendToWebView({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msgId,
            error: "workspaceRoot is required",
          });
          return;
        }
        const existing = envProjects.find((p) => p.workspaceRoot === workspaceRoot);
        if (existing) {
          sendToWebView({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msgId,
            result: { ok: true, project: existing, created: false },
          });
          return;
        }
        const title =
          (typeof payload.title === "string" && payload.title.trim()) ||
          workspaceRoot.split(/[\\/]/).filter(Boolean).pop() ||
          "Project";
        const projectId = ProjectId.make(uuidv4());
        void createProject({
          environmentId: envId,
          input: { projectId, title, workspaceRoot },
        }).then((res) => {
          if (res._tag === "Success") {
            sendToWebView({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msgId,
              result: { ok: true, projectId, created: true },
            });
          } else {
            sendToWebView({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msgId,
              error: errorTextOf(res),
            });
          }
        });
        return;
      }
      if (action === "startThread") {
        const requestedProjectId =
          typeof payload.projectId === "string" ? payload.projectId.trim() : "";
        const proj = requestedProjectId
          ? envProjects.find((p) => p.id === requestedProjectId)
          : envProjects[0];
        if (!proj) {
          sendToWebView({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msgId,
            error: gt("No project available to start a thread."),
          });
          return;
        }
        const prompt = typeof payload.prompt === "string" ? payload.prompt : undefined;
        navigation.navigate("Thread", {
          draft: {
            requestId: uuidv4(),
            environmentId: route.params.environmentId,
            projectId: String(proj.id),
            title: proj.title,
          },
          ...(prompt === undefined ? {} : { prompt }),
        });
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "notify") {
        const message = typeof payload.message === "string" ? payload.message : "";
        if (payload.tone === "error" && message) {
          Dialog.alert(gt("Error"), message);
        }
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "openExternal") {
        const url = typeof payload.url === "string" ? payload.url.trim() : "";
        if (!/^(?:https?|mailto|tel):/i.test(url)) {
          sendToWebView({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msgId,
            error: gt("Only http, https, mailto, and tel URLs can be opened externally."),
          });
          return;
        }
        void tryOpenExternalUrl(url, "external-link");
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "saveFile") {
        const base64 = typeof payload.base64 === "string" ? payload.base64.replace(/\s+/g, "") : "";
        if (!base64 || base64.length > 20_000_000) {
          sendToWebView({
            __t3Plugin: 1,
            type: "hostActionResult",
            id: msgId,
            error: gt("Invalid or oversized file payload."),
          });
          return;
        }
        const rawName = typeof payload.filename === "string" ? payload.filename : "attachment";
        const name =
          rawName
            .split(/[\\/]/)
            .pop()
            ?.replace(/[\x00-\x1f\x7f<>:"|?*]/g, "_")
            .trim() || "attachment";
        const mimeType =
          typeof payload.mimeType === "string" && payload.mimeType.trim()
            ? payload.mimeType.trim()
            : "application/octet-stream";
        void shareGeneratedBase64Attachment({
          base64,
          attachment: { name, mimeType },
          signal: new AbortController().signal,
        })
          .then((ok) => {
            if (ok) {
              sendToWebView({
                __t3Plugin: 1,
                type: "hostActionResult",
                id: msgId,
                result: { ok: true },
              });
            } else {
              sendToWebView({
                __t3Plugin: 1,
                type: "hostActionResult",
                id: msgId,
                error: gt("Saving and sharing files is unavailable on this device."),
              });
            }
          })
          .catch((error: unknown) => {
            sendToWebView({
              __t3Plugin: 1,
              type: "hostActionResult",
              id: msgId,
              error: error instanceof Error ? error.message : gt("Could not save file."),
            });
          });
        return;
      }
      if (action === "cacheGet") {
        const cacheKey = typeof payload.key === "string" ? payload.key.trim() : "";
        const fullKey = `${route.params.environmentId}:${target.plugin.id}:${cacheKey}`;
        sendToWebView({
          __t3Plugin: 1,
          type: "hostActionResult",
          id: msgId,
          result: cacheKey && pluginKvMemoryCache.has(fullKey) ? pluginKvMemoryCache.get(fullKey) : null,
        });
        return;
      }
      if (action === "cacheSet") {
        const cacheKey = typeof payload.key === "string" ? payload.key.trim() : "";
        if (cacheKey) {
          const fullKey = `${route.params.environmentId}:${target.plugin.id}:${cacheKey}`;
          if (payload.value === undefined || payload.value === null) {
            pluginKvMemoryCache.delete(fullKey);
          } else {
            pluginKvMemoryCache.set(fullKey, payload.value);
          }
        }
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "setHeader") {
        setHeaderState({ key: requestKey, header: parsePluginHeader(payload) });
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "setBackState") {
        pluginHasOverlayRef.current = Boolean(payload.hasOverlay);
        syncCanGoBack();
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      if (action === "setRoute") {
        const nextPath = normalizeRoutePath(payload.path);
        const nextParams = normalizeRouteParams(payload.params);
        const nextRoute: PluginRouteState = { path: nextPath, params: nextParams };
        if (nextPath || Object.keys(nextParams).length > 0) {
          lastPluginRouteByKey.set(routeStorageKey, nextRoute);
        }
        routeHistoryRef.current = pushPluginRouteHistory(routeHistoryRef.current, nextRoute, {
          replace: Boolean(payload.replace),
        });
        syncCanGoBack();
        lastReportedRouteKeyRef.current = serializePluginRouteKey(nextRoute);
        sendToWebView({ __t3Plugin: 1, type: "hostActionResult", id: msgId, result: { ok: true } });
        return;
      }
      sendToWebView({
        __t3Plugin: 1,
        type: "hostActionResult",
        id: msgId,
        error: `Unsupported host action: ${action}`,
      });
    }
  };

  const handlePluginBack = (): boolean => {
    const step = resolvePluginBackStep({
      hasOverlay: pluginHasOverlayRef.current,
      routeStack: routeHistoryRef.current,
      webCanGoBack: webCanGoBackRef.current,
    });
    if (step.kind === "overlay") {
      sendToWebView({ __t3Plugin: 1, type: "back" });
      return true;
    }
    if (step.kind === "route") {
      routeHistoryRef.current = step.stack;
      lastReportedRouteKeyRef.current = serializePluginRouteKey(step.previous);
      if (routeStorageKey) {
        if (step.previous.path || Object.keys(step.previous.params).length > 0) {
          lastPluginRouteByKey.set(routeStorageKey, step.previous);
        } else {
          lastPluginRouteByKey.delete(routeStorageKey);
        }
      }
      syncCanGoBack();
      sendToWebView({ __t3Plugin: 1, type: "route", route: step.previous });
      return true;
    }
    if (step.kind === "webview") {
      webViewRef.current?.goBack();
      return true;
    }
    return false;
  };

  useHardwareBack(Platform.OS === "android" && canGoBackInPlugin, () => handlePluginBack());
  usePreventRemove(Platform.OS !== "android" && canGoBackInPlugin, ({ data }) => {
    if (!handlePluginBack()) {
      navigation.dispatch(data.action);
      return;
    }
    if (data.action.type !== "GO_BACK" && data.action.type !== "POP") {
      navigation.dispatch(data.action);
    }
  });

  const fallbackTitle = route.params.title ?? target?.page.title ?? target?.plugin.name ?? gt("Plugin");
  const activeHeader = headerState?.key === requestKey ? headerState.header : null;
  const headerTitle = activeHeader?.title || fallbackTitle;
  const headerSubtitle = activeHeader?.subtitle ?? null;
  const headerActions = activeHeader?.actions ?? [];
  const directItems: PluginHeaderAction[] = [];
  const overflowSource: PluginHeaderAction[] = [];
  for (const item of headerActions) {
    if (!item.overflow && directItems.length < 2) {
      directItems.push(item);
    } else {
      overflowSource.push(item);
    }
  }
  const dispatchHeaderAction = (actionId: string) => {
    sendToWebView({ __t3Plugin: 1, type: "headerAction", actionId });
  };
  const primaryActions: AppBarAction[] = directItems.map((item) => ({
    accessibilityLabel: item.label,
    icon: item.icon,
    disabled: item.disabled,
    selected: item.selected,
    destructive: item.destructive,
    onPress: () => dispatchHeaderAction(item.id),
  }));
  const overflowItems: AppBarMenuItem[] = overflowSource.map((item) => ({
    id: item.id,
    title: item.label,
    icon: item.icon,
    disabled: item.disabled,
    selected: item.selected,
    destructive: item.destructive,
    onPress: () => dispatchHeaderAction(item.id),
  }));
  const overflowMenus: AppBarMenu[] | undefined =
    overflowItems.length > 0
      ? [{ title: gt("More actions"), icon: "ellipsis", items: overflowItems }]
      : undefined;
  const currentError = loadError?.key === requestKey ? loadError.message : null;
  const cachedHtml =
    requestKey && target?.plugin.enabled ? pluginHtmlMemoryCache.get(requestKey) ?? null : null;
  const html = loaded?.key === requestKey ? loaded.html : (cachedHtml?.html ?? null);
  const webViewSource = useMemo(() => (html === null ? null : { html }), [html]);

  return (
    <View className="flex-1 bg-screen">
      <AppBar
        title={headerTitle}
        subtitle={headerSubtitle}
        guardBack={canGoBackInPlugin}
        onBack={() => {
          if (!handlePluginBack()) navigation.goBack();
        }}
        actions={primaryActions.length > 0 ? primaryActions : undefined}
        menus={overflowMenus}
      />
      {!target ? (
        <View className="flex-1 items-center justify-center gap-2 px-6">
          <Text className="text-base font-medium text-foreground">
            <T>Plugin not found</T>
          </Text>
          <Text className="text-center text-sm text-muted">
            <T>Check Settings → Plugins to verify this plugin is installed and enabled.</T>
          </Text>
        </View>
      ) : !target.plugin.enabled ? (
        <View className="flex-1 items-center justify-center gap-2 px-6">
          <Text className="text-base font-medium text-foreground">
            <T>This plugin is disabled</T>
          </Text>
          <Text className="text-center text-sm text-muted">
            <T>Enable it in Settings → Plugins to open this page.</T>
          </Text>
        </View>
      ) : currentError ? (
        <View className="flex-1 items-center justify-center gap-2 px-6">
          <Text className="text-base font-medium text-danger">{gt("Failed to load page")}</Text>
          <Text className="text-center text-sm text-muted">{currentError}</Text>
        </View>
      ) : webViewSource === null ? (
        <View className="flex-1 items-center justify-center">
          <AppActivityIndicator />
        </View>
      ) : (
        <View className="flex-1" style={{ paddingBottom: insets.bottom }}>
          <WebView<object>
            ref={webViewRef}
            source={webViewSource}
            originWhitelist={["*"]}
            javaScriptEnabled
            domStorageEnabled={false}
            setSupportMultipleWindows={false}
            onShouldStartLoadWithRequest={(request) => {
              if (/^(?:https?|mailto|tel):/i.test(request.url)) {
                void tryOpenExternalUrl(request.url, "external-link");
                return false;
              }
              return true;
            }}
            onOpenWindow={(event) => {
              const targetUrl = event.nativeEvent.targetUrl;
              if (/^(?:https?|mailto|tel):/i.test(targetUrl)) {
                void tryOpenExternalUrl(targetUrl, "external-link");
              }
            }}
            injectedJavaScriptBeforeContentLoaded="window.__t3PluginNativeHeader = true; true;"
            onNavigationStateChange={(nav) => {
              webCanGoBackRef.current = Boolean(nav.canGoBack);
              syncCanGoBack();
            }}
            onMessage={handleMessage}
            style={{ flex: 1, backgroundColor: "transparent" }}
          />
        </View>
      )}
    </View>
  );
}
