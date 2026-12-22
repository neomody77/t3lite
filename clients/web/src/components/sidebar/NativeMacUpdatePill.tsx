import { thrownErrorMessage } from "@t3tools/client-runtime/errors";
import { msg, useGT } from "gt-react";
import { ArrowDownCircleIcon, LoaderCircleIcon, RefreshCwIcon } from "lucide-react";
import { useState } from "react";

import { requestConfirmDialog } from "../../confirmDialog";
import { getNativeMacBridge } from "../../connection/nativeMacBridge";
import { m } from "../../i18n/messages";
import { cn } from "../../lib/utils";
import {
  applyNativeMacWebUpdate,
  downloadNativeMacWebUpdate,
  useNativeMacWebUpdateState,
} from "../../state/nativeMacWebUpdate";
import { SidebarMenuItem } from "../ui/sidebar";
import { stackedThreadToast, toastManager } from "../ui/toast";
import { Tooltip, TooltipPopup, TooltipTrigger } from "../ui/tooltip";

function computeDownloadPercent(
  progress:
    | {
        readonly downloadedFiles: number;
        readonly totalFiles: number;
        readonly downloadedBytes: number;
        readonly totalBytes: number;
      }
    | undefined,
): number {
  if (!progress) return 0;
  if (progress.totalBytes > 0) {
    return Math.min(100, Math.round((progress.downloadedBytes / progress.totalBytes) * 100));
  }
  if (progress.totalFiles > 0) {
    return Math.min(100, Math.round((progress.downloadedFiles / progress.totalFiles) * 100));
  }
  return 0;
}

export function NativeMacUpdatePill() {
  const gt = useGT();
  const state = useNativeMacWebUpdateState();
  const [actionPending, setActionPending] = useState(false);

  if (!getNativeMacBridge()?.webUpdate) return null;
  if (
    !state ||
    (state.status !== "available" && state.status !== "downloading" && state.status !== "ready")
  ) {
    return null;
  }

  const isDownloading = state.status === "downloading";
  const isReady = state.status === "ready";
  const percent = computeDownloadPercent(state.progress);
  const disabled = isDownloading || actionPending;

  const tooltip = isDownloading
    ? gt("Downloading web update ({percent}%)…", { percent })
    : isReady
      ? gt("Web update ready. Click to reload.")
      : gt("Web update available. Click to download.");

  const handleClick = async () => {
    if (disabled) return;
    setActionPending(true);
    try {
      if (isReady) {
        const confirmed =
          (await requestConfirmDialog(
            m(msg("Reload T3Lite now to apply the downloaded web update?")),
          )) ?? false;
        if (!confirmed) return;
        await applyNativeMacWebUpdate();
        return;
      }
      await downloadNativeMacWebUpdate();
    } catch (error) {
      toastManager.add(
        stackedThreadToast({
          type: "error",
          title: isReady
            ? m(msg("Could not apply web update"))
            : m(msg("Could not download web update")),
          description:
            thrownErrorMessage(error, m) ??
            (isReady
              ? m(msg("Failed to reload with the downloaded update."))
              : m(msg("Update download failed."))),
        }),
      );
    } finally {
      setActionPending(false);
    }
  };

  return (
    <SidebarMenuItem className="ml-auto shrink-0">
      <Tooltip>
        <TooltipTrigger
          render={
            <button
              type="button"
              aria-label={tooltip}
              aria-disabled={disabled || undefined}
              disabled={disabled}
              className={cn(
                "inline-flex size-8 items-center justify-center rounded-full bg-sidebar-control-surface text-sidebar-foreground outline-hidden ring-ring transition-colors focus-visible:ring-2 focus-visible:ring-inset",
                disabled ? "cursor-not-allowed opacity-70" : "cursor-pointer hover:bg-sidebar-row-hover",
              )}
              onClick={() => void handleClick()}
            >
              {isDownloading ? (
                <LoaderCircleIcon aria-hidden className="size-4 animate-spin" />
              ) : isReady ? (
                <RefreshCwIcon aria-hidden className="size-4" />
              ) : (
                <ArrowDownCircleIcon aria-hidden className="size-4" />
              )}
            </button>
          }
        />
        <TooltipPopup align="center" side="top" variant="glass">
          <span className="whitespace-pre-line">{tooltip}</span>
        </TooltipPopup>
      </Tooltip>
    </SidebarMenuItem>
  );
}
