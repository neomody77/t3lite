import { useId, useRef, useState } from "react";
import { useAtomValue } from "@effect/atom-react";
import { T, useGT, useMessages } from "gt-react";
import { CheckIcon, FolderIcon, PencilIcon, Settings2Icon, XIcon } from "lucide-react";
import { create } from "zustand";
import {
  AuthOrchestrationOperateScope,
  AuthSettingsWriteScope,
  type EnvironmentId,
  type ScopedThreadRef,
} from "@t3tools/contracts";
import { knownThreadTags, parseThreadTag } from "@t3tools/client-runtime/thread-tags";
import { thrownErrorMessage } from "@t3tools/client-runtime/errors";
import { squashAtomCommandFailure } from "@t3tools/client-runtime/state/runtime";
import { appAtomRegistry } from "../rpc/atomRegistry";
import { useThreadShell, useThreadShells } from "../state/entities";
import { useEnvironmentIdentities } from "../state/environments";
import { readEnvironmentScope, useEnvironmentScope } from "../state/session";
import { serverEnvironment } from "../state/server";
import { threadEnvironment } from "../state/threads";
import { useAtomCommand } from "../state/use-atom-command";
import { useOrchestrationCommand } from "../state/use-orchestration-command";
import { notifyThreadLabelRenamed } from "../lib/threadLabelRenameEvents";
import { Button } from "./ui/button";
import { Checkbox } from "./ui/checkbox";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import {
  Dialog,
  DialogPopup,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogPanel,
  DialogFooter,
} from "./ui/dialog";

type LabelsTarget = { environmentId: EnvironmentId; threadRef: ScopedThreadRef | null };
const useLabelsDialog = create<{ target: LabelsTarget | null }>(() => ({ target: null }));

export function openThreadLabelsDialog(threadRef: ScopedThreadRef) {
  useLabelsDialog.setState({ target: { environmentId: threadRef.environmentId, threadRef } });
}

export function openThreadLabelFilters(environmentId: EnvironmentId) {
  useLabelsDialog.setState({ target: { environmentId, threadRef: null } });
}

function closeLabelsDialog() {
  useLabelsDialog.setState({ target: null });
}

export function ThreadLabelsDialogHost() {
  const target = useLabelsDialog((state) => state.target);
  return target ? (
    <ThreadLabelsDialog
      key={JSON.stringify([target.environmentId, target.threadRef?.threadId])}
      target={target}
    />
  ) : null;
}

