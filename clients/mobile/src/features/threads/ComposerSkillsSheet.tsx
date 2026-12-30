import { useNavigation } from "@react-navigation/native";
import type { EnvironmentId, SkillSummary, ThreadId } from "@t3tools/contracts";
import { T, useGT } from "gt-react-native";
import { useEffect, useState } from "react";
import { Modal, Pressable, ScrollView, Switch, View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { SymbolView } from "../../components/ui/AppSymbol";
import { AppText as Text } from "../../components/ui/AppText";
import { Button } from "../../components/ui/Button";
import { serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";

export function ComposerSkillsButton(props: {
  readonly environmentId: EnvironmentId;
  readonly threadId: ThreadId;
  readonly isDraft: boolean;
  readonly skills: ReadonlyArray<SkillSummary> | undefined;
  readonly draftOverrides?: Readonly<Record<string, boolean>> | undefined;
  readonly onChangeDraftOverrides?: ((overrides: Readonly<Record<string, boolean>>) => void) | undefined;
}) {
  const gt = useGT();
  const navigation = useNavigation();
  const insets = useSafeAreaInsets();
  const getThreadSkills = useAtomCommand(serverEnvironment.getThreadSkills, {
    reportFailure: false,
  });
  const setThreadSkills = useAtomCommand(serverEnvironment.setThreadSkills, {
    reportFailure: false,
  });

  const [open, setOpen] = useState(false);
  const [serverOverrides, setServerOverrides] = useState<Readonly<Record<string, boolean>>>({});

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- loads per-thread skill overrides when opening an active thread or switching threads
  useEffect(() => {
    if (props.isDraft || !props.skills || props.skills.length === 0) return;
    let cancelled = false;
    void getThreadSkills({
      environmentId: props.environmentId,
      input: { threadId: props.threadId },
    }).then((res) => {
      if (cancelled) return;
      if (res._tag === "Success") {
        setServerOverrides(res.value.overrides);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [props.isDraft, props.environmentId, props.threadId, props.skills, getThreadSkills]);

  if (!props.skills || props.skills.length === 0) {
    return null;
  }

  const overrides = props.isDraft ? (props.draftOverrides ?? {}) : serverOverrides;
  const activeCount = props.skills.reduce((count, skill) => {
    const enabled = overrides[skill.id] ?? skill.defaultEnabled;
    return count + (enabled ? 1 : 0);
  }, 0);
  const hasOverrides = Object.keys(overrides).length > 0;

  const handleToggle = (skillId: string, defaultEnabled: boolean, nextEnabled: boolean) => {
    const next: Record<string, boolean> = { ...overrides };
    if (nextEnabled === defaultEnabled) {
      delete next[skillId];
    } else {
      next[skillId] = nextEnabled;
    }
    if (props.isDraft) {
      props.onChangeDraftOverrides?.(next);
      return;
    }
    setServerOverrides(next);
    void setThreadSkills({
      environmentId: props.environmentId,
      input: { threadId: props.threadId, overrides: next },
    }).then((res) => {
      if (res._tag === "Success") {
        setServerOverrides(res.value.overrides);
      }
    });
  };

  const handleReset = () => {
    if (props.isDraft) {
      props.onChangeDraftOverrides?.({});
      return;
    }
    setServerOverrides({});
    void setThreadSkills({
      environmentId: props.environmentId,
      input: { threadId: props.threadId, reset: true },
    }).then((res) => {
      if (res._tag === "Success") {
        setServerOverrides(res.value.overrides);
      }
    });
  };

  return (
    <>
      <Pressable
        accessibilityRole="button"
        accessibilityLabel={gt("Skills ({count} active)", { count: activeCount })}
        hitSlop={6}
        onPress={() => setOpen(true)}
        className="min-h-[32px] shrink-0 flex-row items-center gap-1 rounded-full px-2 py-1 active:opacity-70"
      >
        <SymbolView
          name="star"
          size={14}
          tintColorClassName={activeCount > 0 ? "accent-foreground" : "accent-foreground-muted"}
        />
        {activeCount > 0 ? (
          <Text className="font-t3-medium text-xs tabular-nums text-foreground">{activeCount}</Text>
        ) : null}
      </Pressable>

      <Modal
        visible={open}
        transparent
        animationType="slide"
        onRequestClose={() => setOpen(false)}
      >
        <View className="flex-1 justify-end bg-black/40">
          <Pressable className="flex-1" onPress={() => setOpen(false)} />
          <View
            className="max-h-[70%] rounded-t-2xl border-t border-border bg-screen px-4 pt-4"
            style={{ paddingBottom: Math.max(insets.bottom, 16) }}
          >
            <View className="mb-3 flex-row items-center justify-between">
              <Text className="text-base font-t3-semibold text-foreground">
                <T>Session skills</T>
              </Text>
              <View className="flex-row items-center gap-3">
                {hasOverrides ? (
                  <Pressable onPress={handleReset}>
                    <Text className="text-xs font-t3-medium text-foreground-muted">
                      <T>Reset</T>
                    </Text>
                  </Pressable>
                ) : null}
                <Pressable onPress={() => setOpen(false)}>
                  <Text className="text-sm font-t3-medium text-foreground">
                    <T>Done</T>
                  </Text>
                </Pressable>
              </View>
            </View>
            <ScrollView className="max-h-80" contentContainerClassName="gap-1 pb-3">
              {props.skills.map((skill) => {
                const enabled = overrides[skill.id] ?? skill.defaultEnabled;
                return (
                  <View
                    key={skill.id}
                    className="flex-row items-center justify-between gap-3 rounded-xl bg-grouped-card px-3 py-2.5"
                  >
                    <View className="min-w-0 flex-1">
                      <Text numberOfLines={1} className="text-sm font-t3-medium text-foreground">
                        {skill.name}
                      </Text>
                      {skill.description ? (
                        <Text numberOfLines={1} className="text-xs text-foreground-muted">
                          {skill.description}
                        </Text>
                      ) : null}
                    </View>
                    <Switch
                      value={enabled}
                      onValueChange={(next) =>
                        handleToggle(skill.id, skill.defaultEnabled, next)
                      }
                    />
                  </View>
                );
              })}
            </ScrollView>
            <Button
              tone="secondary"
              size="compact"
              fullWidth
              label={gt("Manage skills")}
              onPress={() => {
                setOpen(false);
                navigation.navigate("SettingsSkills");
              }}
            />
          </View>
        </View>
      </Modal>
    </>
  );
}
