import {
  squashAtomCommandFailure,
  type AtomCommandResult,
} from "@t3tools/client-runtime/state/runtime";
import type { EnvironmentId, PluginId, PluginSummary } from "@t3tools/contracts";
import { useAtomValue } from "@effect/atom-react";
import { useNavigate } from "@tanstack/react-router";
import { T, useGT } from "gt-react";
import { RefreshCwIcon, ExternalLinkIcon } from "lucide-react";
import { useState } from "react";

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

function PluginCard(props: {
  readonly environmentId: EnvironmentId;
  readonly plugin: PluginSummary;
  readonly multipleEnvs: boolean;
}) {
  const gt = useGT();
  const navigate = useNavigate();
  const setEnabled = useAtomCommand(serverEnvironment.setPluginEnabled, { reportFailure: false });
  const updateConfig = useAtomCommand(serverEnvironment.updatePluginConfig, { reportFailure: false });
  const [draft, setDraft] = useState<Record<string, unknown>>(() => ({ ...props.plugin.config }));
  const [saving, setSaving] = useState(false);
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
    <div className="space-y-3 rounded-lg border border-border bg-card p-4">
      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 items-start gap-2.5">
          <Icon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm font-medium">{props.plugin.name}</span>
              <span className="text-xs text-muted-foreground">v{props.plugin.version}</span>
              <Badge variant={props.plugin.status === "error" ? "error" : "secondary"}>
                {props.plugin.status}
              </Badge>
              {props.plugin.hasMcp && props.plugin.mcpServerName ? (
                <Badge variant="outline">MCP: {props.plugin.mcpServerName}</Badge>
              ) : null}
            </div>
            {props.plugin.description ? (
              <p className="mt-1 text-xs text-muted-foreground">{props.plugin.description}</p>
            ) : null}
            {props.plugin.error ? (
              <p className="mt-1 text-xs text-destructive">{props.plugin.error}</p>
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
            onCheckedChange={(checked) => void handleToggle(checked)}
          />
        </div>
      </div>

      {props.plugin.settingsSchema.length > 0 ? (
        <div className="space-y-2 border-t border-border pt-3">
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
          <div className="flex justify-end pt-1">
            <Button size="sm" disabled={saving} onClick={() => void handleSave()}>
              <T>Save</T>
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

export function PluginsSettings() {
  const gt = useGT();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const reloadPlugins = useAtomCommand(serverEnvironment.reloadPlugins, { reportFailure: false });
  const [reloadingEnv, setReloadingEnv] = useState<string | null>(null);
  const entries = [...configs.entries()];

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

  return (
    <SettingsPageContainer>
      {entries.length === 0 ? (
        <SettingsSection title={gt("Plugins")}>
          <p className="text-sm text-muted-foreground">
            <T>Connect to an environment to manage installed plugins.</T>
          </p>
        </SettingsSection>
      ) : (
        entries.map(([environmentId, config]) => {
          const plugins = config.plugins ?? [];
          return (
            <SettingsSection
              key={environmentId}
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
                <p className="text-sm text-muted-foreground">
                  <T>No plugins installed in ~/.local/share/t3lite/plugins/.</T>
                </p>
              ) : (
                <div className="space-y-3">
                  {plugins.map((plugin) => (
                    <PluginCard
                      key={`${environmentId}:${plugin.id}`}
                      environmentId={environmentId}
                      plugin={plugin}
                      multipleEnvs={
                        entries.filter(([, cfg]) =>
                          (cfg.plugins ?? []).some((candidate) => candidate.id === plugin.id),
                        ).length > 1
                      }
                    />
                  ))}
                </div>
              )}
            </SettingsSection>
          );
        })
      )}
    </SettingsPageContainer>
  );
}
