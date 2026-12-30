import {
  squashAtomCommandFailure,
  type AtomCommandResult,
} from "@t3tools/client-runtime/state/runtime";
import type { EnvironmentId, PluginAuditRecord, PluginId, PluginSummary } from "@t3tools/contracts";
import { useAtomValue } from "@effect/atom-react";
import { useNavigate } from "@tanstack/react-router";
import { T, useGT } from "gt-react";
import {
  ArrowLeftIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  ExternalLinkIcon,
  RefreshCwIcon,
} from "lucide-react";
import { useState } from "react";

import { updateClientSettings, useClientSettings } from "../../hooks/useSettings";
import { environmentServerConfigsAtom, serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";
import { resolvePluginIcon } from "../plugins/pluginIcons";
import { Badge } from "../ui/badge";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { Switch } from "../ui/switch";
import { toastManager } from "../ui/toast";
import { SettingsPageContainer, SettingsRow, SettingsSection } from "./settingsLayout";

function failureMessage(result: AtomCommandResult<unknown, unknown>) {
  if (result._tag === "Success") return "";
  const err = squashAtomCommandFailure(result);
  return err instanceof Error && err.message.trim() ? err.message : "Operation failed.";
}

function PluginListRow(props: {
  readonly environmentId: EnvironmentId;
  readonly plugin: PluginSummary;
  readonly onSelect: () => void;
}) {
  const setEnabled = useAtomCommand(serverEnvironment.setPluginEnabled, { reportFailure: false });
  const [toggling, setToggling] = useState(false);
  const Icon = resolvePluginIcon(props.plugin.sidebarPages[0]?.icon);

  const handleToggle = async (enabled: boolean) => {
    setToggling(true);
    const res = await setEnabled({
      environmentId: props.environmentId,
      input: { pluginId: props.plugin.id as PluginId, enabled },
    });
    setToggling(false);
    if (res._tag !== "Success") {
      toastManager.add({ type: "error", title: failureMessage(res) });
    }
  };

  return (
    <div
      role="button"
      tabIndex={0}
      onClick={props.onSelect}
      onKeyDown={(event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          props.onSelect();
        }
      }}
      className="flex cursor-pointer items-center gap-3 px-3 py-3 text-left transition-colors hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring sm:px-4"
    >
      <Icon className="size-4 shrink-0 text-muted-foreground" />
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium text-foreground">{props.plugin.name}</span>
          <span className="text-xs text-muted-foreground">v{props.plugin.version}</span>
          <Badge variant={props.plugin.status === "error" ? "error" : "secondary"}>
            {props.plugin.status}
          </Badge>
          {props.plugin.agentMode === "skill" ? (
            <Badge variant="outline">Skill</Badge>
          ) : props.plugin.hasMcp &&
            props.plugin.mcpServerName &&
            props.plugin.agentMode !== "off" ? (
            <Badge variant="outline">MCP: {props.plugin.mcpServerName}</Badge>
          ) : null}
        </div>
        {props.plugin.error ? (
          <p className="mt-0.5 truncate text-xs text-destructive">{props.plugin.error}</p>
        ) : props.plugin.description ? (
          <p className="mt-0.5 truncate text-xs text-muted-foreground">{props.plugin.description}</p>
        ) : null}
      </div>
      <div
        className="flex shrink-0 items-center gap-2"
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => event.stopPropagation()}
      >
        <Switch
          checked={props.plugin.enabled}
          disabled={toggling}
          aria-label={props.plugin.name}
          onCheckedChange={(checked) => void handleToggle(checked)}
        />
      </div>
      <ChevronRightIcon className="size-4 shrink-0 text-muted-foreground" />
    </div>
  );
}

