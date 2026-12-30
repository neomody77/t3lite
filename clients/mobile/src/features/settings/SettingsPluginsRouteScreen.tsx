import {
  squashAtomCommandFailure,
  type AtomCommandResult,
} from "@t3tools/client-runtime/state/runtime";
import type { EnvironmentId, PluginAuditRecord, PluginId, PluginSummary } from "@t3tools/contracts";
import { useAtomValue } from "@effect/atom-react";
import { type StaticScreenProps, useNavigation } from "@react-navigation/native";
import { AsyncResult } from "effect/reactivity";
import { T, useGT } from "gt-react-native";
import { useState } from "react";
import { TextInput, View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { AppText as Text } from "../../components/ui/AppText";
import { Button } from "../../components/ui/Button";
import * as Dialog from "../../components/ui/Dialog";
import { ListRow } from "../../components/ui/ListRow";
import { ListToggleRow } from "../../components/ui/ListToggleRow";
import { ScreenScrollView as ScrollView } from "../../components/ui/ScreenScrollView";
import {
  isPluginShortcutPinned,
  resolveMobilePluginIcon,
  togglePluginShortcut,
} from "../plugins/pluginShortcuts";
import { mobilePreferencesAtom, saveMobilePreferences } from "../../state/preferences";
import { environmentServerConfigsAtom, serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";
import { SettingsScreen } from "./components/SettingsScreen";
import { SettingsSection } from "./components/SettingsSection";

function failureMessage(result: AtomCommandResult<unknown, unknown>) {
  if (result._tag === "Success") return "";
  const err = squashAtomCommandFailure(result);
  return err instanceof Error && err.message.trim() ? err.message : "Operation failed.";
}

function PluginMobileCard(props: {
  readonly environmentId: EnvironmentId;
  readonly plugin: PluginSummary;
}) {
  const gt = useGT();
  const navigation = useNavigation();
  const setEnabled = useAtomCommand(serverEnvironment.setPluginEnabled, { reportFailure: false });
  const updateConfig = useAtomCommand(serverEnvironment.updatePluginConfig, { reportFailure: false });
  const preferences = useAtomValue(mobilePreferencesAtom);
  const savePreferences = useAtomCommand(saveMobilePreferences, { reportFailure: false });
  const pinnedShortcuts = AsyncResult.isSuccess(preferences)
    ? preferences.value.pinnedPluginShortcuts
    : undefined;
  const shortcutPinned = isPluginShortcutPinned(props.plugin.id, pinnedShortcuts);
  const [draft, setDraft] = useState<Record<string, unknown>>(() => ({ ...props.plugin.config }));
  const [saving, setSaving] = useState(false);

  const handleToggle = async (enabled: boolean) => {
    const res = await setEnabled({
      environmentId: props.environmentId,
      input: { pluginId: props.plugin.id as PluginId, enabled },
    });
    if (res._tag !== "Success") {
      Dialog.alert(gt("Error"), failureMessage(res));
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
    if (res._tag !== "Success") {
      Dialog.alert(gt("Error"), failureMessage(res));
    }
  };

  const descriptionParts = [`v${props.plugin.version}`, props.plugin.status];
  if (props.plugin.agentMode === "skill") {
    descriptionParts.push("Skill");
  } else if (
    props.plugin.hasMcp &&
    props.plugin.mcpServerName &&
    props.plugin.agentMode !== "off"
  ) {
    descriptionParts.push(`MCP: ${props.plugin.mcpServerName}`);
  }

  return (
    <SettingsSection title={props.plugin.name}>
      <ListToggleRow
        icon="square.grid.2x2"
        label={gt("Enabled")}
        description={descriptionParts.join(" · ")}
        value={props.plugin.enabled}
        onValueChange={(next) => void handleToggle(next)}
      />
      {props.plugin.enabled && props.plugin.sidebarPages.length > 0
        ? props.plugin.sidebarPages.map((page) => (
            <ListRow
              key={page.id}
              icon={resolveMobilePluginIcon(page.icon)}
              label={page.title}
              description={gt("Open plugin page")}
              onPress={() =>
                navigation.navigate("PluginPage", {
                  environmentId: String(props.environmentId),
                  pluginId: props.plugin.id,
                  pageId: page.id,
                  title: page.title,
                })
              }
            />
          ))
        : null}
      {props.plugin.sidebarPages.length > 0 ? (
        <ListToggleRow
          icon="pin"
          label={gt("Bottom-left shortcut")}
          description={gt("Show in bottom-left quick access bar")}
          value={shortcutPinned}
          onValueChange={() => {
            void savePreferences({
              transform: (current) => ({
                pinnedPluginShortcuts: togglePluginShortcut(
                  props.plugin.id,
                  current.pinnedPluginShortcuts,
                ),
              }),
            });
          }}
        />
      ) : null}
      {props.plugin.settingsSchema.map((field) => {
        const rawVal = draft[field.key] ?? props.plugin.config[field.key] ?? field.default;
        if (field.type === "boolean") {
          return (
            <ListToggleRow
              key={field.key}
              icon="gearshape"
              label={field.label}
              description={field.description}
              value={Boolean(rawVal)}
              onValueChange={(next) => setDraft((prev) => ({ ...prev, [field.key]: next }))}
            />
          );
        }
        const stringVal = Array.isArray(rawVal)
          ? rawVal.join(", ")
          : typeof rawVal === "string"
            ? rawVal
            : "";
        return (
          <View key={field.key} className="gap-1.5 bg-grouped-card px-4 py-3">
            <Text className="text-sm font-medium text-foreground">{field.label}</Text>
            {field.description ? (
              <Text className="text-xs text-muted">{field.description}</Text>
            ) : null}
            <TextInput
              value={stringVal}
              placeholder={field.placeholder}
              onChangeText={(text) => setDraft((prev) => ({ ...prev, [field.key]: text }))}
              autoCapitalize="none"
              autoCorrect={false}
              className="mt-1 rounded-lg border border-border bg-input px-3 py-2 text-sm text-foreground"
            />
          </View>
        );
      })}
      {props.plugin.settingsSchema.length > 0 ? (
        <View className="bg-grouped-card px-4 py-3">
          <Button
            label={saving ? gt("Saving…") : gt("Save")}
            disabled={saving}
            onPress={() => void handleSave()}
          />
        </View>
      ) : null}
      {props.plugin.error ? (
        <View className="bg-grouped-card px-4 py-2">
          <Text className="text-xs text-danger">{props.plugin.error}</Text>
        </View>
      ) : null}
    </SettingsSection>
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

function PluginAuditMobileSection(props: {
  readonly environmentId: EnvironmentId;
  readonly label: string;
  readonly pluginId?: string;
}) {
  const gt = useGT();
  const listAudit = useAtomCommand(serverEnvironment.listPluginAudit, { reportFailure: false });
  const [expanded, setExpanded] = useState(false);
  const [records, setRecords] = useState<ReadonlyArray<PluginAuditRecord>>([]);
  const [loading, setLoading] = useState(false);

  const load = async () => {
    setLoading(true);
    const res = await listAudit({
      environmentId: props.environmentId,
      input: {
        limit: 30,
        ...(props.pluginId ? { pluginId: props.pluginId as PluginId } : {}),
      },
    });
    setLoading(false);
    if (res._tag === "Success") {
      setRecords(res.value.records);
    }
  };

  return (
    <SettingsSection title={gt("Audit Log · {env}", { env: props.label })}>
      <ListRow
        icon="doc.text"
        label={expanded ? gt("Hide audit log") : gt("Show audit log")}
        onPress={() => {
          const next = !expanded;
          setExpanded(next);
          if (next) void load();
        }}
      />
      {expanded ? (
        <>
          <View className="bg-grouped-card px-4 py-2.5">
            <Button
              label={loading ? gt("Refreshing…") : gt("Refresh")}
              disabled={loading}
              onPress={() => void load()}
            />
          </View>
          {records.length === 0 ? (
            <View className="bg-grouped-card px-4 py-3">
              <Text className="text-xs text-muted">
                {loading ? <T>Loading audit records…</T> : <T>No audit records yet.</T>}
              </Text>
            </View>
          ) : (
            records.map((rec) => {
              const meta = [
                formatAuditTime(rec.timestamp),
                rec.channel,
                rec.actorType,
                rec.status,
                `${rec.durationMs}ms`,
              ].join(" · ");
              return (
                <View key={rec.id} className="gap-0.5 bg-grouped-card px-4 py-2.5">
                  <Text className="text-xs font-medium text-foreground">
                    {rec.pluginId || "host"}: {rec.action}
                  </Text>
                  <Text className="text-[11px] text-muted">{meta}</Text>
                  {rec.error ? <Text className="text-[11px] text-danger">{rec.error}</Text> : null}
                </View>
              );
            })
          )}
        </>
      ) : null}
    </SettingsSection>
  );
}

export function SettingsPluginsRouteScreen() {
  const gt = useGT();
  const navigation = useNavigation();
  const insets = useSafeAreaInsets();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const reloadPlugins = useAtomCommand(serverEnvironment.reloadPlugins, { reportFailure: false });
  const [reloading, setReloading] = useState(false);
  const entries = [...configs.entries()];

  const handleReloadAll = async () => {
    setReloading(true);
    for (const [environmentId] of entries) {
      const res = await reloadPlugins({ environmentId, input: {} });
      if (res._tag !== "Success") {
        Dialog.alert(gt("Error"), failureMessage(res));
        break;
      }
    }
    setReloading(false);
  };

  return (
    <SettingsScreen
      title={gt("Plugins")}
      actions={
        entries.length > 0
          ? [
              {
                accessibilityLabel: gt("Reload plugins"),
                icon: "arrow.clockwise",
                loading: reloading,
                onPress: () => void handleReloadAll(),
              },
            ]
          : undefined
      }
    >
      <ScrollView
        contentInsetAdjustmentBehavior="automatic"
        className="flex-1 bg-screen"
        contentContainerClassName="gap-4 px-5 pt-4"
        contentContainerStyle={{ paddingBottom: Math.max(insets.bottom, 24) }}
      >
        {entries.length === 0 ? (
          <View className="py-8">
            <Text className="text-center text-sm text-muted">
              <T>Connect to an environment to manage plugins.</T>
            </Text>
          </View>
        ) : (
          entries.flatMap(([environmentId, config]) => {
            const plugins = config.plugins ?? [];
            const label = config.environment.label || String(environmentId);
            return [
              <SettingsSection key={`list-${environmentId}`} title={label}>
                {plugins.length === 0 ? (
                  <View className="bg-grouped-card px-4 py-3">
                    <Text className="text-sm text-muted">
                      <T>No plugins installed.</T>
                    </Text>
                  </View>
                ) : (
                  plugins.map((plugin) => {
                    const summaryParts = [
                      plugin.enabled ? gt("Enabled") : gt("Disabled"),
                      `v${plugin.version}`,
                    ];
                    if (plugin.error) summaryParts.push(plugin.error);
                    else if (plugin.agentMode === "skill") {
                      summaryParts.push("Skill");
                    } else if (
                      plugin.hasMcp &&
                      plugin.mcpServerName &&
                      plugin.agentMode !== "off"
                    ) {
                      summaryParts.push(`MCP: ${plugin.mcpServerName}`);
                    }
                    return (
                      <ListRow
                        key={`${environmentId}:${plugin.id}`}
                        icon={resolveMobilePluginIcon(plugin.sidebarPages[0]?.icon)}
                        label={plugin.name}
                        description={summaryParts.join(" · ")}
                        descriptionError={Boolean(plugin.error)}
                        onPress={() =>
                          navigation.navigate("SettingsPluginDetail", {
                            environmentId: String(environmentId),
                            pluginId: plugin.id,
                          })
                        }
                      />
                    );
                  })
                )}
              </SettingsSection>,
              <PluginAuditMobileSection
                key={`audit-${environmentId}`}
                environmentId={environmentId}
                label={label}
              />,
            ];
          })
        )}
      </ScrollView>
    </SettingsScreen>
  );
}

type PluginDetailProps = StaticScreenProps<{
  readonly environmentId: string;
  readonly pluginId: string;
}>;

export function SettingsPluginDetailRouteScreen({ route }: PluginDetailProps) {
  const gt = useGT();
  const insets = useSafeAreaInsets();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const { environmentId: rawEnvironmentId, pluginId } = route.params;
  const entry = [...configs.entries()].find(
    ([candidateEnvId]) => String(candidateEnvId) === rawEnvironmentId,
  );
  const plugin = entry
    ? (entry[1].plugins ?? []).find((candidate) => candidate.id === pluginId)
    : undefined;

  return (
    <SettingsScreen title={plugin?.name ?? gt("Plugin")}>
      <ScrollView
        contentInsetAdjustmentBehavior="automatic"
        className="flex-1 bg-screen"
        contentContainerClassName="gap-4 px-5 pt-4"
        contentContainerStyle={{ paddingBottom: Math.max(insets.bottom, 24) }}
      >
        {!entry || !plugin ? (
          <View className="py-8">
            <Text className="text-center text-sm text-muted">
              <T>Plugin not found.</T>
            </Text>
          </View>
        ) : (
          <>
            <PluginMobileCard
              key={`${entry[0]}:${plugin.id}`}
              environmentId={entry[0]}
              plugin={plugin}
            />
            <PluginAuditMobileSection
              environmentId={entry[0]}
              label={plugin.name}
              pluginId={plugin.id}
            />
          </>
        )}
      </ScrollView>
    </SettingsScreen>
  );
}
