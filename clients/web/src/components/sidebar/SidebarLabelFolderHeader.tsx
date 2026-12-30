import { useDroppable } from "@dnd-kit/core";
import type { EnvironmentThreadShell } from "@t3tools/client-runtime/state/models";
import { scopedThreadKey, scopeThreadRef } from "@t3tools/client-runtime/environment";
import type { ContextMenuSource } from "@t3tools/contracts";
import { ChevronDownIcon, FolderIcon, FolderOpenIcon, SquarePenIcon } from "lucide-react";
import { msg, T, useGT, useMessages, Var } from "gt-react";
import { memo, useEffect, useRef } from "react";

import { cn } from "~/lib/utils";
import { contextMenuSourceOf } from "../../contextMenuSource";
import { useUiStateStore } from "../../uiStateStore";
import { resolveSidebarFolderDot, resolveThreadLastVisitedAt } from "../Sidebar.logic";
import { Button } from "../ui/button";
import { Tooltip, TooltipPopup, TooltipTrigger } from "../ui/tooltip";

export const SIDEBAR_LABEL_FOLDER_DROP_PREFIX = "label-folder:";

export function sidebarLabelFolderDropId(tag: string): string {
  return `${SIDEBAR_LABEL_FOLDER_DROP_PREFIX}${tag}`;
}

export function parseSidebarLabelFolderDropId(id: string): string | null {
  if (!id.startsWith(SIDEBAR_LABEL_FOLDER_DROP_PREFIX)) return null;
  const tag = id.slice(SIDEBAR_LABEL_FOLDER_DROP_PREFIX.length);
  return tag.length > 0 ? tag : null;
}

/** The label folder's sidebar tree row; its thread rows name it as their parent. */
export function sidebarLabelFolderRowId(tag: string): string {
  return `label-folder:${tag}`;
}

const FOLDER_DOT_CLASS_NAME = {
  attention: "bg-warning",
  failed: "bg-error",
  unread: "bg-success",
  working: "bg-info",
} as const;

const FOLDER_DOT_LABEL = {
  attention: msg(", needs you", { $context: "label folder status, read after its name" }),
  failed: msg(", failed", { $context: "label folder status, read after its name" }),
  unread: msg(", done", { $context: "label folder status, read after its name" }),
  working: msg(", working", { $context: "label folder status, read after its name" }),
} as const;

