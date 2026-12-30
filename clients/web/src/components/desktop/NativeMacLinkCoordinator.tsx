import { isTailcatPairingUrl, parseTailcatPairingUrl } from "@t3tools/client-runtime/connection";
import { thrownErrorMessage } from "@t3tools/client-runtime/errors";
import {
  isAtomCommandInterrupted,
  squashAtomCommandFailure,
} from "@t3tools/client-runtime/state/runtime";
import { readPairingAppLink, resolveRemotePairingTarget } from "@t3tools/shared/remote";
import { useGT } from "gt-react";
import { useEffect, useEffectEvent, useRef, useState } from "react";

import { requestConfirmDialog } from "../../confirmDialog";
import { getNativeMacBridge } from "../../connection/nativeMacBridge";
import { connectPairing } from "../../connection/onboarding";
import { m } from "../../i18n/messages";
import { useAtomCommand } from "../../state/use-atom-command";
import {
  AlertDialog,
  AlertDialogDescription,
  AlertDialogHeader,
  AlertDialogPopup,
  AlertDialogTitle,
} from "../ui/alert-dialog";
import { Spinner } from "../ui/spinner";
import { stackedThreadToast, toastManager } from "../ui/toast";

export function NativeMacLinkCoordinator() {
  const gt = useGT();
  const connectPairingEnvironment = useAtomCommand(connectPairing, { reportFailure: false });
  const queueRef = useRef(Promise.resolve());
  const handledUrlsRef = useRef(new Set<string>());
  const [pairingProgress, setPairingProgress] = useState<{
    readonly title: string;
    readonly description: string;
  } | null>(null);
  const nativeMac = getNativeMacBridge();

  const reportPairingFailure = (error: unknown) => {
    toastManager.add(
      stackedThreadToast({
        type: "error",
        title: gt("Could not add backend"),
        description: thrownErrorMessage(error, m) ?? gt("Failed to add backend."),
      }),
    );
  };

  const handleOpenUrl = useEffectEvent(async (rawUrl: string) => {
    const trimmed = rawUrl.trim();
    if (!trimmed || handledUrlsRef.current.has(trimmed)) return;

    if (isTailcatPairingUrl(trimmed)) {
      let remotePort: number;
      try {
        remotePort = parseTailcatPairingUrl(trimmed).remotePort;
      } catch (error) {
        reportPairingFailure(error);
        return;
      }
      const confirmed =
        (await requestConfirmDialog(
          gt("Add the Tailcat environment on port {port}?", { port: remotePort }),
        )) ?? false;
      if (!confirmed) return;
      setPairingProgress({
        title: gt("Connecting to environment"),
        description: gt("Establishing Tailcat tunnel on port {port}…", { port: remotePort }),
      });
      let result;
      try {
        result = await connectPairingEnvironment({ pairingUrl: trimmed });
      } finally {
        setPairingProgress(null);
      }
      if (result._tag === "Failure") {
        if (!isAtomCommandInterrupted(result)) {
          reportPairingFailure(squashAtomCommandFailure(result));
        }
        return;
      }
      handledUrlsRef.current.add(trimmed);
      toastManager.add({
        type: "success",
        title: gt("Backend added"),
        description: gt("The environment is saved and will reconnect on app startup."),
      });
      return;
    }

    const pairingUrl = readPairingAppLink(trimmed);
    if (!pairingUrl) return;
    let origin: string;
    try {
      origin = new URL(resolveRemotePairingTarget({ pairingUrl }).httpBaseUrl).origin;
    } catch (error) {
      reportPairingFailure(error);
      return;
    }
    const confirmed =
      (await requestConfirmDialog(gt("Add the backend at {origin}?", { origin }))) ?? false;
    if (!confirmed) return;
    setPairingProgress({
      title: gt("Connecting to environment"),
      description: gt("Validating pairing link for {origin}…", { origin }),
    });
    let result;
    try {
      result = await connectPairingEnvironment({ pairingUrl });
    } finally {
      setPairingProgress(null);
    }
    if (result._tag === "Failure") {
      if (!isAtomCommandInterrupted(result)) {
        reportPairingFailure(squashAtomCommandFailure(result));
      }
      return;
    }
    handledUrlsRef.current.add(trimmed);
    toastManager.add({
      type: "success",
      title: gt("Backend added"),
      description: gt("The environment is saved and will reconnect on app startup."),
    });
  });

  useEffect(() => {
    if (!nativeMac) return;
    return nativeMac.shell.onOpenUrl((url) => {
      queueRef.current = queueRef.current
        .then(() => handleOpenUrl(url))
        .catch(() => {});
    });
  }, [nativeMac]);

  if (pairingProgress === null) return null;

  return (
    <AlertDialog open>
      <AlertDialogPopup>
        <AlertDialogHeader>
          <div className="flex items-center gap-3">
            <Spinner size="md" />
            <AlertDialogTitle>{pairingProgress.title}</AlertDialogTitle>
          </div>
          <AlertDialogDescription>{pairingProgress.description}</AlertDialogDescription>
        </AlertDialogHeader>
      </AlertDialogPopup>
    </AlertDialog>
  );
}
