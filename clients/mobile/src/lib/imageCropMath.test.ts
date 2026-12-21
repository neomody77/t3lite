import { describe, expect, it } from "vite-plus/test";
import {
  applyAspectPreset,
  dragCropRect,
  fitRectInContainer,
  FULL_CROP_RECT,
  hitTestCropHandle,
  isCropModified,
  nextCropRotation,
  normalizedRectToPixelCrop,
  rotatedImageDimensions,
} from "./imageCropMath";

describe("imageCropMath", () => {
  it("cycles rotations clockwise", () => {
    expect(nextCropRotation(0)).toBe(90);
    expect(nextCropRotation(90)).toBe(180);
    expect(nextCropRotation(180)).toBe(270);
    expect(nextCropRotation(270)).toBe(0);
  });

  it("swaps dimensions for quarter turns", () => {
    expect(rotatedImageDimensions(1200, 800, 0)).toEqual({ width: 1200, height: 800 });
    expect(rotatedImageDimensions(1200, 800, 90)).toEqual({ width: 800, height: 1200 });
    expect(rotatedImageDimensions(1200, 800, 180)).toEqual({ width: 1200, height: 800 });
    expect(rotatedImageDimensions(1200, 800, 270)).toEqual({ width: 800, height: 1200 });
  });

  it("fits content inside container centered with contain semantics", () => {
    expect(fitRectInContainer(1000, 500, 400, 400)).toEqual({
      x: 0,
      y: 100,
      width: 400,
      height: 200,
    });
    expect(fitRectInContainer(500, 1000, 400, 400)).toEqual({
      x: 100,
      y: 0,
      width: 200,
      height: 400,
    });
  });

  it("detects crop modifications beyond rounding noise", () => {
    expect(isCropModified(FULL_CROP_RECT, 0)).toBe(false);
    expect(isCropModified(FULL_CROP_RECT, 90)).toBe(true);
    expect(isCropModified({ x: 0.001, y: 0, width: 0.999, height: 1 }, 0)).toBe(false);
    expect(isCropModified({ x: 0.05, y: 0, width: 0.95, height: 1 }, 0)).toBe(true);
  });

  it("applies centered aspect ratio presets", () => {
    expect(applyAspectPreset("free", 1600, 900)).toEqual(FULL_CROP_RECT);
    const square = applyAspectPreset("1:1", 1600, 800);
    expect(square.width).toBeCloseTo(0.5);
    expect(square.height).toBeCloseTo(1);
    expect(square.x).toBeCloseTo(0.25);
    expect(square.y).toBeCloseTo(0);

    const wide = applyAspectPreset("16:9", 900, 900);
    expect(wide.width).toBeCloseTo(1);
    expect(wide.height).toBeCloseTo(9 / 16);
    expect(wide.y).toBeCloseTo((1 - 9 / 16) / 2);
  });

  it("hit-tests corners before edges and interior move", () => {
    const box = { x: 50, y: 50, width: 200, height: 200 };
    expect(hitTestCropHandle(54, 54, box)).toBe("nw");
    expect(hitTestCropHandle(248, 252, box)).toBe("se");
    expect(hitTestCropHandle(150, 52, box)).toBe("n");
    expect(hitTestCropHandle(252, 150, box)).toBe("e");
    expect(hitTestCropHandle(150, 150, box)).toBe("move");
    expect(hitTestCropHandle(10, 10, box)).toBeNull();
  });

  it("clamps free dragging and enforces minimum size", () => {
    const moved = dragCropRect({
      startRect: { x: 0.2, y: 0.2, width: 0.5, height: 0.5 },
      handle: "move",
      deltaX: 500,
      deltaY: -500,
      stageWidth: 400,
      stageHeight: 400,
      aspectRatio: null,
    });
    expect(moved).toEqual({ x: 0.5, y: 0, width: 0.5, height: 0.5 });

    const shrunk = dragCropRect({
      startRect: { x: 0.2, y: 0.2, width: 0.5, height: 0.5 },
      handle: "se",
      deltaX: -400,
      deltaY: -400,
      stageWidth: 400,
      stageHeight: 400,
      minSizePx: 48,
      aspectRatio: null,
    });
    expect(shrunk.width).toBeCloseTo(48 / 400);
    expect(shrunk.height).toBeCloseTo(48 / 400);
  });

  it("preserves visual aspect ratio on corner and edge drags", () => {
    const stageWidth = 400;
    const stageHeight = 200;
    const startRect = { x: 0.25, y: 0, width: 0.5, height: 1 };
    const draggedCorner = dragCropRect({
      startRect,
      handle: "se",
      deltaX: -60,
      deltaY: -10,
      stageWidth,
      stageHeight,
      aspectRatio: 1,
    });
    expect((draggedCorner.width * stageWidth) / (draggedCorner.height * stageHeight)).toBeCloseTo(1);
    expect(draggedCorner.x).toBeCloseTo(0.25);
    expect(draggedCorner.y).toBeCloseTo(0);

    const draggedEdge = dragCropRect({
      startRect,
      handle: "e",
      deltaX: -80,
      deltaY: 0,
      stageWidth,
      stageHeight,
      aspectRatio: 1,
    });
    expect((draggedEdge.width * stageWidth) / (draggedEdge.height * stageHeight)).toBeCloseTo(1);
    expect(draggedEdge.x + draggedEdge.width).toBeLessThanOrEqual(1);
    expect(draggedEdge.y).toBeGreaterThanOrEqual(0);
    expect(draggedEdge.y + draggedEdge.height).toBeLessThanOrEqual(1);
  });

  it("converts normalized rect to strictly bounded integer pixels", () => {
    expect(normalizedRectToPixelCrop({ x: 0.1, y: 0.2, width: 0.5, height: 0.6 }, 1000, 800)).toEqual({
      originX: 100,
      originY: 160,
      width: 500,
      height: 480,
    });
    expect(normalizedRectToPixelCrop({ x: 1.2, y: -0.5, width: 2, height: 2 }, 300, 200)).toEqual({
      originX: 299,
      originY: 0,
      width: 1,
      height: 200,
    });
  });
});
