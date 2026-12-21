import { useGT } from "gt-react-native";
import { View } from "react-native";
import { Notice } from "../../components/ui/Notice";

export function ComposerErrorNotice(props: {
  readonly threadId?: string;
  readonly message: string;
  readonly onDismiss: () => void;
}) {
  const gt = useGT();
  return (
    <View className="px-4 pb-3">
      <Notice
        {...(props.threadId ? { threadId: props.threadId } : {})}
        message={props.message}
        icon="exclamationmark.circle"
        iconTone="danger"
        floating
        onDismiss={props.onDismiss}
        dismissLabel={gt("Dismiss error")}
      />
    </View>
  );
}
