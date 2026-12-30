import type { AssetResource } from "@t3tools/contracts";

export function fileTreeDownloadResource(input: {
  workspaceRoot: string;
  filePath: string;
  isDirectory: boolean;
  canReadFiles: boolean;
}): AssetResource | null {
  if (!input.canReadFiles || input.isDirectory) return null;
  return {
    _tag: "draft-workspace-file",
    cwd: input.workspaceRoot,
    // Keep tree entries such as ~/notes relative to the displayed folder on the host.
    path: `./${input.filePath}`,
    disposition: "attachment",
  };
}

export function downloadSignedAttachment(url: string, filename?: string) {
  if (typeof window !== "undefined") {
    const nativeDownload = (
      window as {
        __tshell?: {
          shell?: {
            download?: (options: { readonly url: string; readonly filename?: string }) => Promise<unknown>;
          };
        };
      }
    ).__tshell?.shell?.download;
    if (typeof nativeDownload === "function") {
      try {
        const resolved = new URL(url, window.location.href);
        if (resolved.protocol === "http:" || resolved.protocol === "https:") {
          void nativeDownload(
            filename ? { url: resolved.href, filename } : { url: resolved.href },
          );
          return;
        }
      } catch {
        // Fall through to iframe download for invalid URLs.
      }
    }
  }
  // Electron sends external top-level navigations to the OS browser. A subframe lets
  // Chromium stream the attachment using the server's Content-Disposition filename.
  const frame = document.createElement("iframe");
  frame.hidden = true;
  frame.sandbox.add("allow-downloads");
  frame.referrerPolicy = "no-referrer";
  frame.src = url;
  document.body.append(frame);
  // Attachment responses don't fire load. The download manager owns the transfer after headers.
  setTimeout(() => frame.remove(), 60_000);
}
