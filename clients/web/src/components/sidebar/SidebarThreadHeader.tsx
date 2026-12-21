import { T, useGT } from "gt-react";
import { PlusIcon, SearchIcon, XIcon } from "lucide-react";
import {
  type ComponentProps,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  type RefObject,
} from "react";

import { cn } from "~/lib/utils";
import { Button } from "../ui/button";
import { SidebarInput, SidebarMenuButton } from "../ui/sidebar";
import { Tooltip, TooltipPopup, TooltipTrigger } from "../ui/tooltip";

export interface SidebarThreadHeaderProps {
  hasProjects: boolean;
  projectScope: ReactNode;
  labelFilters?: ReactNode;
  onNewThread: (event: ReactMouseEvent) => void;
  newThreadDisabled: boolean;
  newThreadShortcutLabel: string | null | undefined;
  newThreadInProjectShortcutLabel: string | null | undefined;
  showNewThreadInProjectHint: boolean;
  searchOpen?: boolean;
  onCloseSearch?: () => void;
  searchInputRef: RefObject<HTMLInputElement | null>;
  searchQuery: string;
  onSearchQueryChange: (value: string) => void;
  onSearchKeyDown: (event: ReactKeyboardEvent<HTMLInputElement>) => void;
  isSearching: boolean;
  searchResultCount: number;
  activeSearchResultIndex: number;
  onClearSearch: () => void;
}

export function SidebarThreadHeader({
  hasProjects,
  projectScope,
  labelFilters,
  onNewThread,
  newThreadDisabled,
  newThreadShortcutLabel,
  newThreadInProjectShortcutLabel,
  showNewThreadInProjectHint,
  searchOpen = false,
  onCloseSearch,
  searchInputRef,
  searchQuery,
  onSearchQueryChange,
  onSearchKeyDown,
  isSearching,
  searchResultCount,
  activeSearchResultIndex,
  onClearSearch,
}: SidebarThreadHeaderProps) {
  const gt = useGT();
  const showSearchRow = searchOpen || isSearching;
  const resultsVisible = isSearching && searchResultCount > 0;
  // Shrinking results can remove the active option; never leave aria-activedescendant pointing at it.
  const activeResultExists = resultsVisible && activeSearchResultIndex < searchResultCount;
  const newThreadLabel = newThreadShortcutLabel
    ? gt("New thread ({shortcut})", { shortcut: newThreadShortcutLabel })
    : gt("New thread");

  return (
    <div className="flex flex-col">
      <Tooltip>
        <TooltipTrigger
          render={
            <button
              type="button"
              disabled={newThreadDisabled}
              onClick={onNewThread}
              aria-label={gt("New thread")}
              className="flex h-9 w-full cursor-pointer items-center gap-2 rounded-xl border border-border/80 bg-background px-3 text-[13.5px] font-medium text-sidebar-foreground shadow-[0_1px_2px_rgb(0_0_0/4%)] transition-colors hover:bg-sidebar-row-active disabled:pointer-events-none disabled:opacity-50 dark:border-border/70 dark:bg-card/80 dark:hover:bg-card"
            />
          }
        >
          <PlusIcon className="size-4 shrink-0 text-sidebar-muted-foreground" />
          <span className="truncate">
            <T>New conversation</T>
          </span>
        </TooltipTrigger>
        <TooltipPopup side="right">
          {showNewThreadInProjectHint ? (
            <span className="flex flex-col gap-0.5">
              <span>{newThreadLabel}</span>
              <span className="text-muted-foreground">
                {newThreadInProjectShortcutLabel
                  ? gt("New thread in current project: Shift+click ({shortcut})", {
                      shortcut: newThreadInProjectShortcutLabel,
                    })
                  : gt("New thread in current project: Shift+click")}
              </span>
            </span>
          ) : (
            newThreadLabel
          )}
        </TooltipPopup>
      </Tooltip>

      {showSearchRow ? (
        <div className="mt-2 flex items-center gap-1">
          <div className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-lg bg-background/80 px-2 py-1.5 text-sm font-medium text-sidebar-muted-foreground ring-1 ring-inset ring-border/70 hover:bg-sidebar-row-hover hover:text-sidebar-foreground focus-within:bg-background focus-within:text-sidebar-foreground focus-within:ring-ring/70 dark:bg-card/60">
            <SearchIcon className="size-3.5 shrink-0 text-(--sidebar-icon-color)" />
            <SidebarInput
              ref={searchInputRef}
              nativeInput
              type="search"
              value={searchQuery}
              onChange={(event) => onSearchQueryChange(event.currentTarget.value)}
              onKeyDown={onSearchKeyDown}
              placeholder={gt("Search or #label")}
              aria-description={gt(
                "Use #label to include or -#label to exclude an exact, case-sensitive label.",
              )}
              aria-label={gt("Search threads")}
              role="combobox"
              aria-autocomplete="list"
              aria-expanded={resultsVisible}
              aria-controls={resultsVisible ? "sidebar-thread-search-results" : undefined}
              aria-activedescendant={
                activeResultExists
                  ? `sidebar-thread-search-result-${activeSearchResultIndex}`
                  : undefined
              }
              className="min-w-0 flex-1"
            />
            {isSearching || onCloseSearch ? (
              <Button
                type="button"
                size="icon-micro"
                variant="ghost-muted"
                className="shrink-0"
                aria-label={gt("Clear thread search")}
                onClick={() => {
                  onClearSearch();
                  onCloseSearch?.();
                }}
              >
                <XIcon className="size-3" />
              </Button>
            ) : null}
          </div>
          <div className="flex shrink-0 items-center">
            {hasProjects ? projectScope : null}
            {labelFilters}
          </div>
        </div>
      ) : (
        <div className="mt-2 flex items-center justify-between px-1.5">
          <span className="text-xs font-medium text-sidebar-muted-foreground">
            <T>Threads</T>
          </span>
          <div className="flex shrink-0 items-center gap-0.5">
            {hasProjects ? projectScope : null}
            {labelFilters}
          </div>
        </div>
      )}
    </div>
  );
}

export function SidebarHeaderIconButton({
  label,
  tooltip = label,
  className,
  children,
  ...rest
}: {
  label: string;
  tooltip?: ReactNode;
  className?: string | undefined;
  children?: ReactNode;
} & Omit<
  ComponentProps<typeof SidebarMenuButton>,
  "children" | "className" | "tooltip" | "isActive" | "aria-label"
>) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <SidebarMenuButton
            size="icon"
            type="button"
            aria-label={label}
            {...rest}
            className={cn("relative size-7 shrink-0", className)}
          />
        }
      >
        {children}
        <span
          aria-hidden
          className="pointer-events-none absolute left-1/2 top-1/2 size-[max(100%,3rem)] -translate-1/2 pointer-fine:hidden"
        />
      </TooltipTrigger>
      <TooltipPopup side="top">{tooltip}</TooltipPopup>
    </Tooltip>
  );
}
