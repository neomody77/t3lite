import type { ThreadLabelSummary } from "@t3tools/client-runtime/thread-tags";
import type { EnvironmentId } from "@t3tools/contracts";
import { useGT } from "gt-react";
import { CheckIcon, FolderIcon, HashIcon, XIcon } from "lucide-react";

import { openThreadLabelFilters } from "../ThreadLabelsDialog";
import { Menu, MenuItem, MenuPopup, MenuSeparator, MenuTrigger } from "../ui/menu";
import { SidebarHeaderIconButton } from "./SidebarThreadHeader";

export function SidebarLabelFilters({
  environments,
  labels,
  activeTag = null,
  onSelectTag,
}: {
  environments: ReadonlyArray<{ environmentId: EnvironmentId; label: string }>;
  labels?: ReadonlyArray<ThreadLabelSummary>;
  activeTag?: string | null;
  onSelectTag?: (tag: string | null) => void;
}) {
  const gt = useGT();
  const onlyEnvironment = environments.length === 1 ? environments[0] : undefined;
  if (labels === undefined) {
    if (onlyEnvironment) {
      return (
        <SidebarHeaderIconButton
          label={gt("Labels…")}
          onClick={() => openThreadLabelFilters(onlyEnvironment.environmentId)}
        >
          <HashIcon />
        </SidebarHeaderIconButton>
      );
    }
    return (
      <Menu>
        <MenuTrigger
          render={
            <SidebarHeaderIconButton label={gt("Labels…")} disabled={environments.length === 0} />
          }
        >
          <HashIcon />
        </MenuTrigger>
        <MenuPopup align="end">
          {environments.map((environment) => (
            <MenuItem
              key={environment.environmentId}
              onClick={() => openThreadLabelFilters(environment.environmentId)}
            >
              {environment.label}
            </MenuItem>
          ))}
        </MenuPopup>
      </Menu>
    );
  }
  const hasTopSection = activeTag !== null || labels.length > 0;
  return (
    <Menu>
      <MenuTrigger
        render={
          <SidebarHeaderIconButton label={gt("Labels…")} disabled={environments.length === 0} />
        }
      >
        <HashIcon />
        {activeTag !== null ? (
          <span
            aria-hidden
            className="pointer-events-none absolute top-1 right-1 size-1.5 rounded-full bg-primary"
          />
        ) : null}
      </MenuTrigger>
      <MenuPopup align="end" className="min-w-48">
        {activeTag !== null ? (
          <>
            <MenuItem onClick={() => onSelectTag?.(null)}>
              <XIcon aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
              <span className="min-w-0 flex-1 truncate">
                {gt("Clear #{label}", { label: activeTag })}
              </span>
            </MenuItem>
            {labels.length > 0 ? <MenuSeparator /> : null}
          </>
        ) : null}
        {labels.map((label) => {
          const Icon = label.isFolder ? FolderIcon : HashIcon;
          const selected = activeTag === label.tag;
          return (
            <MenuItem
              key={label.tag}
              onClick={() => onSelectTag?.(selected ? null : label.tag)}
            >
              <Icon aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
              <span className="min-w-0 flex-1 truncate">{label.tag}</span>
              <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                {label.count}
              </span>
              {selected ? (
                <CheckIcon aria-hidden className="size-3.5 shrink-0 text-primary" />
              ) : null}
            </MenuItem>
          );
        })}
        {hasTopSection ? <MenuSeparator /> : null}
        {onlyEnvironment ? (
          <MenuItem onClick={() => openThreadLabelFilters(onlyEnvironment.environmentId)}>
            {gt("Manage labels & folders…")}
          </MenuItem>
        ) : (
          environments.map((environment) => (
            <MenuItem
              key={environment.environmentId}
              onClick={() => openThreadLabelFilters(environment.environmentId)}
            >
              {gt("Manage {environment}…", { environment: environment.label })}
            </MenuItem>
          ))
        )}
      </MenuPopup>
    </Menu>
  );
}
