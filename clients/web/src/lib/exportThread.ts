import { thrownErrorMessage } from "@t3tools/client-runtime/errors";
import { resolveAssetUrl } from "@t3tools/client-runtime/state/assets";
import {
  executeAtomQuery,
  isAtomCommandInterrupted,
  squashAtomCommandFailure,
} from "@t3tools/client-runtime/state/runtime";
import type { ScopedThreadRef } from "@t3tools/contracts";
import { msg } from "gt-react";

import { stackedThreadToast, toastManager } from "../components/ui/toast";
import { m } from "../i18n/messages";
import { appAtomRegistry } from "../rpc/atomRegistry";
import { assetEnvironment } from "../state/assets";
import { readPreparedConnection } from "../state/session";

function fileNameFromUrl(url: string, fallback: string): string {
  try {
    const segment = new URL(url).pathname.split("/").pop();
    if (!segment) return fallback;
    const decoded = decodeURIComponent(segment).trim();
    return decoded || fallback;
  } catch {
    return fallback;
  }
}

export async function exportThreadArchive(
  threadRef: ScopedThreadRef,
  _title?: string | null,
): Promise<void> {
  const connection = readPreparedConnection(threadRef.environmentId);
  if (!connection) {
    toastManager.add(
      stackedThreadToast({
        type: "error",
        data: { copyThreadId: threadRef.threadId },
        title: m(msg("Failed to export thread")),
        description: m(msg("The environment is not connected.")),
      }),
    );
    return;
  }
  const loadingId = toastManager.add({
    type: "info",
    title: m(msg("Exporting thread…")),
  });
  let result;
  try {
    result = await executeAtomQuery(
      appAtomRegistry,
      assetEnvironment.createUrl({
        environmentId: threadRef.environmentId,
        input: { resource: { _tag: "thread-export", threadId: threadRef.threadId } },
      }),
      {
        label: "assets.createUrl(thread-export)",
        refresh: true,
        reportFailure: false,
      },
    );
  } finally {
    toastManager.close(loadingId);
  }
  if (result._tag === "Failure") {
    if (isAtomCommandInterrupted(result)) return;
    const error = squashAtomCommandFailure(result);
    toastManager.add(
      stackedThreadToast({
        type: "error",
        data: { copyThreadId: threadRef.threadId },
        title: m(msg("Failed to export thread")),
        description: thrownErrorMessage(error, m) ?? m(msg("An error occurred.")),
      }),
    );
    return;
  }
  const url = resolveAssetUrl(connection.httpBaseUrl, result.value.relativeUrl);
  if (url === null) {
    toastManager.add(
      stackedThreadToast({
        type: "error",
        data: { copyThreadId: threadRef.threadId },
        title: m(msg("Failed to export thread")),
        description: m(msg("The environment returned an invalid export URL.")),
      }),
    );
    return;
  }
  const fallbackName = `thread-${threadRef.threadId.slice(0, 8)}.zip`;
  const fileName = fileNameFromUrl(url, fallbackName);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = fileName;
  anchor.rel = "noopener";
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  toastManager.add({
    type: "success",
    title: m(msg("Thread export started")),
    description: fileName,
  });
}
