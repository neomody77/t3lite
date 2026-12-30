import {
  filterFilesystemBrowseEntries,
  getFilesystemBrowsePath,
  getFilesystemBrowseTabCompletion,
} from "@t3tools/client-runtime/state/filesystem";
import { useAtomValue } from "@effect/atom-react";
import { T, useGT } from "gt-react";
import { ArrowUpIcon, FolderIcon, FolderOpenIcon, HistoryIcon } from "lucide-react";
import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
} from "react";

import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogPopup,
  DialogTitle,
} from "~/components/ui/dialog";
import { Input } from "~/components/ui/input";
import { cn } from "~/lib/utils";
import { useRightPanelStore } from "~/rightPanelStore";
import { filesystemEnvironment } from "~/state/filesystem";
import {
  readRecentSidebarFolders,
  recordRecentSidebarFolder,
  useOpenFolderDialogStore,
  type OpenFolderDialogRequest,
} from "./openFolderDialogStore";

function normalizeBrowseInitialPath(raw: string | undefined): string {
  const trimmed = (raw ?? "").trim();
  if (!trimmed) return "~/";
  if (trimmed === "/" || trimmed.endsWith("/") || trimmed.endsWith("\\")) return trimmed;
  return `${trimmed}/`;
}

function OpenFolderDialogContent(props: {
  readonly request: OpenFolderDialogRequest;
  readonly onClose: () => void;
}) {
  const gt = useGT();
  const { request, onClose } = props;
  const inputRef = useRef<HTMLInputElement>(null);
  const [query, setQuery] = useState(() =>
    normalizeBrowseInitialPath(request.initialPath || request.workspaceRoot || "~/"),
  );
  const [highlightIndex, setHighlightIndex] = useState(0);
  const [recentFolders] = useState<string[]>(() => readRecentSidebarFolders());

  const browseState = getFilesystemBrowsePath(query, navigator.platform, true);
  const browseAtom = useMemo(
    () =>
      filesystemEnvironment.browse({
        environmentId: request.environmentId,
        input: {
          partialPath: browseState.isBrowsing ? browseState.directoryPath || query : query || "~/",
        },
      }),
    [browseState.directoryPath, browseState.isBrowsing, query, request.environmentId],
  );
  const browseResult = useAtomValue(browseAtom);
  const rawEntries = browseResult._tag === "Success" ? browseResult.value.entries : [];
  const parentPath = browseResult._tag === "Success" ? browseResult.value.parentPath : null;
  const { visibleEntries } = useMemo(
    () => filterFilesystemBrowseEntries(rawEntries, browseState.filterQuery),
    [browseState.filterQuery, rawEntries],
  );
  const clampedHighlight =
    visibleEntries.length === 0 ? -1 : Math.min(highlightIndex, visibleEntries.length - 1);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- focuses the path input when the dialog opens
  useEffect(() => {
    inputRef.current?.focus();
    const len = inputRef.current?.value.length ?? 0;
    inputRef.current?.setSelectionRange(len, len);
  }, []);

  const commitPath = (targetPath: string) => {
    const cleaned = targetPath.trim();
    if (!cleaned) return;
    recordRecentSidebarFolder(cleaned);
    const store = useRightPanelStore.getState();
    if (request.mode === "switch" && request.surfaceId) {
      store.setFolderRoot(request.threadRef, request.surfaceId, cleaned);
    } else {
      store.openFolder(request.threadRef, cleaned, { focus: true });
    }
    onClose();
  };

  const navigateUp = () => {
    if (browseState.parentPath !== null) {
      setQuery(browseState.parentPath);
      setHighlightIndex(0);
    }
  };

  const handleKeyDown = (event: ReactKeyboardEvent<HTMLInputElement>) => {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (visibleEntries.length > 0) {
        setHighlightIndex((current) => (current + 1) % visibleEntries.length);
      }
      return;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      if (visibleEntries.length > 0) {
        setHighlightIndex(
          (current) => (current - 1 + visibleEntries.length) % visibleEntries.length,
        );
      }
      return;
    }
    if (event.key === "Tab") {
      const completion = getFilesystemBrowseTabCompletion(visibleEntries, browseState.filterQuery);
      if (completion) {
        event.preventDefault();
        const sep = browseState.directoryPath.endsWith("/") ? "" : "/";
        setQuery(
          `${browseState.directoryPath}${sep}${completion.name}${completion.isComplete ? "/" : ""}`,
        );
        setHighlightIndex(0);
      }
      return;
    }
    if (event.key === "Enter") {
      event.preventDefault();
      const target =
        event.shiftKey && clampedHighlight >= 0
          ? visibleEntries[clampedHighlight]?.fullPath
          : query.trim();
      if (target) commitPath(target);
    }
  };

  const quickPaths = useMemo(() => {
    const out: Array<{ label: string; path: string; isProject?: boolean }> = [];
    const seen = new Set<string>();
    if (request.workspaceRoot) {
      seen.add(request.workspaceRoot);
      out.push({ label: gt("Project root"), path: request.workspaceRoot, isProject: true });
    }
    for (const folder of recentFolders) {
      if (seen.has(folder)) continue;
      seen.add(folder);
      out.push({ label: folder.split(/[\\/]/).filter(Boolean).at(-1) || folder, path: folder });
    }
    return out;
  }, [gt, recentFolders, request.workspaceRoot]);

  const trimmedQuery = query.trim();

  return (
    <DialogPopup className="max-w-lg">
      <DialogHeader>
        <DialogTitle>
          {request.mode === "switch" ? gt("Switch folder") : gt("Open folder in sidebar")}
        </DialogTitle>
        <DialogDescription>
          <T>Browse any directory on this host. Files refresh automatically on change.</T>
        </DialogDescription>
      </DialogHeader>
      <DialogPanel className="flex flex-col gap-3">
        <div className="flex items-center gap-1.5">
          <Button
            type="button"
            variant="outline"
            size="icon"
            aria-label={gt("Parent directory")}
            disabled={!browseState.canBrowseUp}
            onClick={navigateUp}
          >
            <ArrowUpIcon className="size-4" />
          </Button>
          <Input
            ref={inputRef}
            value={query}
            placeholder={gt("~/path/to/folder or /absolute/path")}
            spellCheck={false}
            autoComplete="off"
            aria-label={gt("Folder path")}
            onChange={(event) => {
              setQuery(event.target.value);
              setHighlightIndex(0);
            }}
            onKeyDown={handleKeyDown}
          />
        </div>

        <div className="max-h-56 overflow-y-auto rounded-md border border-border/70 bg-muted/20 p-1">
          {browseResult._tag === "Failure" ? (
            <div className="px-2.5 py-4 text-center text-xs text-destructive">
              <T>Unable to list this directory.</T>
            </div>
          ) : browseResult._tag === "Initial" ||
            (browseResult.waiting && rawEntries.length === 0) ? (
            <div className="px-2.5 py-4 text-center text-xs text-muted-foreground">
              <T>Loading directories…</T>
            </div>
          ) : visibleEntries.length === 0 ? (
            <div className="px-2.5 py-4 text-center text-xs text-muted-foreground">
              <T>No subdirectories found.</T>
            </div>
          ) : (
            <div className="flex flex-col gap-0.5" role="listbox" aria-label={gt("Subdirectories")}>
              {visibleEntries.map((entry, index) => (
                <button
                  key={entry.fullPath}
                  type="button"
                  role="option"
                  aria-selected={index === clampedHighlight}
                  className={cn(
                    "flex w-full items-center gap-2 rounded-sm px-2 py-1.5 text-left text-xs transition-colors hover:bg-accent",
                    index === clampedHighlight && "bg-accent text-accent-foreground",
                  )}
                  onMouseEnter={() => setHighlightIndex(index)}
                  onClick={() => {
                    setQuery(entry.fullPath.endsWith("/") ? entry.fullPath : `${entry.fullPath}/`);
                    setHighlightIndex(0);
                    inputRef.current?.focus();
                  }}
                  onDoubleClick={() => commitPath(entry.fullPath)}
                >
                  <FolderIcon className="size-3.5 shrink-0 text-muted-foreground" />
                  <span className="min-w-0 flex-1 truncate">{entry.name}</span>
                  <span className="hidden shrink-0 text-2xs text-muted-foreground sm:inline">
                    {gt("Enter")}
                  </span>
                </button>
              ))}
            </div>
          )}
        </div>

        {quickPaths.length > 0 ? (
          <div className="flex flex-col gap-1">
            <div className="flex items-center gap-1 text-2xs font-medium text-muted-foreground">
              <HistoryIcon className="size-3" />
              <T>Quick access</T>
            </div>
            <div className="flex flex-wrap gap-1.5">
              {quickPaths.map((item) => (
                <button
                  key={item.path}
                  type="button"
                  title={item.path}
                  onClick={() => commitPath(item.path)}
                  className="inline-flex max-w-full cursor-pointer items-center gap-1 rounded-md border border-border/70 bg-background px-2 py-1 text-xs text-foreground transition-colors hover:bg-accent"
                >
                  <FolderOpenIcon className="size-3 shrink-0 text-muted-foreground" />
                  <span className="truncate">{item.label}</span>
                </button>
              ))}
            </div>
          </div>
        ) : null}
      </DialogPanel>
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>
          <T>Cancel</T>
        </Button>
        <Button
          type="button"
          disabled={trimmedQuery.length === 0}
          onClick={() => commitPath(parentPath && trimmedQuery.endsWith("/") ? parentPath : trimmedQuery)}
        >
          {request.mode === "switch" ? gt("Switch folder") : gt("Open folder")}
        </Button>
      </DialogFooter>
    </DialogPopup>
  );
}

export function OpenFolderDialogHost() {
  const request = useOpenFolderDialogStore((state) => state.request);
  const close = useOpenFolderDialogStore((state) => state.close);

  return (
    <Dialog
      open={request !== null}
      onOpenChange={(open) => {
        if (!open) close();
      }}
    >
      {request !== null ? (
        <OpenFolderDialogContent
          key={`${request.environmentId}:${request.mode}:${request.surfaceId ?? ""}:${request.initialPath ?? ""}`}
          request={request}
          onClose={close}
        />
      ) : null}
    </Dialog>
  );
}