function PluginDetailView(props: {
  readonly environmentId: EnvironmentId;
  readonly environmentLabel: string;
  readonly plugin: PluginSummary;
  readonly multipleEnvs: boolean;
  readonly onBack: () => void;
}) {
  const gt = useGT();
  const navigate = useNavigate();
  const setEnabled = useAtomCommand(serverEnvironment.setPluginEnabled, { reportFailure: false });
  const updateConfig = useAtomCommand(serverEnvironment.updatePluginConfig, { reportFailure: false });
  const [draft, setDraft] = useState<Record<string, unknown>>(() => ({ ...props.plugin.config }));
  const [saving, setSaving] = useState(false);
  const [toggling, setToggling] = useState(false);
  const hiddenSidebarPluginIds = useClientSettings((s) => s.hiddenSidebarPluginIds);
  const showInShortcutBar = !hiddenSidebarPluginIds.includes(props.plugin.id);
  const Icon = resolvePluginIcon(props.plugin.sidebarPages[0]?.icon);

  const handleShortcutToggle = (show: boolean) => {
    const next = new Set(hiddenSidebarPluginIds);
    if (show) next.delete(props.plugin.id);
    else next.add(props.plugin.id);
    void updateClientSettings({ hiddenSidebarPluginIds: [...next] });
  };

  const handleToggle = async (enabled: boolean) => {
    setToggling(true);
    const res = await setEnabled({
      environmentId: props.environmentId,
      input: { pluginId: props.plugin.id as PluginId, enabled },
    });
    setToggling(false);
    if (res._tag !== "Success") {
      toastManager.add({ type: "error", title: failureMessage(res) });
    }
  };

  const handleSave = async () => {
    setSaving(true);
    const normalized: Record<string, unknown> = { ...draft };
    for (const field of props.plugin.settingsSchema) {
      if (field.type === "stringList") {
        const val = normalized[field.key];
        if (typeof val === "string") {
          normalized[field.key] = val
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean);
        }
      }
    }
    const res = await updateConfig({
      environmentId: props.environmentId,
      input: { pluginId: props.plugin.id as PluginId, config: normalized },
    });
    setSaving(false);
    if (res._tag === "Success") {
      toastManager.add({ type: "success", title: gt("Saved plugin settings") });
    } else {
      toastManager.add({ type: "error", title: failureMessage(res) });
    }
  };

  return (
    <>
      <div className="space-y-4">
        <div>
          <Button size="sm" variant="ghost" onClick={props.onBack}>
            <ArrowLeftIcon className="size-3.5" />
            <T>Plugins</T>
          </Button>
        </div>

        <div className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-border/60 bg-card/40 p-4">
          <div className="flex min-w-0 items-start gap-3">
            <Icon className="mt-0.5 size-5 shrink-0 text-muted-foreground" />
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-base font-semibold text-foreground">{props.plugin.name}</h2>
                <span className="text-xs text-muted-foreground">v{props.plugin.version}</span>
                <Badge variant={props.plugin.status === "error" ? "error" : "secondary"}>
                  {props.plugin.status}
                </Badge>
                {props.plugin.agentMode === "skill" ? (
                  <Badge variant="outline">Skill</Badge>
                ) : props.plugin.hasMcp &&
                  props.plugin.mcpServerName &&
                  props.plugin.agentMode !== "off" ? (
                  <Badge variant="outline">MCP: {props.plugin.mcpServerName}</Badge>
                ) : null}
              </div>
              <p className="mt-1 text-xs text-muted-foreground">
                {props.environmentLabel} · {props.plugin.id}
              </p>
              {props.plugin.description ? (
                <p className="mt-1.5 text-sm text-muted-foreground">{props.plugin.description}</p>
              ) : null}
              {props.plugin.error ? (
                <p className="mt-1.5 text-xs text-destructive">{props.plugin.error}</p>
              ) : null}
            </div>
          </div>
          <div className="flex items-center gap-2">
            {props.plugin.enabled && props.plugin.sidebarPages.length > 0 ? (
              <Button
                size="sm"
                variant="outline"
                onClick={() => {
                  const page = props.plugin.sidebarPages[0]!;
                  void navigate({
                    to: "/plugins/$pluginId",
                    params: { pluginId: props.plugin.id },
                    search: {
                      ...(props.multipleEnvs ? { env: props.environmentId } : {}),
                      ...(page.id === props.plugin.id ? {} : { page: page.id }),
                    },
                  });
                }}
              >
                <ExternalLinkIcon className="size-3.5" />
                <T>Open</T>
              </Button>
            ) : null}
            <Switch
              checked={props.plugin.enabled}
              disabled={toggling}
              aria-label={gt("Enabled")}
              onCheckedChange={(checked) => void handleToggle(checked)}
            />
          </div>
        </div>
      </div>

      {props.plugin.sidebarPages.length > 0 ? (
        <SettingsSection title={gt("General")}>
          <SettingsRow
            title={gt("Show in bottom-left shortcut bar")}
            description={gt("Pin a quick-access icon for this plugin in the sidebar footer.")}
            control={
              <Switch
                checked={showInShortcutBar}
                onCheckedChange={(checked) => handleShortcutToggle(checked)}
              />
            }
          />
        </SettingsSection>
      ) : null}

      {props.plugin.settingsSchema.length > 0 ? (
        <SettingsSection
          title={gt("Configuration")}
          headerAction={
            <Button size="sm" disabled={saving} onClick={() => void handleSave()}>
              <T>Save</T>
            </Button>
          }
        >
          {props.plugin.settingsSchema.map((field) => {
            const rawVal = draft[field.key] ?? props.plugin.config[field.key] ?? field.default;
            if (field.type === "boolean") {
              return (
                <SettingsRow
                  key={field.key}
                  title={field.label}
                  description={field.description}
                  control={
                    <Switch
                      checked={Boolean(rawVal)}
                      onCheckedChange={(checked) =>
                        setDraft((prev) => ({ ...prev, [field.key]: checked }))
                      }
                    />
                  }
                />
              );
            }
            const stringVal = Array.isArray(rawVal)
              ? rawVal.join(", ")
              : typeof rawVal === "string"
                ? rawVal
                : "";
            return (
              <SettingsRow
                key={field.key}
                title={field.label}
                description={field.description}
                control={
                  <Input
                    className="w-64"
                    value={stringVal}
                    placeholder={field.placeholder}
                    onChange={(event) =>
                      setDraft((prev) => ({
                        ...prev,
                        [field.key]: event.target.value,
                      }))
                    }
                  />
                }
              />
            );
          })}
        </SettingsSection>
      ) : null}

      <PluginAuditSection
        environmentId={props.environmentId}
        plugins={[props.plugin]}
        initialPluginId={props.plugin.id}
      />
    </>
  );
}

