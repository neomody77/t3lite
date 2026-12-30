import {
  ArrowLeftIcon,
  ArrowRightIcon,
  LayoutDashboardIcon,
  SearchIcon,
  SettingsIcon,
  SlidersHorizontalIcon,
} from "lucide-react";
import type { ReactNode } from "react";
import { T, useGT } from "gt-react";
import { memo } from "react";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";

import { useAtomValue } from "@effect/atom-react";
import {
  updateClientSettings,
  useClientSettings,
  useEnvironmentIdentificationMode,
} from "../../hooks/useSettings";
import { shortcutLabelForCommand } from "../../keybindings";
import {
  navigateHistory,
  useCanNavigateHistory,
  type HistoryDirection,
} from "../../navigationHistory";
import { environmentServerConfigsAtom, primaryServerKeybindingsAtom } from "../../state/server";
import { resolveActiveDashboardTarget } from "../../lib/dashboardTarget";
import { resolvePluginIcon } from "../plugins/pluginIcons";
import { cn } from "../../lib/utils";
import { T3AppIcon } from "../T3AppIcon";
import { T3Wordmark } from "../T3Wordmark";
import {
  resolveEnvironmentIdentificationPillLabel,
  resolveSidebarStageBackdropVariant,
  SidebarStageBackdrop,
  useEnvironmentStageLabel,
} from "../SidebarStageBackdrop";
import { Badge } from "../ui/badge";
import { Button } from "../ui/button";
import {
  Menu,
  MenuCheckboxItem,
  MenuGroup,
  MenuGroupLabel,
  MenuItem,
  MenuPopup,
  MenuSeparator,
  MenuTrigger,
} from "../ui/menu";
import {
  SidebarFooter,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarTrigger,
  useSidebar,
} from "../ui/sidebar";
import { Tooltip, TooltipPopup, TooltipTrigger } from "../ui/tooltip";
import { isSidebarUtilityPage, useNavigateToMainApp } from "./mainAppLocation";
import { SidebarThreadUndoNotice } from "./SidebarThreadUndoNotice";
import { SidebarProviderUpdatePill } from "./SidebarProviderUpdatePill";
import { NativeMacUpdatePill } from "./NativeMacUpdatePill";
import { SidebarUpdateArchitectureWarning, SidebarUpdatePill } from "./SidebarUpdatePill";
import { observeResize } from "~/lib/observeResize";