export const SidebarLabelFolderHeader = memo(function SidebarLabelFolderHeader(props: {
  tag: string;
  totalCount: number;
  collapsed: boolean;
  hiddenThreads: readonly EnvironmentThreadShell[];
  className?: string | undefined;
  isDropTarget?: boolean;
  isRenaming?: boolean;
  renamingName?: string | undefined;
  onRenamingNameChange?: (value: string) => void;
  onCommitRename?: (tag: string, nextName: string) => void;
  onCancelRename?: () => void;
  onToggle: (tag: string) => void;
  onNewThread?: (tag: string) => void;
  onContextMenu: (
    tag: string,
    position: { x: number; y: number },
    source: ContextMenuSource,
  ) => void;
}) {
  const gt = useGT();
  const m = useMessages();
  const { tag, totalCount, collapsed, hiddenThreads, isDropTarget = false, isRenaming = false } = props;
  const renameInputRef = useRef<HTMLInputElement | null>(null);
  const renameCommittedRef = useRef(false);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- focuses and selects the inline folder label rename input when entering rename mode
  useEffect(() => {
    if (!isRenaming) {
      renameCommittedRef.current = false;
      return;
    }
    const input = renameInputRef.current;
    if (!input) return;
    input.focus();
    input.select();
  }, [isRenaming]);
  const rowId = sidebarLabelFolderRowId(tag);
  const { setNodeRef } = useDroppable({ id: sidebarLabelFolderDropId(tag) });
  const localLastVisitedAtById = useUiStateStore((state) => state.threadLastVisitedAtById);
  const dot = collapsed
    ? resolveSidebarFolderDot(
        hiddenThreads.map((thread) => ({
          ...thread,
          lastVisitedAt: resolveThreadLastVisitedAt(
            thread.lastVisitedAt,
            localLastVisitedAtById[
              scopedThreadKey(scopeThreadRef(thread.environmentId, thread.id))
            ],
          ),
        })),
      )
    : null;
  const Icon = collapsed ? FolderIcon : FolderOpenIcon;

  return (
    <li
      ref={setNodeRef}
      data-testid="sidebar-label-folder"
      data-label-folder={tag}
      className={cn(
        "group/label-folder relative mx-0.5 h-8 list-none rounded-md ring-1 ring-inset",
        isDropTarget
          ? "bg-primary/15 ring-primary/40"
          : "bg-sidebar-accent/45 ring-sidebar-border/60",
        props.className,
      )}
    >
      {isRenaming ? (
        <form
          className="flex h-8 w-full items-center gap-2 rounded-md px-2"
          onClick={(event) => event.stopPropagation()}
          onPointerDown={(event) => event.stopPropagation()}
          onSubmit={(event) => {
            event.preventDefault();
            renameCommittedRef.current = true;
            props.onCommitRename?.(tag, props.renamingName ?? tag);
          }}
        >
          <Icon aria-hidden className="size-3.5 shrink-0 text-(--sidebar-icon-color)" />
          <input
            ref={renameInputRef}
            type="text"
            aria-label={gt("Rename {label}", { label: tag })}
            value={props.renamingName ?? tag}
            onChange={(event) => props.onRenamingNameChange?.(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Escape") {
                event.preventDefault();
                event.stopPropagation();
                renameCommittedRef.current = true;
                props.onCancelRename?.();
              }
            }}
            onBlur={() => {
              if (renameCommittedRef.current) return;
              props.onCancelRename?.();
            }}
            className="h-6 min-w-0 flex-1 rounded bg-background px-1.5 text-xs font-medium text-foreground ring-1 ring-inset ring-ring outline-none"
          />
        </form>
      ) : (
        <button
          type="button"
          data-sidebar-row={rowId}
          aria-expanded={!collapsed}
          onClick={() => props.onToggle(tag)}
          onContextMenu={(event) => {
            event.preventDefault();
            props.onContextMenu(
              tag,
              { x: event.clientX, y: event.clientY },
              contextMenuSourceOf(event),
            );
          }}
          className="flex h-8 w-full cursor-pointer items-center gap-2 rounded-md px-2 text-left text-xs font-medium text-sidebar-foreground/85 outline-none hover:bg-sidebar-row-hover focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
        >
          <Icon aria-hidden className="size-3.5 shrink-0 text-(--sidebar-icon-color)" />
          <span className="min-w-0 flex-1 truncate">{tag}</span>
          {dot ? (
            <span className={cn("size-1.5 shrink-0 rounded-full", FOLDER_DOT_CLASS_NAME[dot])}>
              <span className="sr-only">{m(FOLDER_DOT_LABEL[dot])}</span>
            </span>
          ) : null}
          {collapsed && totalCount > 0 ? (
            <span
              className={cn(
                "shrink-0 font-normal tabular-nums text-sidebar-muted-foreground",
                props.onNewThread &&
                  "group-hover/label-folder:invisible group-has-[[data-sidebar-action-for]:focus]/label-folder:invisible pointer-coarse:invisible",
              )}
            >
              {totalCount}
            </span>
          ) : null}
          <ChevronDownIcon
            aria-hidden
            className={cn(
              "size-3 shrink-0 text-sidebar-muted-foreground transition-transform",
              collapsed && "-rotate-90",
            )}
          />
        </button>
      )}
      {!isRenaming && props.onNewThread ? (
        <span className="absolute inset-y-0 right-6 flex items-center opacity-0 focus-within:opacity-100 group-hover/label-folder:opacity-100 pointer-coarse:opacity-100">
          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  data-sidebar-action-for={rowId}
                  size="icon-xs"
                  variant="ghost-muted"
                  aria-label={gt("New thread in {folder}", { folder: tag })}
                  onClick={() => props.onNewThread?.(tag)}
                />
              }
            >
              <SquarePenIcon aria-hidden />
            </TooltipTrigger>
            <TooltipPopup>
              <T>
                New thread in <Var>{tag}</Var>
              </T>
            </TooltipPopup>
          </Tooltip>
        </span>
      ) : null}
    </li>
  );
});
