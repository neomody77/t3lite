import { useAtomValue } from "@effect/atom-react";
import {
  squashAtomCommandFailure,
  type AtomCommandResult,
} from "@t3tools/client-runtime/state/runtime";
import type {
  EnvironmentId,
  LocalSkillCandidate,
  SkillDetail,
  SkillId,
  SkillSourceKind,
  SkillSummary,
} from "@t3tools/contracts";
import { type StaticScreenProps, useNavigation } from "@react-navigation/native";
import { T, useGT } from "gt-react-native";
import { useEffect, useState } from "react";
import { TextInput, View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { AppText as Text } from "../../components/ui/AppText";
import { Button } from "../../components/ui/Button";
import * as Dialog from "../../components/ui/Dialog";
import { ListRow } from "../../components/ui/ListRow";
import { ListRowLayout } from "../../components/ui/ListRowLayout";
import { ListToggleRow } from "../../components/ui/ListToggleRow";
import { ScreenScrollView as ScrollView } from "../../components/ui/ScreenScrollView";
import { environmentServerConfigsAtom, serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";
import { SettingsScreen } from "./components/SettingsScreen";
import { SettingsSection } from "./components/SettingsSection";

function failureMessage(result: AtomCommandResult<unknown, unknown>, fallback: string) {
  if (result._tag === "Success") return "";
  const err = squashAtomCommandFailure(result);
  return err instanceof Error && err.message.trim() ? err.message : fallback;
}

function sourceLabel(source: SkillSummary["source"], gt: ReturnType<typeof useGT>) {
  switch (source.kind) {
    case "git":
      return gt("Git");
    case "local":
      return gt("Local");
    default:
      return gt("Manual");
  }
}

function sourceOriginText(source: SkillSummary["source"]): string | null {
  if (source.kind === "git") {
    const parts = [source.url ?? ""];
    if (source.ref) parts.push(`#${source.ref}`);
    if (source.subpath) parts.push(`(${source.subpath})`);
    return parts.filter(Boolean).join(" ");
  }
  if (source.kind === "local") {
    return source.localPath ?? null;
  }
  return null;
}

function InstallSkillMobileSection(props: {
  readonly environmentId: EnvironmentId;
  readonly onClose: () => void;
}) {
  const gt = useGT();
  const installSkill = useAtomCommand(serverEnvironment.installSkill, { reportFailure: false });
  const [sourceKind, setSourceKind] = useState<SkillSourceKind>("git");
  const [url, setUrl] = useState("");
  const [ref, setRef] = useState("");
  const [subpath, setSubpath] = useState("");
  const [localPath, setLocalPath] = useState("");
  const [id, setId] = useState("");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [content, setContent] = useState("");
  const [defaultEnabled, setDefaultEnabled] = useState(false);
  const [installing, setInstalling] = useState(false);

  const handleInstall = async () => {
    setInstalling(true);
    const trimmedId = id.trim();
    const res = await installSkill({
      environmentId: props.environmentId,
      input: {
        sourceKind,
        ...(trimmedId ? { id: trimmedId } : {}),
        ...(sourceKind === "git"
          ? {
              url: url.trim(),
              ...(ref.trim() ? { ref: ref.trim() } : {}),
              ...(subpath.trim() ? { subpath: subpath.trim() } : {}),
            }
          : sourceKind === "local"
            ? { localPath: localPath.trim() }
            : {
                ...(name.trim() ? { name: name.trim() } : {}),
                ...(description.trim() ? { description: description.trim() } : {}),
                content,
              }),
        defaultEnabled,
      },
    });
    setInstalling(false);
    if (res._tag === "Success") {
      Dialog.alert(gt("Installed"), res.value.skill.name);
      props.onClose();
    } else {
      Dialog.alert(gt("Error"), failureMessage(res, gt("Operation failed.")));
    }
  };

  return (
    <SettingsSection title={gt("Install skill")}>
      <View className="gap-3 bg-grouped-card px-4 py-3">
        <View className="flex-row flex-wrap gap-2">
          <Button
            size="compact"
            tone={sourceKind === "git" ? "primary" : "secondary"}
            label={gt("Git")}
            onPress={() => setSourceKind("git")}
          />
          <Button
            size="compact"
            tone={sourceKind === "local" ? "primary" : "secondary"}
            label={gt("Local")}
            onPress={() => setSourceKind("local")}
          />
          <Button
            size="compact"
            tone={sourceKind === "manual" ? "primary" : "secondary"}
            label={gt("Manual")}
            onPress={() => setSourceKind("manual")}
          />
        </View>

        {sourceKind === "git" ? (
          <>
            <TextInput
              value={url}
              onChangeText={setUrl}
              placeholder={gt("owner/repo or Git URL")}
              autoCapitalize="none"
              autoCorrect={false}
              className="rounded-lg border border-border bg-background px-3 py-2 text-sm text-foreground"
            />
            <TextInput
              value={subpath}
              onChangeText={setSubpath}
              placeholder={gt("Subpath (optional)")}
              autoCapitalize="none"
              autoCorrect={false}
              className="rounded-lg border border-border bg-background px-3 py-2 text-sm text-foreground"
            />
            <TextInput
              value={ref}
              onChangeText={setRef}
              placeholder={gt("Branch or tag (optional)")}
              autoCapitalize="none"
              autoCorrect={false}
              className="rounded-lg border border-border bg-background px-3 py-2 text-sm text-foreground"
            />
          </>
        ) : null}

        {sourceKind === "local" ? (
          <>
            <TextInput
              value={localPath}
              onChangeText={setLocalPath}
              placeholder="~/.agents/skills/my-skill"
              autoCapitalize="none"
              autoCorrect={false}
              className="rounded-lg border border-border bg-background px-3 py-2 text-sm text-foreground"
            />
            <Text className="text-xs text-muted">
              <T>
                T3Lite copies the skill into its managed directory and keeps this path for refresh.
              </T>
            </Text>
          </>
        ) : null}

        {sourceKind === "manual" ? (
          <>
            <TextInput
              value={name}
              onChangeText={setName}
              placeholder={gt("Name")}
              className="rounded-lg border border-border bg-background px-3 py-2 text-sm text-foreground"
            />
            <TextInput
              value={description}
              onChangeText={setDescription}
              placeholder={gt("Description (optional)")}
              className="rounded-lg border border-border bg-background px-3 py-2 text-sm text-foreground"
            />
            <TextInput
              value={content}
              onChangeText={setContent}
              placeholder={gt("SKILL.md content")}
              multiline
              textAlignVertical="top"
              className="min-h-[120px] rounded-lg border border-border bg-background px-3 py-2 font-mono text-xs text-foreground"
            />
          </>
        ) : null}

        <TextInput
          value={id}
          onChangeText={setId}
          placeholder={gt("Custom ID (optional)")}
          autoCapitalize="none"
          autoCorrect={false}
          className="rounded-lg border border-border bg-background px-3 py-2 text-sm text-foreground"
        />
      </View>
      <ListToggleRow
        icon="star"
        label={gt("Enabled by default")}
        description={gt("Turn on automatically for sessions")}
        value={defaultEnabled}
        onValueChange={setDefaultEnabled}
      />
      <View className="flex-row justify-end gap-2 bg-grouped-card px-4 py-3">
        <Button size="compact" tone="secondary" label={gt("Cancel")} onPress={props.onClose} />
        <Button
          size="compact"
          tone="primary"
          label={gt("Install")}
          disabled={installing}
          loading={installing}
          onPress={() => void handleInstall()}
        />
      </View>
    </SettingsSection>
  );
}

export function SettingsSkillsRouteScreen() {
  const gt = useGT();
  const navigation = useNavigation();
  const insets = useSafeAreaInsets();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const scanLocal = useAtomCommand(serverEnvironment.scanLocalSkills, { reportFailure: false });
  const installSkill = useAtomCommand(serverEnvironment.installSkill, { reportFailure: false });
  const refreshSkill = useAtomCommand(serverEnvironment.refreshSkill, { reportFailure: false });
  const entries = [...configs.entries()].filter(([, config]) => config.skills !== undefined);

  const [installEnvId, setInstallEnvId] = useState<EnvironmentId | null>(null);
  const [scanEnvId, setScanEnvId] = useState<EnvironmentId | null>(null);
  const [candidates, setCandidates] = useState<ReadonlyArray<LocalSkillCandidate> | null>(null);
  const [scanning, setScanning] = useState(false);

  const handleScan = async (environmentId: EnvironmentId) => {
    setScanning(true);
    setScanEnvId(environmentId);
    const res = await scanLocal({ environmentId, input: {} });
    setScanning(false);
    if (res._tag === "Success") {
      setCandidates(res.value.candidates);
    } else {
      Dialog.alert(gt("Error"), failureMessage(res, gt("Operation failed.")));
    }
  };

  const handleImportCandidate = async (
    environmentId: EnvironmentId,
    candidate: LocalSkillCandidate,
  ) => {
    const res =
      candidate.alreadyInstalled && candidate.installedSkillId
        ? await refreshSkill({
            environmentId,
            input: { skillId: candidate.installedSkillId as SkillId },
          })
        : await installSkill({
            environmentId,
            input: {
              sourceKind: "local",
              localPath: candidate.localPath,
              ...(candidate.id ? { id: candidate.id } : {}),
              defaultEnabled: false,
            },
          });
    if (res._tag === "Success") {
      setCandidates(
        (prev) =>
          prev?.map((item) =>
            item.localPath === candidate.localPath
              ? {
                  ...item,
                  alreadyInstalled: true,
                  installedSkillId: res.value.skill.id,
                }
              : item,
          ) ?? null,
      );
    } else {
      Dialog.alert(gt("Error"), failureMessage(res, gt("Operation failed.")));
    }
  };

  return (
    <SettingsScreen
      title={gt("Skills")}
      actions={
        entries.length > 0
          ? [
              {
                accessibilityLabel: gt("Scan local skills"),
                icon: "magnifyingglass",
                loading: scanning,
                onPress: () => void handleScan(entries[0]![0]),
              },
              {
                accessibilityLabel: gt("Install skill"),
                icon: "plus",
                onPress: () =>
                  setInstallEnvId((current) =>
                    current === entries[0]![0] ? null : entries[0]![0],
                  ),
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
              <T>Connect to a host with skill management support.</T>
            </Text>
          </View>
        ) : (
          <>
            {installEnvId ? (
              <InstallSkillMobileSection
                environmentId={installEnvId}
                onClose={() => setInstallEnvId(null)}
              />
            ) : null}

            {scanEnvId && candidates !== null ? (
              <SettingsSection title={gt("Discovered local skills")}>
                {candidates.length === 0 ? (
                  <View className="bg-grouped-card px-4 py-3">
                    <Text className="text-sm text-muted">
                      <T>No local skills found.</T>
                    </Text>
                  </View>
                ) : (
                  candidates.map((candidate) => (
                    <ListRow
                      key={candidate.localPath}
                      icon="doc.text"
                      label={candidate.name}
                      description={candidate.localPath}
                      detail={candidate.alreadyInstalled ? gt("Refresh") : gt("Import")}
                      onPress={() => void handleImportCandidate(scanEnvId, candidate)}
                    />
                  ))
                )}
              </SettingsSection>
            ) : null}

            {entries.map(([environmentId, config]) => {
              const skills = config.skills ?? [];
              const label = config.environment.label || String(environmentId);
              return (
                <SettingsSection key={`skills-${environmentId}`} title={label}>
                  {skills.length === 0 ? (
                    <View className="bg-grouped-card px-4 py-3">
                      <Text className="text-sm text-muted">
                        <T>No skills installed yet.</T>
                      </Text>
                    </View>
                  ) : (
                    skills.map((skill) => {
                      const summaryParts = [
                        sourceLabel(skill.source, gt),
                        skill.defaultEnabled ? gt("Default on") : gt("Off by default"),
                      ];
                      if (skill.description) summaryParts.push(skill.description);
                      return (
                        <ListRow
                          key={`${environmentId}:${skill.id}`}
                          icon="star"
                          label={skill.name}
                          description={summaryParts.join(" · ")}
                          onPress={() =>
                            navigation.navigate("SettingsSkillDetail", {
                              environmentId: String(environmentId),
                              skillId: skill.id,
                            })
                          }
                        />
                      );
                    })
                  )}
                </SettingsSection>
              );
            })}
          </>
        )}
      </ScrollView>
    </SettingsScreen>
  );
}

type SkillDetailProps = StaticScreenProps<{
  readonly environmentId: string;
  readonly skillId: string;
}>;

export function SettingsSkillDetailRouteScreen({ route }: SkillDetailProps) {
  const gt = useGT();
  const navigation = useNavigation();
  const insets = useSafeAreaInsets();
  const configs = useAtomValue(environmentServerConfigsAtom);
  const getSkill = useAtomCommand(serverEnvironment.getSkill, { reportFailure: false });
  const setDefaultEnabled = useAtomCommand(serverEnvironment.setSkillDefaultEnabled, {
    reportFailure: false,
  });
  const refreshSkill = useAtomCommand(serverEnvironment.refreshSkill, { reportFailure: false });
  const updateContent = useAtomCommand(serverEnvironment.updateSkillContent, {
    reportFailure: false,
  });
  const removeSkill = useAtomCommand(serverEnvironment.removeSkill, { reportFailure: false });

  const { environmentId: rawEnvironmentId, skillId } = route.params;
  const entry = [...configs.entries()].find(
    ([candidateEnvId]) => String(candidateEnvId) === rawEnvironmentId,
  );
  const skill = entry
    ? (entry[1].skills ?? []).find((candidate) => candidate.id === skillId)
    : undefined;

  const [detail, setDetail] = useState<SkillDetail | null>(null);
  const [content, setContent] = useState("");
  const [saving, setSaving] = useState(false);
  const [refreshing, setRefreshing] = useState(false);

  const loadDetail = async () => {
    if (!entry || !skill) return;
    const res = await getSkill({
      environmentId: entry[0],
      input: { skillId: skill.id as SkillId },
    });
    if (res._tag === "Success") {
      setDetail(res.value.skill);
      setContent(res.value.skill.content);
    }
  };

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- fetches skill SKILL.md content when opening detail screen
  useEffect(() => {
    if (!entry || !skill) return;
    let cancelled = false;
    void getSkill({
      environmentId: entry[0],
      input: { skillId: skill.id as SkillId },
    }).then((res) => {
      if (cancelled) return;
      if (res._tag === "Success") {
        setDetail(res.value.skill);
        setContent(res.value.skill.content);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [entry, getSkill, skill]);

  const handleToggleDefault = async (defaultEnabled: boolean) => {
    if (!entry || !skill) return;
    const res = await setDefaultEnabled({
      environmentId: entry[0],
      input: { skillId: skill.id as SkillId, defaultEnabled },
    });
    if (res._tag !== "Success") {
      Dialog.alert(gt("Error"), failureMessage(res, gt("Operation failed.")));
    }
  };

  const handleRefresh = async () => {
    if (!entry || !skill) return;
    setRefreshing(true);
    const res = await refreshSkill({
      environmentId: entry[0],
      input: { skillId: skill.id as SkillId },
    });
    setRefreshing(false);
    if (res._tag === "Success") {
      await loadDetail();
    } else {
      Dialog.alert(gt("Error"), failureMessage(res, gt("Operation failed.")));
    }
  };

  const handleSave = async () => {
    if (!entry || !skill) return;
    setSaving(true);
    const res = await updateContent({
      environmentId: entry[0],
      input: { skillId: skill.id as SkillId, content },
    });
    setSaving(false);
    if (res._tag !== "Success") {
      Dialog.alert(gt("Error"), failureMessage(res, gt("Operation failed.")));
    }
  };

  const handleRemove = async () => {
    if (!entry || !skill) return;
    const res = await removeSkill({
      environmentId: entry[0],
      input: { skillId: skill.id as SkillId },
    });
    if (res._tag === "Success") {
      navigation.goBack();
    } else {
      Dialog.alert(gt("Error"), failureMessage(res, gt("Operation failed.")));
    }
  };

  const canRefresh = skill?.source.kind === "git" || skill?.source.kind === "local";
  const dirty = detail !== null && content !== detail.content;

  return (
    <SettingsScreen
      title={skill?.name ?? gt("Skill")}
      actions={
        skill && canRefresh
          ? [
              {
                accessibilityLabel: gt("Refresh from source"),
                icon: "arrow.clockwise",
                loading: refreshing,
                onPress: () => void handleRefresh(),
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
        {!entry || !skill ? (
          <View className="py-8">
            <Text className="text-center text-sm text-muted">
              <T>Skill not found.</T>
            </Text>
          </View>
        ) : (
          <>
            <SettingsSection title={gt("Defaults")}>
              <ListToggleRow
                icon="star"
                label={gt("Enabled by default")}
                description={gt("Turn on automatically for sessions unless overridden.")}
                value={skill.defaultEnabled}
                onValueChange={(next) => void handleToggleDefault(next)}
              />
            </SettingsSection>

            <SettingsSection title={gt("Source")}>
              <View className="bg-grouped-card">
                <ListRowLayout
                  icon="link"
                  label={gt("Origin")}
                  description={sourceOriginText(skill.source) ?? gt("Created inside T3Lite")}
                />
              </View>
              <View className="bg-grouped-card">
                <ListRowLayout
                  icon="folder"
                  label={gt("Managed copy")}
                  description={skill.managedPath}
                />
              </View>
            </SettingsSection>

            <SettingsSection title={gt("SKILL.md")}>
              <View className="gap-3 bg-grouped-card px-4 py-3">
                <TextInput
                  value={content}
                  onChangeText={setContent}
                  multiline
                  textAlignVertical="top"
                  className="min-h-[200px] rounded-lg border border-border bg-background px-3 py-2 font-mono text-xs text-foreground"
                />
                <View className="flex-row justify-between gap-2">
                  <Button
                    size="compact"
                    tone="danger"
                    label={gt("Remove")}
                    onPress={() => void handleRemove()}
                  />
                  <Button
                    size="compact"
                    tone="primary"
                    label={gt("Save")}
                    disabled={saving || !dirty}
                    loading={saving}
                    onPress={() => void handleSave()}
                  />
                </View>
              </View>
            </SettingsSection>
          </>
        )}
      </ScrollView>
    </SettingsScreen>
  );
}
