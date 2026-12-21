import { useGT } from "gt-react-native";

import * as Dialog from "./Dialog";
import { copyErrorWithFeedback } from "./errorCopy";

export function useErrorCopy(text: string, threadId?: string | null) {
  const gt = useGT();
  return {
    copy: () => {
      void copyErrorWithFeedback(text, Dialog.alert, threadId);
    },
    label: gt("Copy error"),
    hint: gt("Long press to copy error."),
  };
}
