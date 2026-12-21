import { Button, ContextMenu, Text } from "@expo/ui/swift-ui";
import { accessibilityHint, accessibilityLabel } from "@expo/ui/swift-ui/modifiers";
import type { ComponentProps } from "react";

import { useErrorCopy } from "./useErrorCopy";

export function NativeErrorText({
  children,
  modifiers,
  ...props
}: Omit<ComponentProps<typeof Text>, "children"> & { readonly children: string }) {
  const { copy, label, hint } = useErrorCopy(children);
  return (
    <ContextMenu>
      <ContextMenu.Trigger>
        <Text
          {...props}
          modifiers={[...(modifiers ?? []), accessibilityLabel(children), accessibilityHint(hint)]}
        >
          {children}
        </Text>
      </ContextMenu.Trigger>
      <ContextMenu.Items>
        <Button onPress={copy} label={label} />
      </ContextMenu.Items>
    </ContextMenu>
  );
}
