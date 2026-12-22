import { thrownErrorMessage } from "@t3tools/client-runtime/errors";
import { msg, T, useGT } from "gt-react";
import { useState } from "react";

import { requestConfirmDialog } from "../../confirmDialog";
import { m } from "../../i18n/messages";
import {
  applyNativeMacWebUpdate,
  checkNativeMacWebUpdate,
  downloadNativeMacWebUpdate,
  resetNativeMacWebUpdate,
  useNativeMacWebUpdateState,
} from "../../state/nativeMacWebUpdate";
import { Button } from "../ui/button";
import { stackedThreadToast, toastManager } from "../ui/toast";
import { AboutVersionTitle } from "./AboutVersionTitle";
import { SettingsRow } from "./settingsLayout";
import { useSearchableSetting } from "./settingsSearch";

export function NativeMacAboutSection() {
  const setting = useSearchableSetting();
  const gt = useGT();
  const state = useNativeMacWebUpdateState();
  const [pending, setPending] = useState(false);

  const enabled = state?.enabled ?? false;
  const status = state?.status ?? "idle";
  const current = state?.current;
  const shortHash = current?.bundleHash ? current.bundleHash.slice(0, 8) : null;
  const sourceLabel =
    current?.source === "ota" ? gt("Downloaded update (OTA)") : gt("Built into the app");

  const percent = (() => {
    const progress = state?.progress;
    if (!progress) return 0;
    if (progress.totalBytes > 0) {
      return Math.min(100, Math.round((progress.downloadedBytes / progress.totalBytes) * 100));
    }
    if (progress.totalFiles > 0) {
      return Math.min(100, Math.round((progress.downloadedFiles / progress.totalFiles) * 100));
    }
    return 0;
  })();

  const statusText = !enabled
    ? gt("Self-hosted web updates are not enabled in this macOS build.")
    : status === "checking"
      ? gt("Checking for updates…")
      : status === "up-to-date"
        ? gt("Up to date.")
        : status === "available"
          ? gt("Web update available.")
          : status === "downloading"
            ? gt("Downloading web update ({percent}%)…", { percent })
            : status === "ready"
              ? gt("Update ready to apply.")
              : status === "incompatible"
                ? gt("This web update requires a newer macOS app build.")
                : status === "error"
                  ? (state?.error ?? gt("Update check failed."))
                  : null;

  const metaParts: Array<string> = [];
  if (current) metaParts.push(sourceLabel);
  if (shortHash) {
    metaParts.push(current?.commit ? `${current.commit} · ${shortHash}` : shortHash);
  }
  const description = statusText
    ? metaParts.length > 0
      ? `${metaParts.join(" · ")}. ${statusText}`
      : statusText
    : metaParts.length > 0
      ? metaParts.join(" · ")
      : gt("Current version of the application.");

  const buttonLabel =
    status === "checking"
      ? gt("Checking…")
      : status === "downloading"
        ? gt("Downloading…")
        : status === "available"
          ? gt("Download update")
          : status === "ready"
            ? gt("Reload to apply")
            : gt("Check for updates");

  const buttonDisabled =
    !enabled || pending || status === "checking" || status === "downloading";

  const handlePrimaryAction = async () => {
    if (buttonDisabled) return;
    setPending(true);
    try {
      if (status === "ready") {
        const confirmed =
          (await requestConfirmDialog(
            m(msg("Reload T3Lite now to apply the downloaded web update?")),
          )) ?? false;
        if (!confirmed) return;
        await applyNativeMacWebUpdate();
        return;
      }
      if (status === "available") {
        await downloadNativeMacWebUpdate();
        return;
      }
      const next = await checkNativeMacWebUpdate({ autoDownload: false });
      if (next?.status === "error") {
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
          title: m(msg("Web update action failed")),
          description: thrownErrorMessage(error, m) ?? m(msg("An unexpected error occurred.")),
        }),
      );
    } finally {
      setPending(false);
    }
  };

  const handleReset = async () => {
    if (pending) return;
    setPending(true);
    try {
      const confirmed =
        (await requestConfirmDialog(
          m(msg("Reset the web interface to the version bundled with T3Lite.app and reload?")),
        )) ?? false;
      if (!confirmed) return;
      await resetNativeMacWebUpdate();
    } catch (error) {
      toastManager.add(
        stackedThreadToast({
          type: "error",
          title: m(msg("Could not reset web interface")),
          description: thrownErrorMessage(error, m) ?? m(msg("An unexpected error occurred.")),
        }),
      );
    } finally {
      setPending(false);
    }
  };

  return (
    <>
      <SettingsRow
        id={setting("app-version").id}
        title={<AboutVersionTitle />}
        description={description}
        control={
          <Button
            size="sm"
            variant="outline"
            disabled={buttonDisabled}
            onClick={() => void handlePrimaryAction()}
          >
            {buttonLabel}
          </Button>
        }
      />
      {current?.source === "ota" ? (
        <SettingsRow
          title={gt("Bundled web fallback")}
          description={gt("Discard the downloaded OTA web bundle and revert to the copy built into T3Lite.app.")}
          control={
            <Button
              size="sm"
              variant="outline"
              disabled={pending || status === "downloading"}
              onClick={() => void handleReset()}
            >
              <T>Reset to bundled</T>
            </Button>
          }
        />
      ) : null}
    </>
  );
}
