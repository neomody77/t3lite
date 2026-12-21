import { Text } from "@expo/ui/jetpack-compose";
import { combinedClickable, semantics } from "@expo/ui/jetpack-compose/modifiers";
import type { ComponentProps } from "react";

import { useErrorCopy } from "./useErrorCopy";

export function NativeErrorText({
  children,
  modifiers,
  ...props
}: Omit<ComponentProps<typeof Text>, "children"> & { readonly children: string }) {
  const { copy, hint } = useErrorCopy(children);
  return (
    <Text
      {...props}
      modifiers={[
        ...(modifiers ?? []),
        combinedClickable({ onClick: copy, onLongClick: copy }, { indication: false }),
        semantics({ contentDescription: `${children}. ${hint}` }),
      ]}
    >
      {children}
    </Text>
  );
}