export const SidebarChromeHeader = memo(function SidebarChromeHeader({
  isElectron,
  searchOpen = false,
  onToggleSearch,
}: {
  isElectron: boolean;
  searchOpen?: boolean;
  onToggleSearch?: () => void;
}) {
  const stageLabel = useEnvironmentStageLabel();
  const environmentIdentificationMode = useEnvironmentIdentificationMode();
  const gt = useGT();
  const navigate = useNavigate();
  const serverConfigs = useAtomValue(environmentServerConfigsAtom);
  const dashboardTarget = resolveActiveDashboardTarget(serverConfigs);
  const isDashboardActive = useLocation({
    select: (loc) =>
      (loc.pathname === "/" && dashboardTarget !== null) ||
      (loc.pathname === "/plugins/wiki" &&
        new URLSearchParams(loc.searchStr).get("page") === "dashboard"),
  });
  const backdropVariant = resolveSidebarStageBackdropVariant(
    stageLabel,
    environmentIdentificationMode,
  );
  const pillLabel =
    environmentIdentificationMode === "pill"
      ? resolveEnvironmentIdentificationPillLabel(stageLabel)
      : null;

  return (
    <div
      className={cn(
        "relative flex h-[var(--workspace-topbar-height)] shrink-0 flex-row items-center gap-2 pr-2",
        isElectron && "drag-region",
      )}
    >
      {backdropVariant ? <SidebarStageBackdrop variant={backdropVariant} /> : null}
      <div className="relative top-[calc(var(--workspace-controls-top)-env(safe-area-inset-top))] z-10 ml-[calc(var(--workspace-controls-left)+1px-env(safe-area-inset-left))] flex shrink-0 items-center md:hidden">
        <SidebarTrigger
          variant={backdropVariant ? "media-navigation" : "ghost"}
          className="relative top-auto translate-y-0"
          aria-label={gt("Toggle main sidebar")}
        />
      </div>
      <div className="relative z-10 flex h-8 min-w-0 flex-1 items-center gap-1 overflow-hidden">
        <div className="flex shrink-0 items-center md:ml-[var(--workspace-titlebar-content-left)]">
          <div className="flex items-center md:hidden">
            <SidebarBrand onBackdrop={backdropVariant !== null} />
          </div>
          <div className="hidden items-center gap-0.5 md:flex">
            <HistoryNavigationButton direction="back" onBackdrop={backdropVariant !== null} />
            <HistoryNavigationButton direction="forward" onBackdrop={backdropVariant !== null} />
            {onToggleSearch ? (
              <Tooltip>
                <TooltipTrigger
                  render={
                    <Button
                      aria-label={gt("Search threads")}
                      aria-pressed={searchOpen}
                      className={cn(
                        "[-webkit-app-region:no-drag]",
                        searchOpen &&
                          (backdropVariant
                            ? "bg-white/20 text-white"
                            : "bg-sidebar-row-active text-sidebar-foreground"),
                        backdropVariant && "relative top-auto translate-y-0",
                      )}
                      onClick={onToggleSearch}
                      size="icon-sm"
                      variant={backdropVariant ? "media-navigation" : "ghost"}
                    />
                  }
                >
                  <SearchIcon className="size-3.5" />
                </TooltipTrigger>
                <TooltipPopup side="bottom">{gt("Search threads")}</TooltipPopup>
              </Tooltip>
            ) : null}
            <Tooltip>
              <TooltipTrigger
                render={
                  <Button
                    aria-label={gt("Dashboard")}
                    aria-pressed={isDashboardActive}
                    className={cn(
                      "[-webkit-app-region:no-drag]",
                      isDashboardActive &&
                        (backdropVariant
                          ? "bg-white/20 text-white"
                          : "bg-sidebar-row-active text-sidebar-foreground"),
                      backdropVariant && "relative top-auto translate-y-0",
                    )}
                    onClick={() => {
                      void navigate({ to: "/" });
                    }}
                    size="icon-sm"
                    variant={backdropVariant ? "media-navigation" : "ghost"}
                  />
                }
              >
                <LayoutDashboardIcon className="size-3.5" />
              </TooltipTrigger>
              <TooltipPopup side="bottom">{gt("Dashboard")}</TooltipPopup>
            </Tooltip>
          </div>
        </div>
        {pillLabel ? (
          <div className="ml-1 flex h-7 items-center">
            <Badge data-environment-identification="pill" size="sm" variant="secondary">
              {pillLabel}
            </Badge>
          </div>
        ) : null}
      </div>
    </div>
  );
});

export function SidebarBrandWidthProbe({
  isElectron: _isElectron,
  onWidthChange,
}: {
  isElectron: boolean;
  onWidthChange: (width: number) => void;
}) {
  const observeWidth = (probe: HTMLDivElement) => {
    return observeResize(probe, ([entry]) => {
      if (entry) onWidthChange(entry.borderBoxSize[0]?.inlineSize ?? probe.offsetWidth);
    });
  };

  return (
    <div
      aria-hidden="true"
      className="pointer-events-none invisible fixed top-0 left-0 flex w-max border-r border-transparent pr-3"
      ref={observeWidth}
    >
      <div className="ml-[var(--workspace-titlebar-content-left)] flex gap-0.5">
        <div className="w-[calc(4*var(--workspace-titlebar-control-size))]" />
      </div>
    </div>
  );
}

