import { thrownErrorMessage } from "@t3tools/client-runtime/errors";
import { msg } from "gt-react";
import { useEffect, useEffectEvent, useRef } from "react";

import { requestConfirmDialog } from "../../confirmDialog";
import { getNativeMacBridge } from "../../connection/nativeMacBridge";
import { m } from "../../i18n/messages";
import { applyNativeMacWebUpdate, checkNativeMacWebUpdate } from "../../state/nativeMacWebUpdate";
import { stackedThreadToast, toastManager } from "../ui/toast";

const STARTUP_CHECK_DELAY_MS = 4_000;

export function NativeMacUpdateCoordinator() {
  const nativeMac = getNativeMacBridge();
  const webUpdate = nativeMac?.webUpdate;
  const checkInFlightRef = useRef(false);

  const promptApplyUpdate = useEffectEvent(async () => {
    const confirmed =
      (await requestConfirmDialog(m(msg("Reload T3Lite now to apply the downloaded web update?")))) ??
      false;
    if (!confirmed) return;
    try {
      await applyNativeMacWebUpdate();
    } catch (error) {
      toastManager.add(
        stackedThreadToast({
          type: "error",
          title: m(msg("Could not apply web update")),
          description:
            thrownErrorMessage(error, m) ?? m(msg("Failed to reload with the downloaded update.")),
        }),
      );
    }
  });

  const handleCheckRequested = useEffectEvent(async () => {
    if (!webUpdate || checkInFlightRef.current) return;
    checkInFlightRef.current = true;
    try {
      const current = await webUpdate.getState();
      if (!current.enabled) {
        toastManager.add({
          type: "info",
          title: m(msg("Updates unavailable")),
          description: m(msg("Self-hosted web updates are not enabled in this macOS build.")),
        });
        return;
      }
      if (current.status === "ready") {
        await promptApplyUpdate();
        return;
      }
      if (current.status === "checking" || current.status === "downloading") {
        return;
      }
      const next = await checkNativeMacWebUpdate({ autoDownload: true });
      if (!next) return;
      if (next.status === "up-to-date") {
        toastManager.add({
          type: "success",
          title: m(msg("Up to date")),
          description: m(msg("The web interface is already up to date.")),
        });
      } else if (next.status === "ready") {
        await promptApplyUpdate();
      } else if (next.status === "incompatible") {
        toastManager.add({
          type: "warning",
          title: m(msg("App update required")),
          description: m(msg("This web update requires a newer macOS app build.")),
        });
      } else if (next.status === "error") {
        toastManager.add(
          stackedThreadToast({
            type: "error",
            title: m(msg("Could not check for updates")),
            description: next.error ?? m(msg("Update check failed.")),
          }),
        );
      }
    } catch (error) {
      toastManager.add(
        stackedThreadToast({
          type: "error",
          title: m(msg("Could not check for updates")),
          description: thrownErrorMessage(error, m) ?? m(msg("Update check failed.")),
        }),
      );
    } finally {
      checkInFlightRef.current = false;
    }
  });

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- schedules a one-shot quiet update check timer on mount and cancels it on unmount.
  useEffect(() => {
    if (!webUpdate) return;
    const timer = window.setTimeout(() => {
      void webUpdate
        .getState()
        .then((current) => {
          if (!current.enabled || current.status !== "idle") return;
          return checkNativeMacWebUpdate({ autoDownload: false, quiet: true });
        })
        .catch(() => {});
    }, STARTUP_CHECK_DELAY_MS);
    return () => {
      window.clearTimeout(timer);
    };
  }, [webUpdate]);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- subscribes to the native macOS menu bar Check for Updates event while mounted.
  useEffect(() => {
    if (!webUpdate) return;
    return webUpdate.onCheckRequested(() => {
      void handleCheckRequested();
    });
  }, [webUpdate]);

  return null;
}
