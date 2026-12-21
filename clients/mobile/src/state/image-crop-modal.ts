import { Atom } from "effect/reactivity";

import type { ImageCropSelection } from "../lib/composerImageCrop";
import { appAtomRegistry } from "./atom-registry";

export interface ImageCropRequestInput {
  readonly uri: string;
  readonly name?: string;
  readonly mimeType: string;
}

export interface ActiveImageCropRequest {
  readonly id: number;
  readonly input: ImageCropRequestInput;
  readonly resolve: (result: ImageCropSelection | null) => void;
}

let nextRequestId = 1;

export const activeImageCropRequestAtom = Atom.make<ActiveImageCropRequest | null>(null).pipe(
  Atom.keepAlive,
  Atom.withLabel("mobile:active-image-crop-request"),
);

export function requestImageCrop(input: ImageCropRequestInput): Promise<ImageCropSelection | null> {
  const previous = appAtomRegistry.get(activeImageCropRequestAtom);
  if (previous !== null) {
    previous.resolve(null);
  }
  return new Promise((resolve) => {
    appAtomRegistry.set(activeImageCropRequestAtom, {
      id: nextRequestId++,
      input,
      resolve,
    });
  });
}

export function resolveImageCropRequest(result: ImageCropSelection | null): void {
  const active = appAtomRegistry.get(activeImageCropRequestAtom);
  if (active === null) return;
  appAtomRegistry.set(activeImageCropRequestAtom, null);
  active.resolve(result);
}
