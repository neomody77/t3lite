import type {
  ComposerImageAttachment,
  PersistedComposerImageAttachment,
} from "../../composerDraftStore";
import { persistImageFile } from "../../lib/composerImageFiles";
import { readFileAsDataUrl } from "../../lib/imageCompression";

export async function serializeComposerImages(
  images: ReadonlyArray<ComposerImageAttachment>,
  persistedAttachments: ReadonlyArray<PersistedComposerImageAttachment>,
  options?: { verifyBeforeSend: boolean },
): Promise<PersistedComposerImageAttachment[]> {
  const existingPersistedById = new Map(
    persistedAttachments.map((attachment) => [attachment.id, attachment]),
  );
  const staged = await Promise.all(
    images.map(async (image) => {
      try {
        const existing = existingPersistedById.get(image.id);
        if (existing && (!existing.fileKey || !options?.verifyBeforeSend)) return existing;
        // Keep small inline drafts compatible with browsers without IndexedDB.
        const storage =
          existing?.fileKey || typeof indexedDB !== "undefined" || image.file.size >= 256 * 1024
            ? { fileKey: await persistImageFile(image.file), dataUrl: "" }
            : { dataUrl: await readFileAsDataUrl(image.file) };
        return {
          id: image.id,
          name: image.name,
          mimeType: image.mimeType,
          sizeBytes: image.sizeBytes,
          ...storage,
          ...(image.source ? { source: image.source } : {}),
        };
      } catch {
        // A missing entry fails stageComposerSend and keeps the original draft.
        return undefined;
      }
    }),
  );
  return staged.filter((attachment) => attachment !== undefined);
}
