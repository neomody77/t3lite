import { useAtomValue } from "@effect/atom-react";
import { AsyncResult } from "effect/reactivity";
import { useMemo } from "react";

import { mobilePreferencesAtom, saveMobilePreferences } from "../../state/preferences";
import { useAtomCommand } from "../../state/use-atom-command";

const EMPTY_FOLDERS: ReadonlyArray<string> = [];

export function useThreadListV2ShelfPreferences() {
  const preferencesResult = useAtomValue(mobilePreferencesAtom);
  const savePreferences = useAtomCommand(saveMobilePreferences);
  const loaded = AsyncResult.isSuccess(preferencesResult);
  const snoozedShelfExpanded =
    loaded && preferencesResult.value.threadListSnoozedShelfExpanded === true;
  const settledShelfExpanded =
    loaded && preferencesResult.value.threadListSettledShelfExpanded === true;
  // Folders organize threads now, so the Working shelf is retired and sessions stay in place.
  const workingShelfEnabled = false;
  const workingShelfExpanded =
    loaded && preferencesResult.value.threadListWorkingShelfExpanded === true;
  const expandedLabelFoldersList = loaded
    ? (preferencesResult.value.threadListExpandedLabelFolders ?? EMPTY_FOLDERS)
    : EMPTY_FOLDERS;
  const expandedLabelFoldersKey = expandedLabelFoldersList.join("\0");
  const expandedLabelFolders = useMemo(
    () => new Set(expandedLabelFoldersList),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- keyed by joined values for stable Set identity
    [expandedLabelFoldersKey],
  );

  // Transforms read optimistic state so same-frame presses toggle twice.
  const toggleSnoozedShelf = () => {
    if (!loaded) return;
    void savePreferences({
      transform: (current) => ({
        threadListSnoozedShelfExpanded: current.threadListSnoozedShelfExpanded !== true,
      }),
    });
  };
  const toggleSettledShelf = () => {
    if (!loaded) return;
    void savePreferences({
      transform: (current) => ({
        threadListSettledShelfExpanded: current.threadListSettledShelfExpanded !== true,
      }),
    });
  };
  const toggleWorkingShelf = () => {
    if (!loaded) return;
    void savePreferences({
      transform: (current) => ({
        threadListWorkingShelfExpanded: current.threadListWorkingShelfExpanded !== true,
      }),
    });
  };
  const toggleLabelFolder = (tag: string) => {
    if (!loaded) return;
    void savePreferences({
      transform: (current) => {
        const previous = current.threadListExpandedLabelFolders ?? [];
        return {
          threadListExpandedLabelFolders: previous.includes(tag)
            ? previous.filter((item) => item !== tag)
            : [...previous, tag],
        };
      },
    });
  };
  const renameLabelFolder = (oldTag: string, newTag: string) => {
    if (!loaded) return;
    void savePreferences({
      transform: (current) => {
        const previous = current.threadListExpandedLabelFolders ?? [];
        if (!previous.includes(oldTag)) return {};
        return {
          threadListExpandedLabelFolders: [
            ...new Set(previous.map((item) => (item === oldTag ? newTag : item))),
          ],
        };
      },
    });
  };

  return {
    loaded,
    settledShelfExpanded,
    snoozedShelfExpanded,
    workingShelfEnabled,
    workingShelfExpanded,
    expandedLabelFolders,
    toggleSettledShelf,
    toggleSnoozedShelf,
    toggleWorkingShelf,
    toggleLabelFolder,
    renameLabelFolder,
  } as const;
}