function HistoryNavigationButton({
  direction,
  onBackdrop,
}: {
  direction: HistoryDirection;
  onBackdrop: boolean;
}) {
  const keybindings = useAtomValue(primaryServerKeybindingsAtom);
  const enabled = useCanNavigateHistory(direction);
  const gt = useGT();
  const label = direction === "back" ? gt("Go back") : gt("Go forward");
  const shortcutLabel = shortcutLabelForCommand(
    keybindings,
    direction === "back" ? "navigation.back" : "navigation.forward",
  );
  const Icon = direction === "back" ? ArrowLeftIcon : ArrowRightIcon;
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            aria-label={label}
            className={cn(
              "[-webkit-app-region:no-drag]",
              onBackdrop && "relative top-auto translate-y-0",
            )}
            disabled={!enabled}
            onClick={() => navigateHistory(direction)}
            size="icon-sm"
            variant={onBackdrop ? "media-navigation" : "ghost"}
          />
        }
      >
        <Icon className="size-3.5" />
      </TooltipTrigger>
      <TooltipPopup side="bottom">
        {label}
        {shortcutLabel ? ` (${shortcutLabel})` : ""}
      </TooltipPopup>
    </Tooltip>
  );
}

function SidebarBrand({ onBackdrop }: { onBackdrop: boolean }) {
  const gt = useGT();
  return (
    <Link
      aria-label={gt("t3lite home")}
      className={cn(
        "relative z-10 ml-[var(--workspace-titlebar-content-left)] hidden h-7 w-fit min-w-0 shrink-0 items-center overflow-hidden rounded-md outline-hidden ring-ring focus-visible:ring-2 focus-visible:ring-inset md:flex",
        onBackdrop ? "text-white" : "text-foreground",
      )}
      to="/"
    >
      <SidebarBrandMark onBackdrop={onBackdrop} />
    </Link>
  );
}

export function SidebarBrandMark({ onBackdrop }: { onBackdrop: boolean }) {
  return (
    <span className="inline-flex min-w-0 items-center gap-1 text-sm font-medium tracking-tight">
      {onBackdrop ? (
        <T3Wordmark className="size-4 shrink-0 text-white" />
      ) : (
        <T3AppIcon className="size-4 shrink-0 rounded-sm" />
      )}
      <span
        className={cn(
          "truncate [text-box:trim-both_cap_alphabetic] supports-[text-box:trim-both_cap_alphabetic]:py-1",
          onBackdrop ? "text-white" : "text-foreground",
        )}
      >
        {"t3lite"}
      </span>
    </span>
  );
}

function SidebarUtilityItem({
  icon,
  label,
  isActive = false,
  onClick,
}: {
  icon: ReactNode;
  label: string;
  isActive?: boolean;
  onClick: () => void;
}) {
  return (
    <SidebarMenuItem className="shrink-0">
      <Tooltip>
        <TooltipTrigger
          render={
            <SidebarMenuButton
              aria-label={label}
              isActive={isActive}
              onClick={onClick}
              size="icon"
            >
              {icon}
            </SidebarMenuButton>
          }
        />
        <TooltipPopup side="top">{label}</TooltipPopup>
      </Tooltip>
    </SidebarMenuItem>
  );
}

