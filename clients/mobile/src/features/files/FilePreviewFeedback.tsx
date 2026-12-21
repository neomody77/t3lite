import { View } from "react-native";

import { AppActivityIndicator } from "../../components/ui/AppActivityIndicator";
import { AppText as Text } from "../../components/ui/AppText";
import { ErrorText } from "../../components/ui/ErrorText";
import { cn } from "../../lib/cn";

export function FilePreviewLoading(props: {
  readonly message: string;
  readonly background?: "sheet" | "card";
}) {
  return (
    <View
      className={cn(
        "flex-1 items-center justify-center gap-3 px-6",
        props.background === "card" ? "bg-card" : "bg-sheet",
      )}
    >
      <AppActivityIndicator />
      <Text className="text-center text-sm text-foreground-muted">{props.message}</Text>
    </View>
  );
}

export function FilePreviewNotice(props: {
  readonly title?: string;
  readonly children: string;
  readonly error?: boolean;
}) {
  const Message = props.error ? ErrorText : Text;
  const copyProps = props.error
    ? { copyText: props.title ? `${props.title}\n\n${props.children}` : props.children }
    : {};
  return (
    <View className="border-b border-warning-border bg-warning px-4 py-2">
      {props.title ? (
        <Text className="text-2xs font-t3-bold uppercase text-warning-foreground">
          {props.title}
        </Text>
      ) : null}
      <Message {...copyProps} className="text-xs leading-snug text-warning-foreground">
        {props.children}
      </Message>
    </View>
  );
}
