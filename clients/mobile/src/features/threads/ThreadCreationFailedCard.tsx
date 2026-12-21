import { ErrorText } from "../../components/ui/ErrorText";
import { T, useGT } from "gt-react-native";
import { Button } from "../../components/ui/Button";
import { View } from "react-native";

import { AppText as Text } from "../../components/ui/AppText";

export function ThreadCreationFailedCard(props: {
  readonly threadId: string;
  readonly reason: string;
  readonly onEditTask: () => void;
}) {
  const gt = useGT();
  return (
    <View className="gap-2.5 rounded-[20px] border border-border-subtle bg-card-alt p-4">
      <ErrorText
        threadId={props.threadId}
        className="font-t3-bold text-2xs uppercase tracking-[1.1px] text-danger-foreground"
      >
        {gt("Could not start task")}
      </ErrorText>
      <ErrorText
        threadId={props.threadId}
        className="font-sans text-sm leading-normal text-foreground-secondary"
      >
        {props.reason}
      </ErrorText>
      <Text className="font-sans text-xs leading-normal text-foreground-secondary">
        <T>Your prompt was kept in the project draft.</T>
      </Text>
      <View className="flex-row">
        <Button label={gt("Edit task")} tone="primary" onPress={props.onEditTask} />
      </View>
    </View>
  );
}
