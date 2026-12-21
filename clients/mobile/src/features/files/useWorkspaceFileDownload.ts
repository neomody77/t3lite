import type { AssetResource, EnvironmentId, ThreadId } from "@t3tools/contracts";
import { useGT } from "gt-react-native";
import { useEffect, useRef, useState } from "react";
import * as Dialog from "../../components/ui/Dialog";
import { downloadWorkspaceFile } from "../../lib/workspaceFileDownload";
import { refreshAssetUrl } from "../../state/assets";
import { basename, isAbsolutePath, resolveWorkspaceFilePath } from "./filePath";

export function useWorkspaceFileDownload(input: {
  readonly environmentId: EnvironmentId | null;
  readonly threadId: ThreadId | null;
  readonly cwd: string | null;
  readonly canReadFiles: boolean;
}) {
  const { environmentId, threadId, cwd, canReadFiles } = input;
  const gt = useGT();
  const active = useRef<AbortController | null>(null);
  const [busy, setBusy] = useState(false);
  const scope =
    canReadFiles && environmentId && cwd ? JSON.stringify([environmentId, threadId, cwd]) : null;
  const mountedScope = useRef<string | null>(null);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- a native dialog can outlive the workspace that opened it
  useEffect(() => {
    mountedScope.current = scope;
    return () => {
      mountedScope.current = null;
      active.current?.abort();
    };
  }, [scope]);

  const download = async (path: string) => {
    if (!scope || scope !== mountedScope.current || !environmentId || !cwd || active.current)
      return;
    const resource: AssetResource =
      threadId === null
        ? {
            _tag: "draft-workspace-file",
            cwd,
            path: isAbsolutePath(path) ? path : `./${path}`,
            disposition: "attachment",
          }
        : {
            _tag: "media-file",
            threadId,
            path: resolveWorkspaceFilePath(cwd, path),
            disposition: "attachment",
          };
    const request = new AbortController();
    active.current = request;
    setBusy(true);
    try {
      const url = await refreshAssetUrl(environmentId, resource, request.signal);
      if (request.signal.aborted) return;
      if (!url) {
        Dialog.error(gt("Could not save the download"), gt("Try again."));
        return;
      }
      const name = basename(path);
      const result = await downloadWorkspaceFile({ url, name, signal: request.signal });
      if (result === "saved" && !request.signal.aborted) {
        Dialog.alert(gt("Downloaded {fileName}", { fileName: name }));
      }
    } catch {
      // Native transfer errors can include the signed URL.
      if (!request.signal.aborted)
        Dialog.error(gt("Could not save the download"), gt("Try again."));
    } finally {
      active.current = null;
      setBusy(false);
    }
  };
  return { download: canReadFiles && environmentId && cwd ? download : undefined, busy };
}
