import { useAtomValue } from "@effect/atom-react";
import { useGT } from "gt-react-native";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { Image, Modal, Pressable, StyleSheet, View, type LayoutChangeEvent } from "react-native";
import { Gesture, GestureDetector, GestureHandlerRootView } from "react-native-gesture-handler";
import { runOnJS } from "react-native-reanimated";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import {
  applyAspectPreset,
  aspectRatioValue,
  dragCropRect,
  fitRectInContainer,
  FULL_CROP_RECT,
  hitTestCropHandle,
  isCropModified,
  nextCropRotation,
  rotatedImageDimensions,
  type CropAspectPreset,
  type CropDragHandle,
  type CropRotation,
  type NormalizedCropRect,
  type StageRect,
} from "../lib/imageCropMath";
import {
  activeImageCropRequestAtom,
  resolveImageCropRequest,
  type ActiveImageCropRequest,
} from "../state/image-crop-modal";
import { SymbolView } from "./ui/AppSymbol";
import { AppText as Text } from "./ui/AppText";

const STAGE_PADDING = 20;
const CORNER_LENGTH = 22;
const CORNER_THICKNESS = 3.5;
const EDGE_BAR_LENGTH = 20;
const EDGE_BAR_THICKNESS = 3;

const ASPECT_PRESETS: ReadonlyArray<{ readonly id: CropAspectPreset; readonly label: string }> = [
  { id: "free", label: "Free" },
  { id: "1:1", label: "1:1" },
  { id: "4:3", label: "4:3" },
  { id: "16:9", label: "16:9" },
];

function computeStageFit(
  stage: { readonly width: number; readonly height: number },
  imageSize: { readonly width: number; readonly height: number } | null,
  rotation: CropRotation,
): StageRect {
  if (!imageSize || stage.width <= STAGE_PADDING * 2 || stage.height <= STAGE_PADDING * 2) {
    return { x: STAGE_PADDING, y: STAGE_PADDING, width: 0, height: 0 };
  }
  const rotated = rotatedImageDimensions(imageSize.width, imageSize.height, rotation);
  const availW = stage.width - STAGE_PADDING * 2;
  const availH = stage.height - STAGE_PADDING * 2;
  const fit = fitRectInContainer(rotated.width, rotated.height, availW, availH);
  return {
    x: fit.x + STAGE_PADDING,
    y: fit.y + STAGE_PADDING,
    width: fit.width,
    height: fit.height,
  };
}