function ThreadLabelsDialog({ target }: { target: LabelsTarget }) {
  const gt = useGT();
  const m = useMessages();
  const inputId = useId();
  const threadRef = target.threadRef;
  const thread = useThreadShell(threadRef);
  const threads = useThreadShells();
  const settings = useAtomValue(serverEnvironment.settingsValueAtom(target.environmentId));
  const environments = useEnvironmentIdentities();
  const environmentLabel =
    environments.find((row) => row.environmentId === target.environmentId)?.label ??
    target.environmentId;
  const canOperate = useEnvironmentScope(target.environmentId, AuthOrchestrationOperateScope);
  const canWriteSettings = useEnvironmentScope(target.environmentId, AuthSettingsWriteScope);
  const setTag = useOrchestrationCommand(threadEnvironment.setTag, { reportFailure: false });
  const updateSettings = useAtomCommand(serverEnvironment.updateSettings, { reportFailure: false });
  const renameThreadLabel = useAtomCommand(serverEnvironment.renameThreadLabel, {
    reportFailure: false,
  });
  const [input, setInput] = useState("");
  const [foldNewLabel, setFoldNewLabel] = useState(true);
  const [showManagement, setShowManagement] = useState(threadRef === null);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [filterPending, setFilterPending] = useState(false);
  const filterInFlight = useRef(false);
  const [filterError, setFilterError] = useState<string | null>(null);
  const [renamingTag, setRenamingTag] = useState<string | null>(null);
  const [renameInput, setRenameInput] = useState("");
  const [renamePending, setRenamePending] = useState(false);
  const [renameError, setRenameError] = useState<string | null>(null);
  const tags = thread?.source.tags ?? [];
  const knownTags = knownThreadTags(
    threads.map((candidate) => ({
      environmentId: candidate.environmentId,
      tags: candidate.source.tags ?? [],
    })),
    target.environmentId,
  );
  const choices = [...new Set([...tags, ...knownTags])];
  const folderTags = settings?.folderThreadTags ?? [];
  const folderChoices = [...new Set([...folderTags, ...knownTags])];
  const excludedTags = settings?.hiddenThreadTags ?? [];
  const filterChoices = [...new Set([...excludedTags, ...knownTags])];
  const disabled = pending || renamePending || !canOperate || thread === null;
  const filtersDisabled = filterPending || renamePending || !canWriteSettings || settings === null;
  const canRenameLabels = canWriteSettings && canOperate && settings !== null && !savingOrRenamePending();
  const saving = pending || filterPending || renamePending;

  function savingOrRenamePending() {
    return pending || filterPending || renamePending;
  }

  function startRename(tag: string) {
    setRenamingTag(tag);
    setRenameInput(tag);
    setRenameError(null);
  }

  function cancelRename() {
    if (renamePending) return;
    setRenamingTag(null);
    setRenameInput("");
    setRenameError(null);
  }

  async function submitRename(oldTag: string) {
    if (renamePending) return;
    const nextTag = parseThreadTag(renameInput);
    if (nextTag === null) {
      setRenameError(gt("Enter a label of 1–64 characters without control characters."));
      return;
    }
    if (nextTag === oldTag) {
      cancelRename();
      return;
    }
    setRenamePending(true);
    setRenameError(null);
    const result = await renameThreadLabel({
      environmentId: target.environmentId,
      input: { oldTag, newTag: nextTag },
    });
    setRenamePending(false);
    if (result._tag === "Failure") {
      setRenameError(
        thrownErrorMessage(squashAtomCommandFailure(result), m) ?? gt("Could not rename label."),
      );
      return;
    }
    notifyThreadLabelRenamed(oldTag, nextTag);
    setRenamingTag(null);
    setRenameInput("");
    setRenameError(null);
  }

  async function changeTag(tag: string, tagged: boolean, options?: { foldIfNew?: boolean }) {
    if (disabled || threadRef === null) return;
    const isNewTag = !knownTags.includes(tag);
    setPending(true);
    setError(null);
    const result = await setTag({
      environmentId: threadRef.environmentId,
      input: { threadId: threadRef.threadId, tag, tagged },
    });
    setPending(false);
    if (result._tag === "Failure") {
      setError(
        thrownErrorMessage(squashAtomCommandFailure(result), m) ?? gt("Could not update labels."),
      );
      return;
    }
    if (tagged) {
      setInput("");
      if (
        options?.foldIfNew === true &&
        foldNewLabel &&
        isNewTag &&
        readEnvironmentScope(target.environmentId, AuthSettingsWriteScope)
      ) {
        const current = appAtomRegistry.get(
          serverEnvironment.settingsValueAtom(target.environmentId),
        );
        if (current !== null && !(current.folderThreadTags ?? []).includes(tag)) {
          await changeFilter({ folderTag: tag, folded: true });
        }
      }
    }
  }

  async function changeFilter(
    change:
      | { enabled: boolean }
      | { tag: string; excluded: boolean }
      | { reset: true }
      | { folderTag: string; folded: boolean }
      | { resetFolders: true },
  ) {
    if (filterInFlight.current) return;
    if (!readEnvironmentScope(target.environmentId, AuthSettingsWriteScope)) {
      setFilterError(gt("This connection cannot change environment settings."));
      return;
    }
    const current = appAtomRegistry.get(serverEnvironment.settingsValueAtom(target.environmentId));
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
    const result = await updateSettings({ environmentId: target.environmentId, input: { patch } });
    filterInFlight.current = false;
    setFilterPending(false);
    if (result._tag === "Failure") {
      setFilterError(
        thrownErrorMessage(squashAtomCommandFailure(result), m) ??
          gt("Could not update label filters."),
      );
    }
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !saving) closeLabelsDialog();
      }}
    >
      <DialogPopup className="sm:max-w-sm">
        <form
          className="flex min-h-0 flex-col"
          onSubmit={(event) => {
            event.preventDefault();
            if (threadRef === null) return;
            const tag = parseThreadTag(input);
            if (tag === null) {
              setError(gt("Enter a label of 1–64 characters without control characters."));
              return;
            }
            void changeTag(tag, true, { foldIfNew: true });
          }}
        >
          <DialogHeader>
            <DialogTitle>
              <T context="thread labels">Labels</T>
            </DialogTitle>
            <DialogDescription>
              {threadRef ? (
                <T>Select labels or add your own. Changes save immediately.</T>
              ) : (
                <T>Changes save immediately.</T>
              )}
            </DialogDescription>
          </DialogHeader>
          <DialogPanel>
            <div className="flex flex-col gap-4">
              {threadRef ? (
                <section aria-label={gt("Thread labels")} className="flex flex-col gap-3">
                  <div className="flex max-h-60 flex-col gap-2 overflow-y-auto">
                    {choices.map((tag) => (
                      <Label key={tag} className="flex items-start">
                        <Checkbox
                          checked={tags.includes(tag)}
                          disabled={disabled}
                          onCheckedChange={(checked) => {
                            void changeTag(tag, checked);
                          }}
                        />
                        <span className="flex min-w-0 items-center gap-1.5 break-words [overflow-wrap:anywhere]">
                          {folderTags.includes(tag) ? (
                            <FolderIcon
                              aria-hidden
                              className="size-3 shrink-0 text-muted-foreground"
                            />
                          ) : null}
                          <span className="min-w-0">{tag}</span>
                        </span>
                      </Label>
                    ))}
                  </div>
                  <Label htmlFor={inputId}>
                    <T>New label</T>
                  </Label>
                  <div className="flex items-center gap-2">
                    <div className="min-w-0 flex-1">
                      <Input
                        id={inputId}
                        value={input}
                        disabled={disabled}
                        onChange={(event) => {
                          setInput(event.target.value);
                          setError(null);
                        }}
                      />
                    </div>
                    <Button
                      type="submit"
                      variant="outline"
                      disabled={disabled || input.trim().length === 0}
                    >
                      <T context="add a label">Add</T>
                    </Button>
                  </div>
                  {canWriteSettings && settings !== null ? (
                    <Label className="flex items-start text-xs text-muted-foreground">
                      <Checkbox
                        checked={foldNewLabel}
                        disabled={disabled || filtersDisabled}
                        onCheckedChange={setFoldNewLabel}
                      />
                      <span>
                        <T>Fold new label into sidebar folder</T>
                      </span>
                    </Label>
                  ) : null}
                  {!canOperate ? (
                    <p role="alert" className="text-sm text-destructive">
                      <T>This connection cannot change threads.</T>
                    </p>
                  ) : null}
                  {thread === null ? (
                    <p role="alert" className="text-sm text-destructive">
                      <T>This thread has not loaded yet.</T>
                    </p>
                  ) : null}
                  {pending ? (
                    <p role="status" className="text-sm text-muted-foreground">
                      <T>Saving label…</T>
                    </p>
                  ) : null}
                  {error ? (
                    <p role="alert" className="text-sm text-destructive">
                      {error}
                    </p>
                  ) : null}
                </section>
              ) : null}
              {showManagement ? (
                <>
                  <section
                    aria-label={gt("Sidebar folders")}
                    className="flex flex-col gap-3 border-t border-border pt-4"
                  >
                <h3 className="text-sm font-medium">
                  <T>Sidebar folders</T>
                </h3>
                <p className="text-xs text-muted-foreground">
                  {gt(
                    "Threads with folder labels move out of the main list into collapsible folders. Shared by all clients connected to {environment}.",
                    { environment: environmentLabel },
                  )}
                </p>
                <div className="flex max-h-60 flex-col gap-2 overflow-y-auto">
                  {folderChoices.map((tag) =>
                    renamingTag === tag ? (
                      <div key={tag} className="flex flex-col gap-1.5">
                        <div className="flex items-center gap-1.5">
                          <Input
                            aria-label={gt("Rename {label}", { label: tag })}
                            value={renameInput}
                            disabled={renamePending}
                            autoFocus
                            onChange={(event) => {
                              setRenameInput(event.target.value);
                              setRenameError(null);
                            }}
                            onKeyDown={(event) => {
                              if (event.key === "Enter") {
                                event.preventDefault();
                                event.stopPropagation();
                                void submitRename(tag);
                              } else if (event.key === "Escape") {
                                event.preventDefault();
                                event.stopPropagation();
                                cancelRename();
                              }
                            }}
                          />
                          <Button
                            type="button"
                            size="icon-xs"
                            variant="outline"
                            aria-label={gt("Save label name")}
                            disabled={renamePending || renameInput.trim().length === 0}
                            onClick={() => void submitRename(tag)}
                          >
                            <CheckIcon className="size-3.5" />
                          </Button>
                          <Button
                            type="button"
                            size="icon-xs"
                            variant="ghost-muted"
                            aria-label={gt("Cancel rename")}
                            disabled={renamePending}
                            onClick={cancelRename}
                          >
                            <XIcon className="size-3.5" />
                          </Button>
                        </div>
                        {renameError ? (
                          <p role="alert" className="text-xs text-destructive">
                            {renameError}
                          </p>
                        ) : null}
                      </div>
                    ) : (
                      <div key={tag} className="flex items-center justify-between gap-2">
                        <Label className="flex min-w-0 flex-1 items-start">
                          <Checkbox
                            aria-label={gt("Fold {label}", { label: tag })}
                            checked={folderTags.includes(tag)}
                            disabled={filtersDisabled}
                            onCheckedChange={(folded) => {
                              void changeFilter({ folderTag: tag, folded });
                            }}
                          />
                          <span className="min-w-0 break-words [overflow-wrap:anywhere]">{tag}</span>
                        </Label>
                        {canWriteSettings && canOperate && settings !== null ? (
                          <Button
                            type="button"
                            size="icon-xs"
                            variant="ghost-muted"
                            aria-label={gt("Rename {label}", { label: tag })}
                            disabled={!canRenameLabels}
                            onClick={() => startRename(tag)}
                          >
                            <PencilIcon className="size-3" />
                          </Button>
                        ) : null}
                      </div>
                    ),
                  )}
                </div>
                {folderChoices.length === 0 ? (
                  <p className="text-xs text-muted-foreground">
                    <T>No labels in this environment yet.</T>
                  </p>
                ) : null}
                {folderTags.length > 0 ? (
                  <div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={filtersDisabled}
                      onClick={() => {
                        void changeFilter({ resetFolders: true });
                      }}
                    >
                      <T>Clear folders</T>
                    </Button>
                  </div>
                ) : null}
              </section>
              <section
                aria-label={gt("Hide threads by label")}
                className="flex flex-col gap-3 border-t border-border pt-4"
              >
                <h3 className="text-sm font-medium">
                  <T>Hide threads by label</T>
                </h3>
                <p className="text-xs text-muted-foreground">
                  {gt(
                    "Hidden-label filters are shared by all clients connected to {environment}.",
                    { environment: environmentLabel },
                  )}
                </p>
                <Label className="flex items-start">
                  <Checkbox
                    checked={settings?.hideTaggedThreads ?? false}
                    disabled={filtersDisabled}
                    onCheckedChange={(enabled) => {
                      void changeFilter({ enabled });
                    }}
                  />
                  <span>
                    <T>Enable label exclusions</T>
                  </span>
                </Label>
                <p className="text-xs text-muted-foreground">
                  <T>
                    Hide threads with any selected label. Turning this off keeps your selections.
                  </T>
                </p>
                <div className="flex max-h-60 flex-col gap-2 overflow-y-auto">
                  {filterChoices.map((tag) => (
                    <Label key={tag} className="flex items-start">
                      <Checkbox
                        aria-label={gt("Exclude {label}", { label: tag })}
                        checked={excludedTags.includes(tag)}
                        disabled={filtersDisabled}
                        onCheckedChange={(excluded) => {
                          void changeFilter({ tag, excluded });
                        }}
                      />
                      <span className="min-w-0 break-words [overflow-wrap:anywhere]">{tag}</span>
                    </Label>
                  ))}
                </div>
                {filterChoices.length === 0 ? (
                  <p className="text-xs text-muted-foreground">
                    <T>No labels in this environment yet.</T>
                  </p>
                ) : null}
                {excludedTags.length > 0 ? (
                  <div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={filtersDisabled}
                      onClick={() => {
                        void changeFilter({ reset: true });
                      }}
                    >
                      <T>Clear exclusions</T>
                    </Button>
                  </div>
                ) : null}
                {!canWriteSettings ? (
                  <p role="alert" className="text-sm text-destructive">
                    <T>This connection cannot change environment settings.</T>
                  </p>
                ) : null}
                {settings === null ? (
                  <p role="status" className="text-sm text-muted-foreground">
                    <T>Environment settings are not available yet.</T>
                  </p>
                ) : null}
                {filterPending ? (
                  <p role="status" className="text-sm text-muted-foreground">
                    <T>Saving label filters…</T>
                  </p>
                ) : null}
                {filterError ? (
                  <p role="alert" className="text-sm text-destructive">
                    {filterError}
                  </p>
                ) : null}
              </section>
                </>
              ) : null}
              <p className="text-xs text-muted-foreground">
                <T>
                  Use #label to include or -#label to exclude in sidebar search. Labels match exact
                  spelling and case.
                </T>
              </p>
            </div>
          </DialogPanel>
          <DialogFooter>
            {threadRef !== null ? (
              <Button
                type="button"
                variant="ghost-muted"
                className="sm:mr-auto"
                onClick={() => setShowManagement((open) => !open)}
              >
                <Settings2Icon />
                {showManagement ? (
                  <T>Hide folders & filters</T>
                ) : (
                  <T>Manage folders & filters</T>
                )}
              </Button>
            ) : null}
            <Button type="button" disabled={saving} onClick={closeLabelsDialog}>
              <T>Done</T>
            </Button>
          </DialogFooter>
        </form>
      </DialogPopup>
    </Dialog>
  );
}
