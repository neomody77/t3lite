export type CropRotation = 0 | 90 | 180 | 270;
export type CropAspectPreset = "free" | "1:1" | "4:3" | "16:9";

export interface NormalizedCropRect {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

export interface StageRect {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

export type CropDragHandle = "move" | "nw" | "ne" | "sw" | "se" | "n" | "s" | "e" | "w";

export const FULL_CROP_RECT: NormalizedCropRect = { x: 0, y: 0, width: 1, height: 1 };

const EPSILON = 0.002;

function clamp(value: number, min: number, max: number): number {
  if (max < min) return min;
  return Math.min(max, Math.max(min, value));
}

export function nextCropRotation(current: CropRotation): CropRotation {
  return ((current + 90) % 360) as CropRotation;
}

export function rotatedImageDimensions(
  width: number,
  height: number,
  rotation: CropRotation,
): { readonly width: number; readonly height: number } {
  if (rotation === 90 || rotation === 270) {
    return { width: height, height: width };
  }
  return { width, height };
}

export function fitRectInContainer(
  contentWidth: number,
  contentHeight: number,
  containerWidth: number,
  containerHeight: number,
): StageRect {
  if (contentWidth <= 0 || contentHeight <= 0 || containerWidth <= 0 || containerHeight <= 0) {
    return { x: 0, y: 0, width: 0, height: 0 };
  }
  const scale = Math.min(containerWidth / contentWidth, containerHeight / contentHeight);
  const width = contentWidth * scale;
  const height = contentHeight * scale;
  return {
    x: (containerWidth - width) / 2,
    y: (containerHeight - height) / 2,
    width,
    height,
  };
}

export function isCropModified(rect: NormalizedCropRect, rotation: CropRotation): boolean {
  if (rotation !== 0) return true;
  return (
    Math.abs(rect.x) > EPSILON ||
    Math.abs(rect.y) > EPSILON ||
    Math.abs(rect.width - 1) > EPSILON ||
    Math.abs(rect.height - 1) > EPSILON
  );
}

export function aspectRatioValue(preset: CropAspectPreset): number | null {
  switch (preset) {
    case "free":
      return null;
    case "1:1":
      return 1;
    case "4:3":
      return 4 / 3;
    case "16:9":
      return 16 / 9;
  }
}

export function applyAspectPreset(
  preset: CropAspectPreset,
  imageWidth: number,
  imageHeight: number,
): NormalizedCropRect {
  const ratio = aspectRatioValue(preset);
  if (ratio === null || imageWidth <= 0 || imageHeight <= 0) {
    return FULL_CROP_RECT;
  }
  const imageRatio = imageWidth / imageHeight;
  let width = 1;
  let height = 1;
  if (imageRatio > ratio) {
    width = ratio / imageRatio;
  } else {
    height = imageRatio / ratio;
  }
  return {
    x: (1 - width) / 2,
    y: (1 - height) / 2,
    width,
    height,
  };
}

export function hitTestCropHandle(
  touchX: number,
  touchY: number,
  boxRect: StageRect,
  cornerRadius = 32,
  edgeThreshold = 22,
): CropDragHandle | null {
  const left = boxRect.x;
  const right = boxRect.x + boxRect.width;
  const top = boxRect.y;
  const bottom = boxRect.y + boxRect.height;

  const corners: ReadonlyArray<{ readonly handle: CropDragHandle; readonly x: number; readonly y: number }> = [
    { handle: "nw", x: left, y: top },
    { handle: "ne", x: right, y: top },
    { handle: "sw", x: left, y: bottom },
    { handle: "se", x: right, y: bottom },
  ];
  let bestCorner: CropDragHandle | null = null;
  let bestDist = cornerRadius;
  for (const corner of corners) {
    const dist = Math.hypot(touchX - corner.x, touchY - corner.y);
    if (dist <= bestDist) {
      bestDist = dist;
      bestCorner = corner.handle;
    }
  }
  if (bestCorner !== null) return bestCorner;

  const insideX = touchX >= left - edgeThreshold && touchX <= right + edgeThreshold;
  const insideY = touchY >= top - edgeThreshold && touchY <= bottom + edgeThreshold;
  if (!insideX || !insideY) return null;

  const dTop = Math.abs(touchY - top);
  const dBottom = Math.abs(touchY - bottom);
  const dLeft = Math.abs(touchX - left);
  const dRight = Math.abs(touchX - right);
  const minEdge = Math.min(dTop, dBottom, dLeft, dRight);
  if (minEdge <= edgeThreshold) {
    if (minEdge === dTop && touchX >= left && touchX <= right) return "n";
    if (minEdge === dBottom && touchX >= left && touchX <= right) return "s";
    if (minEdge === dLeft && touchY >= top && touchY <= bottom) return "w";
    if (minEdge === dRight && touchY >= top && touchY <= bottom) return "e";
  }

  if (touchX >= left && touchX <= right && touchY >= top && touchY <= bottom) {
    return "move";
  }
  return null;
}

export function dragCropRect(input: {
  readonly startRect: NormalizedCropRect;
  readonly handle: CropDragHandle;
  readonly deltaX: number;
  readonly deltaY: number;
  readonly stageWidth: number;
  readonly stageHeight: number;
  readonly minSizePx?: number;
  readonly aspectRatio: number | null;
}): NormalizedCropRect {
  const { startRect, handle, deltaX, deltaY, stageWidth, stageHeight, aspectRatio } = input;
  if (stageWidth <= 0 || stageHeight <= 0) return startRect;

  const minPx = input.minSizePx ?? 48;
  const minW = clamp(minPx / stageWidth, 0.01, 1);
  const minH = clamp(minPx / stageHeight, 0.01, 1);

  const dx = deltaX / stageWidth;
  const dy = deltaY / stageHeight;

  if (handle === "move") {
    const x = clamp(startRect.x + dx, 0, Math.max(0, 1 - startRect.width));
    const y = clamp(startRect.y + dy, 0, Math.max(0, 1 - startRect.height));
    return { x, y, width: startRect.width, height: startRect.height };
  }

  let left = startRect.x;
  let right = startRect.x + startRect.width;
  let top = startRect.y;
  let bottom = startRect.y + startRect.height;

  if (aspectRatio === null) {
    if (handle.includes("w")) left = clamp(left + dx, 0, right - minW);
    if (handle.includes("e")) right = clamp(right + dx, left + minW, 1);
    if (handle.includes("n")) top = clamp(top + dy, 0, bottom - minH);
    if (handle.includes("s")) bottom = clamp(bottom + dy, top + minH, 1);
    return { x: left, y: top, width: right - left, height: bottom - top };
  }

  // Aspect-locked drag in pixel coordinates so visual width/height ratio stays exact.
  const normRatio = (aspectRatio * stageHeight) / stageWidth;
  const effMinW = Math.max(minW, minH * normRatio);
  const effMinH = effMinW / normRatio;

  const startW = startRect.width;
  const startH = startRect.height;
  const isCorner = handle === "nw" || handle === "ne" || handle === "sw" || handle === "se";

  if (isCorner) {
    const anchorX = handle.includes("w") ? right : left;
    const anchorY = handle.includes("n") ? bottom : top;
    const dirX = handle.includes("w") ? -1 : 1;
    const dirY = handle.includes("n") ? -1 : 1;

    const maxW = dirX > 0 ? 1 - anchorX : anchorX;
    const maxH = dirY > 0 ? 1 - anchorY : anchorY;
    const boundW = Math.min(maxW, maxH * normRatio);

    const candWFromX = startW + dirX * dx;
    const candWFromY = (startH + dirY * dy) * normRatio;
    const useX =
      Math.abs(deltaX) / Math.max(1, stageWidth) >= Math.abs(deltaY) / Math.max(1, stageHeight);
    const rawW = useX ? candWFromX : candWFromY;
    const nextW = clamp(rawW, Math.min(effMinW, boundW), boundW);
    const nextH = nextW / normRatio;

    left = dirX > 0 ? anchorX : anchorX - nextW;
    right = dirX > 0 ? anchorX + nextW : anchorX;
    top = dirY > 0 ? anchorY : anchorY - nextH;
    bottom = dirY > 0 ? anchorY + nextH : anchorY;
    return { x: left, y: top, width: right - left, height: bottom - top };
  }

  // Edge handles scale symmetrically around the perpendicular center axis.
  if (handle === "w" || handle === "e") {
    const centerY = (top + bottom) / 2;
    const anchorX = handle === "w" ? right : left;
    const dirX = handle === "w" ? -1 : 1;
    const maxWByX = dirX > 0 ? 1 - anchorX : anchorX;
    const maxHByY = Math.min(centerY, 1 - centerY) * 2;
    const boundW = Math.min(maxWByX, maxHByY * normRatio);
    const nextW = clamp(startW + dirX * dx, Math.min(effMinW, boundW), boundW);
    const nextH = nextW / normRatio;
    left = dirX > 0 ? anchorX : anchorX - nextW;
    top = centerY - nextH / 2;
    return { x: left, y: top, width: nextW, height: nextH };
  }

  const centerX = (left + right) / 2;
  const anchorY = handle === "n" ? bottom : top;
  const dirY = handle === "n" ? -1 : 1;
  const maxHByY = dirY > 0 ? 1 - anchorY : anchorY;
  const maxWByX = Math.min(centerX, 1 - centerX) * 2;
  const boundH = Math.min(maxHByY, maxWByX / normRatio);
  const nextH = clamp(startH + dirY * dy, Math.min(effMinH, boundH), boundH);
  const nextW = nextH * normRatio;
  left = centerX - nextW / 2;
  top = dirY > 0 ? anchorY : anchorY - nextH;
  return { x: left, y: top, width: nextW, height: nextH };
}

export function normalizedRectToPixelCrop(
  rect: NormalizedCropRect,
  pixelWidth: number,
  pixelHeight: number,
): { originX: number; originY: number; width: number; height: number } {
  const safeW = Math.max(1, Math.floor(pixelWidth));
  const safeH = Math.max(1, Math.floor(pixelHeight));
  const originX = clamp(Math.round(rect.x * safeW), 0, safeW - 1);
  const originY = clamp(Math.round(rect.y * safeH), 0, safeH - 1);
  const maxW = safeW - originX;
  const maxH = safeH - originY;
  const width = clamp(Math.round(rect.width * safeW), 1, maxW);
  const height = clamp(Math.round(rect.height * safeH), 1, maxH);
  return { originX, originY, width, height };
}
