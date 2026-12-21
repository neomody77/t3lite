import { formatThreadErrorCopy } from "@t3tools/client-runtime/errors";
import { msg } from "gt-react-native";
import type { Alert } from "react-native";

import { m } from "../../i18n/messages";

type PresentAlert = typeof Alert.alert;

export async function copyErrorWithFeedback(
  text: string,
  present: PresentAlert,
  threadId?: string | null,
): Promise<void> {
  let copied = false;
  try {
    const { tryCopyTextWithHaptic } = await import("../../lib/copyTextWithHaptic");
    copied = await tryCopyTextWithHaptic(formatThreadErrorCopy(text, threadId), {
      target: "visible error",
    });
  } catch {
    // Native clipboard modules may be unavailable; preserve the error and offer another attempt.
  }
  present(
    copied ? m(msg("Error copied")) : m(msg("Could not copy error")),
    copied ? undefined : m(msg("Try again.")),
  );
}

export function presentErrorAlert(
  present: PresentAlert,
  title: Parameters<PresentAlert>[0],
  message?: string | null,
  buttons?: Parameters<PresentAlert>[2],
  options?: Parameters<PresentAlert>[3],
  threadId?: string | null,
): void {
  const text = [title, message].filter((value) => value != null && value !== "").join("\n\n");
  present(
    title,
    message,
    [
      {
        text: m(msg("Copy error")),
        onPress: () => {
          void copyErrorWithFeedback(text, present, threadId);
        },
      },
      ...(buttons?.length ? buttons : [{ text: m(msg("OK")) }]),
    ],
    options,
  );
}
