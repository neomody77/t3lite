import { useNavigation } from "@react-navigation/native";
import { AuthSettingsWriteScope, type ServerSettingsPatch } from "@t3tools/contracts";
import { T, useGT } from "gt-react-native";
import { useMemo } from "react";

import { AppText as Text } from "../../components/ui/AppText";
import { buildModelOptions, groupByProvider } from "../../lib/modelOptions";
import { resolveProviderOptionDescriptors } from "../../lib/providerOptions";
import { useEnvironmentServerConfig } from "../../state/entities";
import { useEnvironmentsWithScope } from "../../state/session";
import { ThreadSettingsPickerScreen } from "../threads/ThreadSettingsSheet";
import { SettingsScreen } from "./components/SettingsScreen";
import { useSettingsEnvironmentFilter } from "./settings-environment-filter";
import {
  managedSettingReason,
  planMobileScopedSettingsPatch,
  resolveMobileSettingsTargets,
  uniformDefaultModelSelection,
  uniformMobileSetting,
} from "./settings-scoped-server";
import { useSettingsWriter } from "./useSettingsWriter";

export function SettingsDefaultModelPickerRouteScreen() {
  const gt = useGT();
  const navigation = useNavigation();
  const { selectedTargets, projectGroups, selectedProjectKey } = useSettingsEnvironmentFilter();
  const selectedProject = projectGroups.find((group) => group.key === selectedProjectKey);
  const projectSelected = selectedProjectKey !== null;
  const targets = resolveMobileSettingsTargets(
    selectedTargets,
    projectSelected ? (selectedProject?.members.map((member) => member.project) ?? []) : null,
  );
  const writableEnvironments = useEnvironmentsWithScope(selectedTargets, AuthSettingsWriteScope);
  const canWrite =
    selectedTargets.length > 0 &&
    selectedTargets.every((target) => writableEnvironments.has(target.environmentId)) &&
    managedSettingReason(targets, ["defaultModelSelection"]) === undefined;
  const writeSettings = useSettingsWriter();
  const reference = targets[0] ?? null;
  const { value: selectedModel } = uniformDefaultModelSelection(targets);
  const config = useEnvironmentServerConfig(reference?.environment.environmentId ?? null);
  const projectId = reference?.projectId ?? null;

  const models = useMemo(
    () => buildModelOptions(config, selectedModel, undefined, projectId),
    [config, selectedModel, projectId],
  );
  const providerGroups = useMemo(() => groupByProvider(models), [models]);
  const selectedOption = models.find(
    (option) =>
      option.selection.instanceId === selectedModel?.instanceId &&
      option.selection.model === selectedModel.model,
  );
  const optionDescriptors = useMemo(
    () =>
      resolveProviderOptionDescriptors({
        capabilities: selectedOption?.capabilities,
        selections: selectedModel?.options,
      }),
    [selectedOption?.capabilities, selectedModel?.options],
  );

  if (!reference) {
    return (
      <SettingsScreen title={gt("Default model")}>
        <Text className="p-5 text-base text-foreground-muted">
          <T>Select a connected environment first.</T>
        </Text>
      </SettingsScreen>
    );
  }

  const write = (patch: ServerSettingsPatch) => {
    if (!canWrite) return;
    const writes = planMobileScopedSettingsPatch(targets, projectSelected, patch);
    if (writes.length === 0) return;
    void writeSettings(targets, writes);
  };

  const runtimeMode =
    uniformMobileSetting(targets, "defaultRuntimeMode") ?? reference.settings.defaultRuntimeMode;

  return (
    <ThreadSettingsPickerScreen
      environmentId={reference.environment.environmentId}
      projectId={projectId}
      cwd={null}
      providerGroups={providerGroups}
      selectedModel={selectedModel}
      prompt=""
      onPromptChange={() => {}}
      onSelectModel={(option) => write({ defaultModelSelection: option.selection })}
      optionDescriptors={optionDescriptors}
      onUpdateOptionSelections={(options) => {
        if (!selectedModel) return;
        write({ defaultModelSelection: { ...selectedModel, options } });
      }}
      runtimeMode={runtimeMode}
      onUpdateRuntimeMode={(nextMode) => write({ defaultRuntimeMode: nextMode })}
      onClose={() => navigation.goBack()}
    />
  );
}