function formatAuditTime(ts: string): string {
  const date = new Date(ts);
  if (Number.isNaN(date.getTime())) return ts;
  return date.toLocaleString(undefined, {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

function formatAuditActor(rec: PluginAuditRecord): string {
  const parts: Array<string> = [rec.actorType];
  if (rec.actorLabel) parts.push(rec.actorLabel);
  else if (rec.actorId) parts.push(rec.actorId);
  return parts.join(" · ");
}

function PluginAuditSection(props: {
  readonly environmentId: EnvironmentId;
  readonly plugins: ReadonlyArray<PluginSummary>;
  readonly initialPluginId?: string;
}) {
  const gt = useGT();
  const listAudit = useAtomCommand(serverEnvironment.listPluginAudit, { reportFailure: false });
  const [open, setOpen] = useState(false);
  const [pluginFilter, setPluginFilter] = useState(props.initialPluginId ?? "");
  const [channelFilter, setChannelFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [queryText, setQueryText] = useState("");
  const [records, setRecords] = useState<ReadonlyArray<PluginAuditRecord>>([]);
  const [totalMatched, setTotalMatched] = useState(0);
  const [logFilePath, setLogFilePath] = useState("");
  const [loading, setLoading] = useState(false);
  const [errorText, setErrorText] = useState("");
  const [expandedId, setExpandedId] = useState<string | null>(null);

  const load = async (overrides?: {
    pluginId?: string;
    channel?: string;
    status?: string;
    query?: string;
  }) => {
    setLoading(true);
    setErrorText("");
    const nextPlugin = overrides?.pluginId ?? pluginFilter;
    const nextChannel = overrides?.channel ?? channelFilter;
    const nextStatus = overrides?.status ?? statusFilter;
    const nextQuery = overrides?.query ?? queryText;
    const input: {
      pluginId?: PluginId;
      channel?: string;
      status?: string;
      query?: string;
      limit: number;
    } = { limit: 100 };
    if (nextPlugin) input.pluginId = nextPlugin as PluginId;
    if (nextChannel) input.channel = nextChannel;
    if (nextStatus) input.status = nextStatus;
    if (nextQuery.trim()) input.query = nextQuery.trim();
    const res = await listAudit({ environmentId: props.environmentId, input });
    setLoading(false);
    if (res._tag === "Success") {
      setRecords(res.value.records);
      setTotalMatched(res.value.totalMatched);
      setLogFilePath(res.value.logFilePath);
    } else {
      setErrorText(failureMessage(res));
    }
  };

  const toggleOpen = () => {
    const next = !open;
    setOpen(next);
    if (next) void load();
  };

  return (
    <div className="space-y-3 rounded-xl border border-border/60 bg-card/40 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <button
          type="button"
          className="flex min-w-0 flex-1 items-center gap-2 text-left"
          onClick={toggleOpen}
        >
          {open ? (
            <ChevronDownIcon className="size-4 shrink-0 text-muted-foreground" />
          ) : (
            <ChevronRightIcon className="size-4 shrink-0 text-muted-foreground" />
          )}
          <div className="min-w-0">
            <div className="text-sm font-medium text-foreground">
              <T>Audit Log</T>
            </div>
            <p className="text-xs text-muted-foreground">
              <T>
                Records plugin RPC, MCP tool, host callback, scheduled, admin, and lifecycle events.
              </T>
            </p>
          </div>
        </button>
        {open ? (
          <Button size="sm" variant="outline" disabled={loading} onClick={() => void load()}>
            <RefreshCwIcon className="size-3.5" />
            <T>Refresh</T>
          </Button>
        ) : (
          <Button size="sm" variant="outline" onClick={toggleOpen}>
            <T>Show audit log</T>
          </Button>
        )}
      </div>

      {open ? (
        <>
          <div className="flex flex-wrap items-center gap-2">
            {props.initialPluginId ? null : (
              <select
                className="h-8 rounded-md border border-border bg-background px-2 text-xs text-foreground"
                value={pluginFilter}
                onChange={(e) => {
                  const value = e.target.value;
                  setPluginFilter(value);
                  void load({ pluginId: value });
                }}
              >
                <option value="">{gt("All plugins")}</option>
                {props.plugins.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.id})
                  </option>
                ))}
              </select>
            )}
            <select
              className="h-8 rounded-md border border-border bg-background px-2 text-xs text-foreground"
              value={channelFilter}
              onChange={(e) => {
                const value = e.target.value;
                setChannelFilter(value);
                void load({ channel: value });
              }}
            >
              <option value="">{gt("All channels")}</option>
              <option value="rpc">rpc</option>
              <option value="mcp">mcp</option>
              <option value="host">host</option>
              <option value="schedule">schedule</option>
              <option value="plugin">plugin</option>
              <option value="admin">admin</option>
              <option value="lifecycle">lifecycle</option>
            </select>
            <select
              className="h-8 rounded-md border border-border bg-background px-2 text-xs text-foreground"
              value={statusFilter}
              onChange={(e) => {
                const value = e.target.value;
                setStatusFilter(value);
                void load({ status: value });
              }}
            >
              <option value="">{gt("All statuses")}</option>
              <option value="ok">ok</option>
              <option value="error">error</option>
              <option value="timeout">timeout</option>
            </select>
            <Input
              className="w-52"
              value={queryText}
              placeholder={gt("Filter action, actor, error…")}
              onChange={(e) => {
                const value = e.target.value;
                setQueryText(value);
                void load({ query: value });
              }}
            />
          </div>

          {errorText ? <p className="text-xs text-destructive">{errorText}</p> : null}

          {records.length === 0 ? (
            <p className="py-4 text-center text-xs text-muted-foreground">
              {loading ? <T>Loading audit records…</T> : <T>No matching audit records yet.</T>}
            </p>
          ) : (
            <div className="divide-y divide-border overflow-hidden rounded-md border border-border">
              {records.map((rec) => {
                const expanded = expandedId === rec.id;
                return (
                  <div key={rec.id} className="bg-background/40">
                    <button
                      type="button"
                      className="flex w-full items-center gap-2 px-3 py-2 text-left text-xs hover:bg-muted/50"
                      onClick={() => setExpandedId(expanded ? null : rec.id)}
                    >
                      {expanded ? (
                        <ChevronDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
                      ) : (
                        <ChevronRightIcon className="size-3.5 shrink-0 text-muted-foreground" />
                      )}
                      <span className="w-28 shrink-0 font-mono text-2xs text-muted-foreground">
                        {formatAuditTime(rec.timestamp)}
                      </span>
                      <Badge variant="outline">{rec.channel}</Badge>
                      <span className="shrink-0 font-medium text-foreground">
                        {rec.pluginId || "host"}
                      </span>
                      <span className="min-w-0 flex-1 truncate font-mono text-foreground">
                        {rec.action}
                      </span>
                      <span className="hidden max-w-44 shrink-0 truncate text-muted-foreground sm:inline">
                        {formatAuditActor(rec)}
                      </span>
                      <Badge variant={rec.status === "ok" ? "secondary" : "error"}>
                        {rec.status}
                      </Badge>
                      <span className="w-14 shrink-0 text-right font-mono text-2xs text-muted-foreground">
                        {rec.durationMs}ms
                      </span>
                    </button>
                    {expanded ? (
                      <div className="space-y-2 border-t border-border bg-muted/20 px-4 py-2.5 text-2xs">
                        <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground">
                          <span>
                            actor: <code className="text-foreground">{formatAuditActor(rec)}</code>
                          </span>
                          {rec.threadId ? (
                            <span>
                              threadId: <code className="text-foreground">{rec.threadId}</code>
                            </span>
                          ) : null}
                          {rec.clientIp ? (
                            <span>
                              clientIp: <code className="text-foreground">{rec.clientIp}</code>
                            </span>
                          ) : null}
                          {rec.mcpServerName ? (
                            <span>
                              mcp: <code className="text-foreground">{rec.mcpServerName}</code>
                            </span>
                          ) : null}
                        </div>
                        {rec.error ? (
                          <div className="rounded border border-destructive/30 bg-destructive/10 p-2 font-mono text-destructive">
                            {rec.error}
                          </div>
                        ) : null}
                        {rec.paramsSummary !== undefined ? (
                          <div>
                            <div className="mb-1 text-muted-foreground">params</div>
                            <pre className="max-h-40 overflow-auto rounded border border-border bg-background p-2 font-mono text-2xs">
                              {JSON.stringify(rec.paramsSummary, null, 2)}
                            </pre>
                          </div>
                        ) : null}
                        {rec.resultSummary !== undefined ? (
                          <div>
                            <div className="mb-1 text-muted-foreground">result</div>
                            <pre className="max-h-40 overflow-auto rounded border border-border bg-background p-2 font-mono text-2xs">
                              {JSON.stringify(rec.resultSummary, null, 2)}
                            </pre>
                          </div>
                        ) : null}
                      </div>
                    ) : null}
                  </div>
                );
              })}
            </div>
          )}

          {logFilePath ? (
            <div className="flex flex-wrap items-center justify-between gap-2 text-2xs text-muted-foreground">
              <span className="truncate font-mono">{logFilePath}</span>
              <span>
                {records.length}/{totalMatched}
              </span>
            </div>
          ) : null}
        </>
      ) : null}
    </div>
  );
}