function ImageCropEditor(props: { readonly request: ActiveImageCropRequest }) {
  const gt = useGT();
  const insets = useSafeAreaInsets();
  const { input } = props.request;

  const [stageSize, setStageSize] = useState({ width: 0, height: 0 });
  const [imageSize, setImageSize] = useState<{ width: number; height: number } | null>(null);
  const [rotation, setRotation] = useState<CropRotation>(0);
  const [aspectPreset, setAspectPreset] = useState<CropAspectPreset>("free");
  const [cropRect, setCropRect] = useState<NormalizedCropRect>(FULL_CROP_RECT);

  const dragStateRef = useRef<{
    handle: CropDragHandle;
    startRect: NormalizedCropRect;
  } | null>(null);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- fallback image dimension probe for Android URIs where onLoad omits source size
  useEffect(() => {
    let active = true;
    Image.getSize(
      input.uri,
      (width, height) => {
        if (active && width > 0 && height > 0) {
          setImageSize((prev) => prev ?? { width, height });
        }
      },
      () => undefined,
    );
    return () => {
      active = false;
    };
  }, [input.uri]);

  const fit = computeStageFit(stageSize, imageSize, rotation);
  const boxX = cropRect.x * fit.width;
  const boxY = cropRect.y * fit.height;
  const boxW = cropRect.width * fit.width;
  const boxH = cropRect.height * fit.height;
  const modified = isCropModified(cropRect, rotation);

  const handleDragStart = useEffectEvent((touchX: number, touchY: number) => {
    if (fit.width <= 0 || fit.height <= 0) {
      dragStateRef.current = null;
      return;
    }
    const stageBox: StageRect = {
      x: fit.x + boxX,
      y: fit.y + boxY,
      width: boxW,
      height: boxH,
    };
    const handle = hitTestCropHandle(touchX, touchY, stageBox);
    dragStateRef.current = handle === null ? null : { handle, startRect: cropRect };
  });

  const handleDragUpdate = useEffectEvent((translationX: number, translationY: number) => {
    const active = dragStateRef.current;
    if (active === null || fit.width <= 0 || fit.height <= 0) return;
    const next = dragCropRect({
      startRect: active.startRect,
      handle: active.handle,
      deltaX: translationX,
      deltaY: translationY,
      stageWidth: fit.width,
      stageHeight: fit.height,
      aspectRatio: aspectRatioValue(aspectPreset),
    });
    setCropRect(next);
  });

  const handleDragEnd = useEffectEvent(() => {
    dragStateRef.current = null;
  });

  const [panGesture] = useState(() =>
    Gesture.Pan()
      .minDistance(2)
      .onStart((event) => {
        runOnJS(handleDragStart)(event.x, event.y);
      })
      .onUpdate((event) => {
        runOnJS(handleDragUpdate)(event.translationX, event.translationY);
      })
      .onFinalize(() => {
        runOnJS(handleDragEnd)();
      }),
  );

  const onStageLayout = (event: LayoutChangeEvent) => {
    const { width, height } = event.nativeEvent.layout;
    setStageSize({ width, height });
  };

  const handleSelectAspect = (preset: CropAspectPreset) => {
    setAspectPreset(preset);
    if (imageSize === null) {
      setCropRect(FULL_CROP_RECT);
      return;
    }
    const rotated = rotatedImageDimensions(imageSize.width, imageSize.height, rotation);
    setCropRect(applyAspectPreset(preset, rotated.width, rotated.height));
  };

  const handleRotate = () => {
    const nextRotation = nextCropRotation(rotation);
    setRotation(nextRotation);
    if (imageSize !== null && aspectPreset !== "free") {
      const rotated = rotatedImageDimensions(imageSize.width, imageSize.height, nextRotation);
      setCropRect(applyAspectPreset(aspectPreset, rotated.width, rotated.height));
    } else {
      setCropRect(FULL_CROP_RECT);
    }
  };

  const handleReset = () => {
    setRotation(0);
    setAspectPreset("free");
    setCropRect(FULL_CROP_RECT);
  };

  const handleDone = () => {
    resolveImageCropRequest({
      modified: isCropModified(cropRect, rotation),
      rotation,
      cropRect,
    });
  };

  const isQuarterTurn = rotation === 90 || rotation === 270;
  const imgDrawW = isQuarterTurn ? fit.height : fit.width;
  const imgDrawH = isQuarterTurn ? fit.width : fit.height;

  return (
    <GestureHandlerRootView style={styles.root}>
      <View style={[styles.header, { paddingTop: Math.max(insets.top, 8) }]}>
        <Text className="text-center font-t3-medium text-sm text-white/85" numberOfLines={1}>
          {input.name?.trim() || gt("Crop image")}
        </Text>
      </View>

      <GestureDetector gesture={panGesture}>
        <View style={styles.stage} onLayout={onStageLayout}>
          {fit.width > 0 && fit.height > 0 ? (
            <View
              pointerEvents="none"
              style={{
                position: "absolute",
                left: fit.x,
                top: fit.y,
                width: fit.width,
                height: fit.height,
                overflow: "hidden",
              }}
            >
              <View style={styles.imageCenter}>
                <Image
                  source={{ uri: input.uri }}
                  resizeMode="stretch"
                  style={{
                    width: imgDrawW,
                    height: imgDrawH,
                    transform: [{ rotate: `${rotation}deg` }],
                  }}
                />
              </View>

              {/* Dark scrim outside the crop box */}
              <View
                style={[styles.scrim, { left: 0, top: 0, width: fit.width, height: boxY }]}
              />
              <View
                style={[
                  styles.scrim,
                  {
                    left: 0,
                    top: boxY + boxH,
                    width: fit.width,
                    height: Math.max(0, fit.height - boxY - boxH),
                  },
                ]}
              />
              <View
                style={[styles.scrim, { left: 0, top: boxY, width: boxX, height: boxH }]}
              />
              <View
                style={[
                  styles.scrim,
                  {
                    left: boxX + boxW,
                    top: boxY,
                    width: Math.max(0, fit.width - boxX - boxW),
                    height: boxH,
                  },
                ]}
              />

              {/* Crop frame, thirds grid, corners, and edge bars */}
              <View
                style={{
                  position: "absolute",
                  left: boxX,
                  top: boxY,
                  width: boxW,
                  height: boxH,
                  borderWidth: 1,
                  borderColor: "rgba(255,255,255,0.92)",
                }}
              >
                <View style={[styles.gridLineH, { top: "33.333%" }]} />
                <View style={[styles.gridLineH, { top: "66.666%" }]} />
                <View style={[styles.gridLineV, { left: "33.333%" }]} />
                <View style={[styles.gridLineV, { left: "66.666%" }]} />

                {/* Corner L-brackets */}
                <View style={[styles.cornerH, { top: -1, left: -1 }]} />
                <View style={[styles.cornerV, { top: -1, left: -1 }]} />
                <View style={[styles.cornerH, { top: -1, right: -1 }]} />
                <View style={[styles.cornerV, { top: -1, right: -1 }]} />
                <View style={[styles.cornerH, { bottom: -1, left: -1 }]} />
                <View style={[styles.cornerV, { bottom: -1, left: -1 }]} />
                <View style={[styles.cornerH, { bottom: -1, right: -1 }]} />
                <View style={[styles.cornerV, { bottom: -1, right: -1 }]} />

                {/* Side edge handle bars */}
                <View
                  style={[
                    styles.edgeBarH,
                    { top: -1.5, left: Math.max(0, (boxW - EDGE_BAR_LENGTH) / 2) },
                  ]}
                />
                <View
                  style={[
                    styles.edgeBarH,
                    { bottom: -1.5, left: Math.max(0, (boxW - EDGE_BAR_LENGTH) / 2) },
                  ]}
                />
                <View
                  style={[
                    styles.edgeBarV,
                    { left: -1.5, top: Math.max(0, (boxH - EDGE_BAR_LENGTH) / 2) },
                  ]}
                />
                <View
                  style={[
                    styles.edgeBarV,
                    { right: -1.5, top: Math.max(0, (boxH - EDGE_BAR_LENGTH) / 2) },
                  ]}
                />
              </View>
            </View>
          ) : (
            <Image
              source={{ uri: input.uri }}
              onLoad={({ nativeEvent: { source } }) => {
                if (source?.width > 0 && source?.height > 0) {
                  setImageSize({ width: source.width, height: source.height });
                }
              }}
              style={styles.hiddenProbe}
            />
          )}
        </View>
      </GestureDetector>

      <View style={[styles.toolbar, { paddingBottom: Math.max(insets.bottom, 12) }]}>
        <View style={styles.toolbarRow}>
          <View style={styles.aspectGroup}>
            {ASPECT_PRESETS.map((preset) => {
              const active = aspectPreset === preset.id;
              return (
                <Pressable
                  key={preset.id}
                  accessibilityRole="button"
                  accessibilityLabel={preset.id === "free" ? gt("Free") : preset.label}
                  accessibilityState={{ selected: active }}
                  onPress={() => handleSelectAspect(preset.id)}
                  style={[styles.aspectChip, active && styles.aspectChipActive]}
                >
                  <Text
                    className={
                      active
                        ? "font-t3-semibold text-xs text-black"
                        : "font-t3-medium text-xs text-white/85"
                    }
                  >
                    {preset.id === "free" ? gt("Free") : preset.label}
                  </Text>
                </Pressable>
              );
            })}
          </View>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel={gt("Rotate")}
            onPress={handleRotate}
            style={styles.rotateButton}
          >
            <SymbolView name="rotate.right" size={19} tintColor="#ffffff" type="monochrome" />
          </Pressable>
        </View>

        <View style={styles.actionRow}>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel={gt("Cancel")}
            onPress={() => resolveImageCropRequest(null)}
            style={styles.actionButton}
          >
            <Text className="font-t3-medium text-base text-white">{gt("Cancel")}</Text>
          </Pressable>

          <Pressable
            accessibilityRole="button"
            accessibilityLabel={gt("Reset")}
            accessibilityState={{ disabled: !modified }}
            disabled={!modified}
            onPress={handleReset}
            style={[styles.actionButton, !modified && styles.actionDisabled]}
          >
            <Text className="font-t3-medium text-sm text-white/85">{gt("Reset")}</Text>
          </Pressable>

          <Pressable
            accessibilityRole="button"
            accessibilityLabel={gt("Done")}
            onPress={handleDone}
            style={styles.doneButton}
          >
            <Text className="font-t3-semibold text-base text-white">{gt("Done")}</Text>
          </Pressable>
        </View>
      </View>
    </GestureHandlerRootView>
  );
}

