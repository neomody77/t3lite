import { msg } from "gt-react-native";
import { Platform } from "react-native";
import { m } from "../i18n/messages";
import { downloadAttachmentForPreview } from "./attachmentDownload";
import { beginForegroundHandoff } from "./foreground-handoff";

async function saveToDirectory(uri: string, signal: AbortSignal): Promise<"saved" | "cancelled"> {
  const { Directory, File } = await import("expo-file-system");
  if (signal.aborted) return "cancelled";
  const endHandoff = beginForegroundHandoff();
  let directory: InstanceType<typeof Directory>;
  try {
    directory = await Directory.pickDirectoryAsync();
  } catch (error) {
    if (
      signal.aborted ||
      (error instanceof Error && "code" in error && error.code === "ERR_PICKER_CANCELLED")
    ) {
      return "cancelled";
    }
    throw error;
  } finally {
    endHandoff();
  }
  if (signal.aborted) return "cancelled";
  // SAF copy cannot be interrupted. Keep the cache lease until the native write settles.
  await new File(uri).copy(directory, { overwrite: false });
  return "saved";
}

/** Pass a signed attachment-disposition URL from refreshAssetUrl for the current environment. */
export async function downloadWorkspaceFile(input: {
  readonly url: string;
  readonly name: string;
  readonly mimeType?: string;
  readonly signal: AbortSignal;
}): Promise<"saved" | "shared" | "cancelled"> {
  const { signal } = input;
  if (signal.aborted) return "cancelled";
  // The attachment cache also strips path components, controls and excess UTF-8 bytes.
  const name = (input.name.split(/[\\/]/).at(-1) ?? "")
    .replace(/[<>:"|?*#%\u202a-\u202e\u2066-\u2069]/g, "_")
    .replace(/[.\s]+$/, "");
  try {
    const cached = await downloadAttachmentForPreview({
      url: input.url,
      attachment: {
        name: name || "download",
        mimeType: input.mimeType || "application/octet-stream",
      },
      signal,
    });
    if (!cached) return "cancelled";
    try {
      if (signal.aborted) return "cancelled";
      if (Platform.OS === "android") return await saveToDirectory(cached.uri, signal);
      await cached.share(signal);
      // Expo resolves both Save to Files and dismissal without reporting the selected activity.
      return signal.aborted ? "cancelled" : "shared";
    } finally {
      cached.dispose();
    }
  } catch {
    // Native errors may contain the signed URL.
    throw new Error(m(msg("Could not save file")));
  }
}
