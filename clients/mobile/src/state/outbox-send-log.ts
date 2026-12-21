import { recordSendEvent } from "@t3tools/client-runtime/operations/sendLog";
import type { QueuedThreadMessage } from "./thread-outbox-model";

export function recordOutboxEvent(
  message: QueuedThreadMessage,
  stage: "intent" | "queued" | "local_failed" | "reconciled" | "retry" | "edit" | "cancelled",
) {
  const { environmentId, threadId, messageId, commandId, attachments } = message;
  recordSendEvent({
    stage,
    environmentId,
    threadId,
    messageId,
    commandId,
    attachmentCount: attachments.length,
  });
}
