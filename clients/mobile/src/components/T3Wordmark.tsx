import { Image, type ColorValue } from "react-native";

// The centered 606 × 410 mark occupies only part of the 1024 square template.
// A 24pt canvas paints a 14 × 10pt mark inside the existing work log slot.
export function T3Wordmark(props: {
  readonly color?: ColorValue;
  readonly colorClassName?: string;
}) {
  return (
    <Image
      accessibilityLabel="t3lite"
      source={require("../../../../assets/t3lite/widget-template-1024.png")}
      resizeMode="contain"
      style={{ width: 24, height: 24 }}
      tintColor={props.color}
      tintColorClassName={props.colorClassName}
    />
  );
}
