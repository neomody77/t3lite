import type { ReactNode } from "react";

import { AppText, type AppTextProps } from "./AppText";
import { useErrorCopy } from "./useErrorCopy";

export type ErrorTextProps = Omit<AppTextProps, "children"> & {
  readonly threadId?: string | null;
  readonly enabled?: boolean;
} & (
    | { readonly children?: string | number | null; readonly copyText?: string }
    | { readonly children?: ReactNode; readonly copyText: string }
  );

/** Keeps the text's layout and press action while copying its complete visible error on hold. */
export function ErrorText({
  children,
  copyText,
  threadId,
  enabled = true,
  ...props
}: ErrorTextProps) {
  const text = copyText ?? (children == null ? "" : String(children));
  const { copy, label, hint } = useErrorCopy(text, threadId);
  return (
    <AppText
      {...props}
      {...(enabled && text
        ? ({
            selectable: false,
            accessibilityLabel:
              props.accessibilityLabel ??
              (typeof children === "string" || typeof children === "number"
                ? String(children)
                : text),
            accessibilityHint: props.accessibilityHint ?? hint,
            accessibilityActions: [
              ...(props.accessibilityActions ?? []).filter((action) => action.name !== "copy"),
              { name: "copy", label },
            ],
            onAccessibilityAction: (event) => {
              if (event.nativeEvent.actionName === "copy") copy();
              else props.onAccessibilityAction?.(event);
            },
            onLongPress: (event) => {
              event.stopPropagation();
              copy();
            },
          } satisfies AppTextProps)
        : {})}
    >
      {children}
    </AppText>
  );
}