const SidebarUtilityMenu = memo(function SidebarUtilityMenu() {
  const navigate = useNavigate();
  const navigateToMainApp = useNavigateToMainApp();
  const gt = useGT();
  const { isMobile, setOpenMobile } = useSidebar();
  const pathname = useLocation({
    select: (location) => location.pathname,
  });
  const isOnUtilityPage = isSidebarUtilityPage(pathname);
  const serverConfigs = useAtomValue(environmentServerConfigsAtom);
  const hiddenSidebarPluginIds = useClientSettings((s) => s.hiddenSidebarPluginIds);
  const hiddenPluginSet = new Set(hiddenSidebarPluginIds);
  const allPluginPages = [...serverConfigs.entries()]
    .flatMap(([environmentId, config]) =>
      (config.plugins ?? [])
        .filter((plugin) => plugin.enabled)
        .flatMap((plugin) =>
          plugin.sidebarPages
            .filter((page) => !(plugin.id === "wiki" && page.id === "dashboard"))
            .map((page) => ({
              environmentId,
              pluginId: plugin.id,
              pluginName: plugin.name,
              pageId: page.id,
              title: page.title,
              icon: page.icon,
              order: page.order ?? 100,
            })),
        ),
    )
    .toSorted((a, b) => a.order - b.order || a.title.localeCompare(b.title));
  const pluginPages = allPluginPages.filter((item) => !hiddenPluginSet.has(item.pluginId));
  const pluginShortcutOptions = [
    ...new Map(allPluginPages.map((item) => [item.pluginId, item])).values(),
  ];
  const togglePluginShortcut = (pluginId: string, show: boolean) => {
    const next = new Set(hiddenSidebarPluginIds);
    if (show) next.delete(pluginId);
    else next.add(pluginId);
    void updateClientSettings({ hiddenSidebarPluginIds: [...next] });
  };
  const closeMobileSidebar = () => {
    if (isMobile) {
      setOpenMobile(false);
    }
  };
  const handleSettingsClick = () => {
    closeMobileSidebar();
    void navigate({ to: "/settings" });
  };

  const handleBackClick = () => {
    closeMobileSidebar();
    void navigateToMainApp();
  };

  return (
    <SidebarMenu className="flex-row items-center">
      {isOnUtilityPage ? (
        <SidebarUtilityItem
          icon={<ArrowLeftIcon />}
          label={gt("Back")}
          onClick={handleBackClick}
        />
      ) : null}
      <SidebarUtilityItem
        icon={<SettingsIcon />}
        label={gt("Settings")}
        onClick={handleSettingsClick}
      />
      {pluginPages.map((item) => {
        const Icon = resolvePluginIcon(item.icon);
        const multipleEnvs =
          new Set(
            allPluginPages
              .filter((candidate) => candidate.pluginId === item.pluginId)
              .map((candidate) => candidate.environmentId),
          ).size > 1;
        const search: Record<string, string> = {
          ...(multipleEnvs ? { env: item.environmentId } : {}),
          ...(item.pageId === item.pluginId ? {} : { page: item.pageId }),
        };
        const isActive =
          pathname === `/plugins/${item.pluginId}` ||
          pathname.startsWith(`/plugins/${item.pluginId}/`);
        return (
          <SidebarUtilityItem
            key={`${item.environmentId}:${item.pluginId}:${item.pageId}`}
            icon={<Icon />}
            label={item.title}
            isActive={isActive}
            onClick={() => {
              closeMobileSidebar();
              void navigate({
                to: "/plugins/$pluginId",
                params: { pluginId: item.pluginId },
                search,
              });
            }}
          />
        );
      })}
      {pluginShortcutOptions.length > 0 ? (
        <SidebarMenuItem className="shrink-0">
          <Menu>
            <Tooltip>
              <TooltipTrigger
                render={
                  <MenuTrigger
                    render={
                      <SidebarMenuButton
                        aria-label={gt("Customize plugin shortcuts")}
                        size="icon"
                      >
                        <SlidersHorizontalIcon />
                      </SidebarMenuButton>
                    }
                  />
                }
              />
              <TooltipPopup side="top">{gt("Customize plugin shortcuts")}</TooltipPopup>
            </Tooltip>
            <MenuPopup side="top" align="start" sideOffset={8}>
              <MenuGroup>
                <MenuGroupLabel>{gt("Bottom-left shortcuts")}</MenuGroupLabel>
                {pluginShortcutOptions.map((item) => {
                  const checked = !hiddenPluginSet.has(item.pluginId);
                  return (
                    <MenuCheckboxItem
                      key={item.pluginId}
                      variant="switch"
                      checked={checked}
                      onCheckedChange={(next) => togglePluginShortcut(item.pluginId, next)}
                    >
                      {item.title}
                    </MenuCheckboxItem>
                  );
                })}
              </MenuGroup>
              <MenuSeparator />
              <MenuItem
                onClick={() => {
                  closeMobileSidebar();
                  void navigate({ to: "/settings/plugins" });
                }}
              >
                <T>Manage plugins</T>
              </MenuItem>
            </MenuPopup>
          </Menu>
        </SidebarMenuItem>
      ) : null}
      <SidebarThreadUndoNotice />
      <NativeMacUpdatePill />
      <SidebarUpdatePill />
    </SidebarMenu>
  );
});

export const SidebarChromeFooter = memo(function SidebarChromeFooter() {
  return (
    <SidebarFooter>
      <SidebarProviderUpdatePill />
      <SidebarUpdateArchitectureWarning />
      <SidebarUtilityMenu />
    </SidebarFooter>
  );
});
