import { ErrorText } from "../../components/ui/ErrorText";
import { useAtomValue } from "@effect/atom-react";
import { errorDisplayMessage } from "@t3tools/client-runtime/errors";
import { knownThreadTags, parseThreadTag } from "@t3tools/client-runtime/thread-tags";
import { AuthOrchestrationOperateScope, AuthSettingsWriteScope } from "@t3tools/contracts";
import * as Cause from "effect/Cause";
import { useGT } from "gt-react-native";
import { useRef, useState } from "react";
import { View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { AppText } from "../../components/ui/AppText";
import { Button } from "../../components/ui/Button";
import { FormField } from "../../components/ui/FormSection";
import { ListToggleRow } from "../../components/ui/ListToggleRow";
import { Sheet } from "../../components/ui/Sheet";
import { m } from "../../i18n/messages";
import { NativeScrollView } from "../../native/NativeScrollViewMarker";
import { appAtomRegistry } from "../../state/atom-registry";
import { readEnvironmentScope, useEnvironmentScope } from "../../state/session";
import { saveMobilePreferences } from "../../state/preferences";
import { serverEnvironment } from "../../state/server";
import { threadLabelsTargetAtom, type ThreadLabelsTarget } from "../../state/thread-labels";
import { useWorkspaceEnvironments } from "../../state/workspace";
import { environmentThreadShells, threadEnvironment } from "../../state/threads";
import { useAtomCommand } from "../../state/use-atom-command";

function ThreadLabelsSheet(props: {
  readonly target: ThreadLabelsTarget;
  readonly onClose: () => void;
}) {
  const gt = useGT();
  const insets = useSafeAreaInsets();
  const threads = useAtomValue(environmentThreadShells.threadShellsAtom);
  const thread = threads.find(
    (row) => row.environmentId === props.target.environmentId && row.id === props.target.id,
  );
  const canOperate = useEnvironmentScope(props.target.environmentId, AuthOrchestrationOperateScope);
  const setTag = useAtomCommand(threadEnvironment.setTag, { reportFailure: false });
  const settings = useAtomValue(serverEnvironment.settingsValueAtom(props.target.environmentId));
  const environments = useWorkspaceEnvironments();
  const environmentLabel =
    environments.find((row) => row.environmentId === props.target.environmentId)
      ?.environmentLabel ?? props.target.environmentId;
  const canWriteSettings = useEnvironmentScope(props.target.environmentId, AuthSettingsWriteScope);
  const updateSettings = useAtomCommand(serverEnvironment.updateSettings, { reportFailure: false });
  const renameThreadLabel = useAtomCommand(serverEnvironment.renameThreadLabel, {
    reportFailure: false,
  });
  const savePreferences = useAtomCommand(saveMobilePreferences, { reportFailure: false });
  const [filterPending, setFilterPending] = useState(false);
  const filterInFlight = useRef(false);
  const [filterError, setFilterError] = useState<string | null>(null);
  const [renamingTag, setRenamingTag] = useState<string | null>(props.target.renameTag ?? null);
  const [renameInput, setRenameInput] = useState(props.target.renameTag ?? "");
  const [renamePending, setRenamePending] = useState(false);
  const [renameError, setRenameError] = useState<string | null>(null);
  const [input, setInput] = useState("");
  const [foldNewLabel, setFoldNewLabel] = useState(true);
  const [showManagement, setShowManagement] = useState(
    props.target.id === undefined || props.target.renameTag !== undefined,
  );
  const [pending, setPending] = useState(false);
  const inFlight = useRef(false);
  const [error, setError] = useState<string | null>(null);
  const [removedTag, setRemovedTag] = useState<string | null>(null);
  const tags = thread?.source.tags ?? [];
  const suggestions = knownThreadTags(
    threads.map((row) => ({ environmentId: row.environmentId, tags: row.source.tags ?? [] })),
    props.target.environmentId,
  );
  const parsedInput = parseThreadTag(input);
  const disabled = !canOperate || thread === undefined || pending || renamePending;
  const folderTags = settings?.folderThreadTags ?? [];
  const folderChoices = [...new Set([...folderTags, ...suggestions])];
  const excludedTags = settings?.hiddenThreadTags ?? [];
  const filterChoices = [...new Set([...excludedTags, ...suggestions])];
  const filtersDisabled = filterPending || renamePending || !canWriteSettings || settings === null;
  const canRenameLabels = canWriteSettings && canOperate && settings !== null && !pending && !filterPending;

  const submitRename = async (oldTag: string) => {
    if (renamePending) return;
    const nextTag = parseThreadTag(renameInput);
    if (nextTag === null) {
      setRenameError(gt("Use 1–64 characters without control characters."));
      return;
    }
    if (nextTag === oldTag) {
      setRenamingTag(null);
      setRenameInput("");
      setRenameError(null);
      return;
    }
    setRenamePending(true);
    setRenameError(null);
    const result = await renameThreadLabel({
      environmentId: props.target.environmentId,
      input: { oldTag, newTag: nextTag },
    });
    setRenamePending(false);
    if (result._tag === "Failure") {
      const cause = Cause.squash(result.cause);
      setRenameError(
        cause instanceof Error
          ? (errorDisplayMessage(cause, m) ?? cause.message)
          : gt("Could not rename label."),
      );
      return;
    }
    void savePreferences({
      transform: (current) => {
        const previous = current.threadListExpandedLabelFolders ?? [];
        if (!previous.includes(oldTag)) return {};
        return {
          threadListExpandedLabelFolders: [
            ...new Set(previous.map((item) => (item === oldTag ? nextTag : item))),
          ],
        };
      },
    });
    setRenamingTag(null);
    setRenameInput("");
    setRenameError(null);
  };

  const changeFilter = async (
    change:
      | { enabled: boolean }
      | { tag: string; excluded: boolean }
      | { reset: true }
      | { folderTag: string; folded: boolean }
      | { resetFolders: true },
  ) => {
    if (filterInFlight.current) return;
    if (!readEnvironmentScope(props.target.environmentId, AuthSettingsWriteScope)) {
      setFilterError(gt("This connection cannot change environment settings."));
      return;
    }
    const current = appAtomRegistry.get(
      serverEnvironment.settingsValueAtom(props.target.environmentId),
    );
    if (current === null) return;
    const currentFolders = current.folderThreadTags ?? [];
    const patch =
      "enabled" in change
        ? { hideTaggedThreads: change.enabled }
        : "folderTag" in change
          ? {
              folderThreadTags: change.folded
                ? [...new Set([...currentFolders, change.folderTag])]
                : currentFolders.filter((tag) => tag !== change.folderTag),
            }
          : "resetFolders" in change
            ? { folderThreadTags: [] }
            : {
                hiddenThreadTags:
                  "reset" in change
                    ? []
                    : change.excluded
                      ? [...new Set([...current.hiddenThreadTags, change.tag])]
                      : current.hiddenThreadTags.filter((tag) => tag !== change.tag),
              };
    filterInFlight.current = true;
    setFilterPending(true);
    setFilterError(null);
    const result = await updateSettings({
      environmentId: props.target.environmentId,
      input: { patch },
    });
    filterInFlight.current = false;
    setFilterPending(false);
    if (result._tag === "Failure") {
      const cause = Cause.squash(result.cause);
      setFilterError(
        cause instanceof Error
          ? (errorDisplayMessage(cause, m) ?? cause.message)
          : gt("Could not update label filters."),
      );
    }
  };

  const updateTag = async (tag: string, tagged: boolean) => {
    if (inFlight.current || !thread) return false;
    if (!readEnvironmentScope(thread.environmentId, AuthOrchestrationOperateScope)) {
      setError(gt("This connection cannot change threads."));
      return false;
    }
    inFlight.current = true;
    setPending(true);
    setError(null);
    const result = await setTag({
      environmentId: thread.environmentId,
      input: { threadId: thread.id, tag, tagged },
    });
    inFlight.current = false;
    setPending(false);
    if (result._tag === "Failure") {
      const cause = Cause.squash(result.cause);
      setError(
        cause instanceof Error
          ? (errorDisplayMessage(cause, m) ?? cause.message)
          : gt("Could not update labels. Try again."),
      );
      return false;
    }
    if (!tagged) setRemovedTag(tag);
    else if (removedTag === tag) setRemovedTag(null);
    return true;
  };
  const addLabel = async () => {
    if (disabled || parsedInput === null || tags.includes(parsedInput)) return;
    const isNewTag = !suggestions.includes(parsedInput);
    if (await updateTag(parsedInput, true)) {
      setInput("");
      if (
        foldNewLabel &&
        isNewTag &&
        readEnvironmentScope(props.target.environmentId, AuthSettingsWriteScope)
      ) {
        const current = appAtomRegistry.get(
          serverEnvironment.settingsValueAtom(props.target.environmentId),
        );
        if (current !== null && !(current.folderThreadTags ?? []).includes(parsedInput)) {
          await changeFilter({ folderTag: parsedInput, folded: true });
        }
      }
    }
  };

  return (
    <Sheet
      title={gt("Labels", { $context: "thread labels" })}
      onClose={props.onClose}
      dismissDisabled={pending || filterPending || renamePending}
    >
      <NativeScrollView
        className="flex-1"
        contentInsetAdjustmentBehavior="automatic"
        keyboardShouldPersistTaps="handled"
        contentContainerStyle={{ padding: 20, paddingBottom: Math.max(insets.bottom, 20), gap: 12 }}
      >
        {props.target.id !== undefined ? (
          <View className="gap-3">
            <AppText numberOfLines={2} className="text-sm text-foreground-muted">
              {thread?.title}
            </AppText>
            <AppText className="text-sm text-foreground-muted">
              {gt("Choose labels or add one. Changes save immediately.")}
            </AppText>
            <FormField
              value={input}
              onChangeText={setInput}
              label={gt("New label")}
              placeholder={gt("New label")}
              accessibilityLabel={gt("New label")}
              autoCapitalize="none"
              autoCorrect={false}
              editable={!disabled}
              returnKeyType="done"
              onSubmitEditing={() => void addLabel()}
            />
            {input.length > 0 && parsedInput === null ? (
              <ErrorText threadId={props.target.id} className="text-sm text-danger-foreground">
                {gt("Use 1–64 characters without control characters.")}
              </ErrorText>
            ) : null}
            <Button
              label={gt("Add label")}
              disabled={disabled || parsedInput === null || tags.includes(parsedInput)}
              loading={pending}
              onPress={() => void addLabel()}
            />
            {canWriteSettings && settings !== null ? (
              <ListToggleRow
                label={gt("Fold new label into sidebar folder")}
                value={foldNewLabel}
                disabled={disabled || filtersDisabled}
                onValueChange={setFoldNewLabel}
              />
            ) : null}
            {!canOperate ? (
              <AppText className="text-sm text-foreground-muted">
                {gt("This connection cannot change threads.")}
              </AppText>
            ) : null}
            {!thread ? (
              <AppText className="text-sm text-foreground-muted">
                {gt("Thread unavailable.")}
              </AppText>
            ) : null}
            {error ? (
              <ErrorText
                threadId={props.target.id}
                accessibilityRole="alert"
                className="text-sm text-danger-foreground"
              >
                {error}
              </ErrorText>
            ) : null}
            {removedTag !== null ? (
              <View className="gap-2">
                <AppText className="text-sm text-foreground-muted">
                  {gt("Removed label “{label}”.", { label: removedTag })}
                </AppText>
                <Button
                  label={gt("Undo", { $context: "verb, restores a removed thread label" })}
                  tone="text"
                  disabled={disabled}
                  onPress={() => void updateTag(removedTag, true)}
                />
              </View>
            ) : null}
            {suggestions.map((tag) => (
              <ListToggleRow
                key={tag}
                label={tag}
                value={tags.includes(tag)}
                disabled={disabled}
                onValueChange={(tagged) => void updateTag(tag, tagged)}
              />
            ))}
            <Button
              label={
                showManagement
                  ? gt("Hide folders & filters")
                  : gt("Manage folders & filters")
              }
              tone="text"
              onPress={() => setShowManagement((open) => !open)}
            />
          </View>
        ) : null}
        {showManagement ? (
          <>
            <View className="gap-3 border-t border-border pt-4">
          <AppText accessibilityRole="header" className="text-base font-t3-medium">
            {gt("Sidebar folders")}
          </AppText>
          <AppText className="text-sm text-foreground-muted">
            {gt(
              "Threads with folder labels move out of the main list into collapsible folders. Shared by all clients connected to {environment}.",
              { environment: environmentLabel },
            )}
          </AppText>
          {folderChoices.map((tag) =>
            renamingTag === tag ? (
              <View key={tag} className="gap-2">
                <FormField
                  value={renameInput}
                  onChangeText={(text) => {
                    setRenameInput(text);
                    setRenameError(null);
                  }}
                  label={gt("Rename {label}", { label: tag })}
                  placeholder={tag}
                  accessibilityLabel={gt("Rename {label}", { label: tag })}
                  autoCapitalize="none"
                  autoCorrect={false}
                  editable={!renamePending}
                  returnKeyType="done"
                  onSubmitEditing={() => void submitRename(tag)}
                />
                {renameError ? (
                  <ErrorText accessibilityRole="alert" className="text-sm text-danger-foreground">
                    {renameError}
                  </ErrorText>
                ) : null}
                <View className="flex-row gap-2">
                  <Button
                    label={gt("Save", { $context: "save renamed label" })}
                    disabled={renamePending || renameInput.trim().length === 0}
                    loading={renamePending}
                    onPress={() => void submitRename(tag)}
                  />
                  <Button
                    label={gt("Cancel")}
                    tone="text"
                    disabled={renamePending}
                    onPress={() => {
                      setRenamingTag(null);
                      setRenameInput("");
                      setRenameError(null);
                    }}
                  />
                </View>
              </View>
            ) : (
              <View key={tag} className="gap-1">
                <ListToggleRow
                  label={gt("Fold {label}", { label: tag })}
                  value={folderTags.includes(tag)}
                  disabled={filtersDisabled}
                  onValueChange={(folded) => void changeFilter({ folderTag: tag, folded })}
                />
                {canWriteSettings && canOperate && settings !== null ? (
                  <Button
                    label={gt("Rename {label}", { label: tag })}
                    tone="text"
                    disabled={!canRenameLabels || renamePending}
                    onPress={() => {
                      setRenamingTag(tag);
                      setRenameInput(tag);
                      setRenameError(null);
                    }}
                  />
                ) : null}
              </View>
            ),
          )}
          {folderChoices.length === 0 ? (
            <AppText className="text-sm text-foreground-muted">
              {gt("No labels in this environment yet.")}
            </AppText>
          ) : null}
          {folderTags.length > 0 ? (
            <Button
              label={gt("Clear folders")}
              tone="text"
              disabled={filtersDisabled}
              onPress={() => void changeFilter({ resetFolders: true })}
            />
          ) : null}
        </View>
        <View className="gap-3 border-t border-border pt-4">
          <AppText accessibilityRole="header" className="text-base font-t3-medium">
            {gt("Hide threads by label")}
          </AppText>
          <AppText className="text-sm text-foreground-muted">
            {gt("Hidden-label filters are shared by all clients connected to {environment}.", {
              environment: environmentLabel,
            })}
          </AppText>
          <ListToggleRow
            label={gt("Enable label exclusions")}
            value={settings?.hideTaggedThreads ?? false}
            disabled={filtersDisabled}
            onValueChange={(enabled) => void changeFilter({ enabled })}
          />
          <AppText className="text-sm text-foreground-muted">
            {gt("Hide threads with any selected label. Turning this off keeps your selections.")}
          </AppText>
          {filterChoices.map((tag) => (
            <ListToggleRow
              key={tag}
              label={gt("Exclude {label}", { label: tag })}
              value={excludedTags.includes(tag)}
              disabled={filtersDisabled}
              onValueChange={(excluded) => void changeFilter({ tag, excluded })}
            />
          ))}
          {filterChoices.length === 0 ? (
            <AppText className="text-sm text-foreground-muted">
              {gt("No labels in this environment yet.")}
            </AppText>
          ) : null}
          {excludedTags.length > 0 ? (
            <Button
              label={gt("Clear exclusions")}
              tone="text"
              disabled={filtersDisabled}
              onPress={() => void changeFilter({ reset: true })}
            />
          ) : null}
          {!canWriteSettings ? (
            <AppText className="text-sm text-foreground-muted">
              {gt("This connection cannot change environment settings.")}
            </AppText>
          ) : null}
          {settings === null ? (
            <AppText className="text-sm text-foreground-muted">
              {gt("Environment settings are not available yet.")}
            </AppText>
          ) : null}
          {filterPending ? (
            <AppText accessibilityRole="text" className="text-sm text-foreground-muted">
              {gt("Saving label filters…")}
            </AppText>
          ) : null}
          {filterError ? (
            <ErrorText accessibilityRole="alert" className="text-sm text-danger-foreground">
              {filterError}
            </ErrorText>
          ) : null}
        </View>
          </>
        ) : null}
        <AppText className="text-sm text-foreground-muted">
          {gt(
            "Use #label to include or -#label to exclude in sidebar search. Labels match exact spelling and case.",
          )}
        </AppText>
      </NativeScrollView>
    </Sheet>
  );
}

export function ThreadLabelsHost() {
  const target = useAtomValue(threadLabelsTargetAtom);
  return target ? (
    <ThreadLabelsSheet
      key={JSON.stringify([target.environmentId, target.id])}
      target={target}
      onClose={() => appAtomRegistry.set(threadLabelsTargetAtom, null)}
    />
  ) : null;
}
