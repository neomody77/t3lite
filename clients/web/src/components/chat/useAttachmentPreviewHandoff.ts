import { type EnvironmentId, type MessageId, type ThreadId } from "@t3tools/contracts";
import { type Dispatch, type SetStateAction, useEffect } from "react";
import { selectHandoffImageResources } from "../../session-logic";
import type { useQuietThreadVisibleTurnItems } from "../../state/entities";
import { useAssetUrls } from "../../assets/assetUrls";
import {
  dropOptimisticHandoff,
  type OptimisticBlobPreviews,
  type OptimisticUserMessages,
} from "./optimisticUserMessages";

interface AttachmentPreviewHandoffInput {
  readonly environmentId: EnvironmentId;
  readonly threadId: ThreadId;
  readonly serverVisibleTurnItems: ReturnType<typeof useQuietThreadVisibleTurnItems>;
  /** Blob previews of acknowledged messages, by message id; they stand in for the server's copy. */
  readonly handoff: OptimisticUserMessages["handoff"];
  readonly blobPreviews: Pick<OptimisticBlobPreviews, "revoke">;
  readonly setOptimisticUserMessages: Dispatch<SetStateAction<OptimisticUserMessages>>;
}

export function useAttachmentPreviewHandoff(input: AttachmentPreviewHandoffInput) {
  const {
    environmentId,
    threadId,
    serverVisibleTurnItems,
    blobPreviews,
    setOptimisticUserMessages,
  } = input;
  const handoffByMessageId = input.handoff;

  const serverAttachmentResources = selectHandoffImageResources(
    Object.keys(handoffByMessageId).length === 0
      ? undefined
      : serverVisibleTurnItems.flatMap(({ item }) =>
          item.type === "user_message"
            ? [{ id: item.messageId, role: "user" as const, attachments: item.attachments }]
            : [],
        ),
    handoffByMessageId,
  );
  const serverAttachmentUrls = useAssetUrls(environmentId, serverAttachmentResources);
  const serverAttachmentUrlById = new Map(
    serverAttachmentResources.flatMap((resource, index) => {
      const url = serverAttachmentUrls[index];
      return url ? [[resource.attachmentId, url] as const] : [];
    }),
  );

  let timelineAttachmentUrlById = serverAttachmentUrlById;
  const completed: MessageId[] = [];
  for (const row of serverVisibleTurnItems) {
    if (row.item.type !== "user_message") continue;
    const handoffUrls = handoffByMessageId[row.item.messageId];
    if (handoffUrls === undefined) continue;
    const images = row.item.attachments.filter((attachment) => attachment.type === "image");
    if (
      images.length === handoffUrls.length &&
      images.every((image) => serverAttachmentUrlById.has(image.id))
    ) {
      completed.push(row.item.messageId);
      continue;
    }
    if (timelineAttachmentUrlById === serverAttachmentUrlById) {
      timelineAttachmentUrlById = new Map(serverAttachmentUrlById);
    }
    images.forEach((image, index) => {
      const url = handoffUrls[index];
      if (url) timelineAttachmentUrlById.set(image.id, url);
    });
  }
  const completedKey = completed.join("\0");

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- release blob URLs after the timeline switches to signed covers, without preloading the originals
  useEffect(() => {
    if (completedKey.length === 0) return;
    const completedIds = completedKey.split("\0") as MessageId[];
    for (const id of completedIds) blobPreviews.revoke(threadId, handoffByMessageId[id] ?? []);
    setOptimisticUserMessages((state) =>
      completedIds.reduce(
        (next, messageId) => dropOptimisticHandoff(next, threadId, messageId),
        state,
      ),
    );
  }, [blobPreviews, completedKey, handoffByMessageId, setOptimisticUserMessages, threadId]);
  return { timelineAttachmentUrlById };
}