export function ImageCropModalHost() {
  const request = useAtomValue(activeImageCropRequestAtom);
  if (request === null) return null;
  return (
    <Modal
      visible
      animationType="fade"
      statusBarTranslucent
      navigationBarTranslucent
      onRequestClose={() => resolveImageCropRequest(null)}
    >
      <ImageCropEditor key={request.id} request={request} />
    </Modal>
  );
}

const styles = StyleSheet.create({
  root: {
    flex: 1,
    backgroundColor: "#000000",
  },
  header: {
    paddingHorizontal: 20,
    paddingBottom: 8,
  },
  stage: {
    flex: 1,
    position: "relative",
  },
  imageCenter: {
    width: "100%",
    height: "100%",
    alignItems: "center",
    justifyContent: "center",
  },
  hiddenProbe: {
    width: 1,
    height: 1,
    opacity: 0,
  },
  scrim: {
    position: "absolute",
    backgroundColor: "rgba(0,0,0,0.62)",
  },
  gridLineH: {
    position: "absolute",
    left: 0,
    right: 0,
    height: StyleSheet.hairlineWidth,
    backgroundColor: "rgba(255,255,255,0.34)",
  },
  gridLineV: {
    position: "absolute",
    top: 0,
    bottom: 0,
    width: StyleSheet.hairlineWidth,
    backgroundColor: "rgba(255,255,255,0.34)",
  },
  cornerH: {
    position: "absolute",
    width: CORNER_LENGTH,
    height: CORNER_THICKNESS,
    backgroundColor: "#ffffff",
  },
  cornerV: {
    position: "absolute",
    width: CORNER_THICKNESS,
    height: CORNER_LENGTH,
    backgroundColor: "#ffffff",
  },
  edgeBarH: {
    position: "absolute",
    width: EDGE_BAR_LENGTH,
    height: EDGE_BAR_THICKNESS,
    backgroundColor: "#ffffff",
  },
  edgeBarV: {
    position: "absolute",
    width: EDGE_BAR_THICKNESS,
    height: EDGE_BAR_LENGTH,
    backgroundColor: "#ffffff",
  },
  toolbar: {
    paddingHorizontal: 16,
    paddingTop: 12,
    gap: 12,
    backgroundColor: "rgba(18,18,20,0.96)",
    borderTopWidth: StyleSheet.hairlineWidth,
    borderTopColor: "rgba(255,255,255,0.12)",
  },
  toolbarRow: {
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "space-between",
    gap: 10,
  },
  aspectGroup: {
    flexDirection: "row",
    alignItems: "center",
    gap: 6,
  },
  aspectChip: {
    paddingHorizontal: 12,
    paddingVertical: 6,
    borderRadius: 999,
    backgroundColor: "rgba(255,255,255,0.12)",
  },
  aspectChipActive: {
    backgroundColor: "#ffffff",
  },
  rotateButton: {
    width: 38,
    height: 38,
    borderRadius: 19,
    alignItems: "center",
    justifyContent: "center",
    backgroundColor: "rgba(255,255,255,0.14)",
  },
  actionRow: {
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "space-between",
  },
  actionButton: {
    minWidth: 68,
    paddingVertical: 8,
    paddingHorizontal: 8,
  },
  actionDisabled: {
    opacity: 0.4,
  },
  doneButton: {
    minWidth: 74,
    paddingVertical: 8,
    paddingHorizontal: 18,
    borderRadius: 999,
    alignItems: "center",
    justifyContent: "center",
    backgroundColor: "#07c160",
  },
});