export function PluginsSettings(props: {
  readonly selectedPluginId?: string | undefined;
  readonly selectedEnvironmentId?: string | undefined;
  readonly onSelectPlugin?: (environmentId: EnvironmentId, pluginId: string) => void;
  readonly onBackToList?: () => void;
}) {
  const gt = useGT();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const reloadPlugins = useAtomCommand(serverEnvironment.reloadPlugins, { reportFailure: false });
  const [reloadingEnv, setReloadingEnv] = useState<string | null>(null);
  const [localSelection, setLocalSelection] = useState<{
    readonly environmentId: EnvironmentId;
    readonly pluginId: string;
  } | null>(null);
  const entries = [...configs.entries()];

  const activePluginId = props.onSelectPlugin
    ? props.selectedPluginId
    : localSelection?.pluginId;
  const activeEnvironmentId = props.onSelectPlugin
    ? props.selectedEnvironmentId
    : localSelection?.environmentId;

  const handleSelectPlugin = (environmentId: EnvironmentId, pluginId: string) => {
    if (props.onSelectPlugin) {
      props.onSelectPlugin(environmentId, pluginId);
    } else {
      setLocalSelection({ environmentId, pluginId });
    }
  };

  const handleBackToList = () => {
    if (props.onBackToList) {
      props.onBackToList();
    } else {
      setLocalSelection(null);
    }
  };

  const handleReload = async (environmentId: EnvironmentId) => {
    setReloadingEnv(environmentId);
    const res = await reloadPlugins({ environmentId, input: {} });
    setReloadingEnv(null);
    if (res._tag === "Success") {
      toastManager.add({ type: "success", title: gt("Plugins reloaded") });
    } else {
      toastManager.add({ type: "error", title: failureMessage(res) });
    }
  };

  if (activePluginId) {
    const preferredEntry = activeEnvironmentId
      ? entries.find(([environmentId]) => environmentId === activeEnvironmentId)
      : undefined;
    const matchEntry =
      preferredEntry &&
      (preferredEntry[1].plugins ?? []).some((candidate) => candidate.id === activePluginId)
        ? preferredEntry
        : entries.find(([, cfg]) =>
            (cfg.plugins ?? []).some((candidate) => candidate.id === activePluginId),
          );
    const matchPlugin = matchEntry
      ? (matchEntry[1].plugins ?? []).find((candidate) => candidate.id === activePluginId)
      : undefined;

    if (!matchEntry || !matchPlugin) {
      return (
        <SettingsPageContainer>
          <div className="space-y-4">
            <div>
              <Button size="sm" variant="ghost" onClick={handleBackToList}>
                <ArrowLeftIcon className="size-3.5" />
                <T>Plugins</T>
              </Button>
            </div>
            <SettingsSection title={gt("Plugin not found")}>
              <p className="px-3 py-4 text-sm text-muted-foreground sm:px-4">
                <T>This plugin is unavailable or the environment is disconnected.</T>
              </p>
            </SettingsSection>
          </div>
        </SettingsPageContainer>
      );
    }

    const [environmentId, config] = matchEntry;
    return (
      <SettingsPageContainer>
        <PluginDetailView
          key={`${environmentId}:${matchPlugin.id}`}
          environmentId={environmentId}
          environmentLabel={config.environment.label || environmentId}
          plugin={matchPlugin}
          multipleEnvs={
            entries.filter(([, cfg]) =>
              (cfg.plugins ?? []).some((candidate) => candidate.id === matchPlugin.id),
            ).length > 1
          }
          onBack={handleBackToList}
        />
      </SettingsPageContainer>
    );
  }

  return (
    <SettingsPageContainer>
      {entries.length === 0 ? (
        <SettingsSection title={gt("Plugins")}>
          <p className="px-3 py-4 text-sm text-muted-foreground sm:px-4">
            <T>Connect to an environment to manage installed plugins.</T>
          </p>
        </SettingsSection>
      ) : (
        entries.map(([environmentId, config]) => {
          const plugins = config.plugins ?? [];
          return (
            <div key={environmentId} className="space-y-3">
              <SettingsSection
                title={config.environment.label || environmentId}
                headerAction={
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={reloadingEnv === environmentId}
                    onClick={() => void handleReload(environmentId)}
                  >
                    <RefreshCwIcon className="size-3.5" />
                    <T>Reload plugins</T>
                  </Button>
                }
              >
                {plugins.length === 0 ? (
                  <p className="px-3 py-4 text-sm text-muted-foreground sm:px-4">
                    <T>No plugins installed in ~/.local/share/t3lite/plugins/.</T>
                  </p>
                ) : (
                  plugins.map((plugin) => (
                    <PluginListRow
                      key={`${environmentId}:${plugin.id}`}
                      environmentId={environmentId}
                      plugin={plugin}
                      onSelect={() => handleSelectPlugin(environmentId, plugin.id)}
                    />
                  ))
                )}
              </SettingsSection>
              <PluginAuditSection environmentId={environmentId} plugins={plugins} />
            </div>
          );
        })
      )}
    </SettingsPageContainer>
  );
}
