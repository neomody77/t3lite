import { fitImageAttachmentSize } from "@t3tools/client-runtime/image-attachment-size";
import { PROVIDER_SEND_TURN_MAX_IMAGE_BYTES } from "@t3tools/contracts";
import { estimateBase64ByteSize } from "./base64";
import { resolveOwnedComposerAttachmentFileUri } from "./composerAttachmentFiles";
import {
  persistComposerAttachmentFile,
  type DraftComposerImageAttachment,
} from "./composerImages";
import {
  normalizedRectToPixelCrop,
  type CropRotation,
  type NormalizedCropRect,
} from "./imageCropMath";
import { uuidv4 } from "./uuid";

const CROP_JPEG_QUALITY = 0.9;
const MAX_BYTE_LIMIT_SHRINKS = 3;

export interface ImageCropSelection {
  readonly modified: boolean;
  readonly rotation: CropRotation;
  readonly cropRect: NormalizedCropRect;
}

function shrinkToByteLimit(
  size: { readonly width: number; readonly height: number },
  bytes: number,
): { width: number; height: number } | null {
  if (bytes <= PROVIDER_SEND_TURN_MAX_IMAGE_BYTES) return null;
  const scale = Math.sqrt(PROVIDER_SEND_TURN_MAX_IMAGE_BYTES / bytes) * 0.9;
  const next = {
    width: Math.max(1, Math.floor(size.width * scale)),
    height: Math.max(1, Math.floor(size.height * scale)),
  };
  return next.width < size.width || next.height < size.height ? next : null;
}

async function removeTempFile(uri: string): Promise<void> {
  try {
    const { File } = await import("expo-file-system");
    const file = new File(uri);
    if (file.exists) file.delete();
  } catch (error) {
    console.warn("[composer-crop] could not remove temporary file", error);
  }
}

export function croppedImageName(originalName: string, mimeType: string): string {
  const base = originalName.trim() || "image";
  if (mimeType === "image/png") {
    return /\.png$/i.test(base) ? base : `${base.replace(/\.[^.]+$/, "")}.png`;
  }
  return /\.jpe?g$/i.test(base) ? base : `${base.replace(/\.[^.]+$/, "")}.jpg`;
}

export async function cropComposerImageUri(input: {
  readonly uri: string;
  readonly mimeType: string;
  readonly rotation: CropRotation;
  readonly cropRect: NormalizedCropRect;
}): Promise<{ readonly uri: string; readonly base64: string; readonly mimeType: string }> {
  const { ImageManipulator, SaveFormat } = await import("expo-image-manipulator");
  const keepPng = input.mimeType.toLowerCase() === "image/png";
  const outputMimeType = keepPng ? "image/png" : "image/jpeg";
  const saveFormat = keepPng ? SaveFormat.PNG : SaveFormat.JPEG;

  const baseCtx = ImageManipulator.manipulate(input.uri);
  if (input.rotation !== 0) {
    baseCtx.rotate(input.rotation);
  }
  let image = await baseCtx.renderAsync();
  try {
    const pixelCrop = normalizedRectToPixelCrop(input.cropRect, image.width, image.height);
    if (
      pixelCrop.originX > 0 ||
      pixelCrop.originY > 0 ||
      pixelCrop.width < image.width ||
      pixelCrop.height < image.height
    ) {
      const cropped = await ImageManipulator.manipulate(image).crop(pixelCrop).renderAsync();
      image.release();
      image = cropped;
    }

    let size = fitImageAttachmentSize(image);
    for (let shrinks = 0; ; shrinks += 1) {
      if (size !== null) {
        const resized = await ImageManipulator.manipulate(image).resize(size).renderAsync();
        image.release();
        image = resized;
      }
      const saved = await image.saveAsync({
        format: saveFormat,
        compress: CROP_JPEG_QUALITY,
        base64: true,
      });
      if (!saved.base64) {
        throw new Error("The cropped image has no bytes.");
      }
      const bytes = estimateBase64ByteSize(saved.base64);
      size = shrinks < MAX_BYTE_LIMIT_SHRINKS ? shrinkToByteLimit(image, bytes) : null;
      if (size === null) {
        return { uri: saved.uri, base64: saved.base64, mimeType: outputMimeType };
      }
      await removeTempFile(saved.uri);
    }
  } finally {
    image.release();
  }
}

export async function cropDraftComposerImageAttachment(
  attachment: DraftComposerImageAttachment,
  selection: ImageCropSelection,
): Promise<DraftComposerImageAttachment> {
  const { Paths } = await import("expo-file-system");
  const sourceUri =
    (attachment.fileUri !== undefined
      ? resolveOwnedComposerAttachmentFileUri(attachment.fileUri, Paths.document.uri)
      : null) ??
    attachment.fileUri ??
    attachment.previewUri;

  const cropped = await cropComposerImageUri({
    uri: sourceUri,
    mimeType: attachment.mimeType,
    rotation: selection.rotation,
    cropRect: selection.cropRect,
  });
  try {
    const sizeBytes = estimateBase64ByteSize(cropped.base64);
    if (sizeBytes <= 0 || sizeBytes > PROVIDER_SEND_TURN_MAX_IMAGE_BYTES) {
      throw new Error("Cropped image exceeds the 10 MB attachment limit.");
    }
    const name = croppedImageName(attachment.name, cropped.mimeType);
    const fileUri = await persistComposerAttachmentFile(
      cropped.uri,
      name,
      PROVIDER_SEND_TURN_MAX_IMAGE_BYTES,
    );
    return {
      id: uuidv4(),
      type: "image",
      name,
      mimeType: cropped.mimeType,
      sizeBytes,
      fileUri,
      previewUri: fileUri,
    };
  } finally {
    await removeTempFile(cropped.uri);
  }
}
