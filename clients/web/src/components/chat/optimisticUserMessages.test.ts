import { MessageId, ThreadId } from "@t3tools/contracts";
import { describe, expect, it, vi } from "vite-plus/test";

import type { ChatMessage } from "../../types";
import {
  applyOptimisticUserMessagesAction,
  createOptimisticBlobPreviews,
  dropOptimisticHandoff,
  emptyOptimisticUserMessages,
  latestSavedUserMessageId,
  optimisticThread,
  reconcileOptimisticUserMessages,
} from "./optimisticUserMessages";

const threadA = ThreadId.make("thread-a");
const threadB = ThreadId.make("thread-b");

function message(id: string, previewUrl?: string): ChatMessage {
  return {
    id: MessageId.make(id),
    role: "user",
    text: id,
    runId: null,
    createdAt: "2026-01-01T00:00:00.000Z",
    updatedAt: "2026-01-01T00:00:00.000Z",
    streaming: false,
    ...(previewUrl
      ? {
          attachments: [
            {
              type: "image",
              id: `${id}-image`,
              name: "image.png",
              mimeType: "image/png",
              sizeBytes: 1,
              previewUrl,
            },
          ],
        }
      : {}),
  } as ChatMessage;
}

const ids = (...values: string[]) => new Set(values.map((value) => MessageId.make(value)));

describe("optimistic user messages", () => {
  it("an acknowledged message stays gone after the server drops its row", () => {
    let state = applyOptimisticUserMessagesAction(emptyOptimisticUserMessages(threadA), threadA, [
      message("m1"),
      message("m2", "blob:two"),
    ]);
    state = reconcileOptimisticUserMessages(state, threadA, ids("m1", "m2"));
    expect(state.messages).toEqual([]);
    expect(state.handoff).toEqual({ m2: ["blob:two"] });

    // A cancelled queued run or a rewind removes the server's copy again.
    state = reconcileOptimisticUserMessages(state, threadA, ids());
    expect(state.messages).toEqual([]);

    state = dropOptimisticHandoff(state, threadA, MessageId.make("m2"));
    expect(state.handoff).toEqual({});
  });

  it("releases the previous thread's messages when the thread changes", () => {
    let state = applyOptimisticUserMessagesAction(emptyOptimisticUserMessages(threadA), threadA, [
      message("a1"),
    ]);
    state = reconcileOptimisticUserMessages(state, threadB, ids());
    state = reconcileOptimisticUserMessages(state, threadA, ids());
    expect(state).toEqual(emptyOptimisticUserMessages(threadA));
  });

  it("drops a late update for a thread the view has left", () => {
    const state = reconcileOptimisticUserMessages(
      applyOptimisticUserMessagesAction(emptyOptimisticUserMessages(threadA), threadA, [
        message("a1"),
      ]),
      threadB,
      ids(),
    );
    expect(applyOptimisticUserMessagesAction(state, threadA, [message("a2")])).toBe(state);
  });

  it("revokes a thread's blob previews once, when their use ends or the thread is left", () => {
    using revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const previews = createOptimisticBlobPreviews();
    previews.track(threadA, message("a1", "blob:a1"));
    previews.track(threadA, message("a2", "blob:a2"));
    previews.track(threadB, message("b1", "blob:b1"));

    previews.revoke(threadA, ["blob:a1"]);
    previews.revokeThread(threadA);
    expect(revoke.mock.calls.map(([url]) => url)).toEqual(["blob:a1", "blob:a2"]);
  });

  it("a send that fails after the server acknowledged it leaves the handed-off previews shown", () => {
    using revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const previews = createOptimisticBlobPreviews();
    const sent = message("m1", "blob:m1");
    previews.track(threadA, sent);
    let state = applyOptimisticUserMessagesAction(emptyOptimisticUserMessages(threadA), threadA, [
      sent,
    ]);
    state = reconcileOptimisticUserMessages(state, threadA, ids("m1"));
    previews.handOff(state);

    previews.release(threadA, sent);
    expect(revoke).not.toHaveBeenCalled();

    previews.revokeThread(threadA);
    expect(revoke.mock.calls.map(([url]) => url)).toEqual(["blob:m1"]);
  });

  it("a send that fails before acknowledgement revokes its previews", () => {
    using revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const previews = createOptimisticBlobPreviews();
    const sent = message("m1", "blob:m1");
    previews.track(threadA, sent);
    const state = applyOptimisticUserMessagesAction(emptyOptimisticUserMessages(threadA), threadA, [
      sent,
    ]);
    previews.handOff(reconcileOptimisticUserMessages(state, threadA, ids()));

    previews.release(threadA, sent);
    expect(revoke.mock.calls.map(([url]) => url)).toEqual(["blob:m1"]);
  });
});

describe("scoped optimistic sends", () => {
  it("routes late ACK and failure to the sending environment and thread after switching", () => {
    using revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const first = optimisticThread("one/a", threadA);
    const otherThread = optimisticThread("one/b", threadB);
    const otherEnvironment = optimisticThread("two/a", threadA);
    const pending = message("same", "blob:pending");
    const leave = first.subscribe(() => {});
    first.send(pending);
    first.send(message("later"));
    leave();
    otherThread.send(message("same"));
    otherEnvironment.send(message("same"));
    first.accept(pending.id);
    expect(revoke).not.toHaveBeenCalled();
    const back = optimisticThread("one/a", threadA);
    back.update((state) => reconcileOptimisticUserMessages(state, threadA, ids("unrelated")));
    expect(back.snapshot().messages).toEqual([
      { ...pending, dispatchAccepted: true },
      message("later"),
    ]);
    expect(otherThread.snapshot().messages).toEqual([message("same")]);
    expect(otherEnvironment.snapshot().messages).toEqual([message("same")]);
    first.fail(message("later"));
    expect(back.snapshot().messages).toHaveLength(1);
    back.update((state) => reconcileOptimisticUserMessages(state, threadA, ids("same")));
    expect(back.snapshot().messages).toEqual([]);
    expect(revoke.mock.calls).toEqual([["blob:pending"]]);
    otherThread.fail(message("same"));
    otherEnvironment.fail(message("same"));
  });

  it("never recreates an echoed row on a delayed ACK after editing or cancellation", () => {
    const sender = optimisticThread("edit/a", threadA);
    const row = message("edited");
    sender.send(row);
    const back = optimisticThread("edit/a", threadA);
    back.update((state) => reconcileOptimisticUserMessages(state, threadA, ids("edited")));
    expect(sender.has(row.id)).toBe(false);
    sender.accept(row.id);
    back.update((state) => reconcileOptimisticUserMessages(state, threadA, ids()));
    expect(back.snapshot().messages).toEqual([]);
  });

  it("clears a deleted thread without reviving it on a late dispatch result", () => {
    using revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const sender = optimisticThread("deleted/a", threadA);
    const row = message("deleted", "blob:deleted");
    sender.send(row);
    sender.send(row);
    expect(sender.snapshot().messages).toHaveLength(1);
    optimisticThread("deleted/a", threadA).clear();
    sender.accept(row.id);
    sender.fail(row);
    expect(sender.snapshot().messages).toEqual([]);
    expect(revoke.mock.calls).toEqual([["blob:deleted"]]);
  });

  it("holds previews until the last view detaches and releases failed uploads while away", () => {
    using revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const sender = optimisticThread("previews/a", threadA);
    const leave = sender.subscribe(() => {});
    const close = sender.subscribe(() => {});
    const failed = message("failed", "blob:failed");
    sender.send(message("echo", "blob:echo"));
    sender.send(failed);
    sender.update((state) => reconcileOptimisticUserMessages(state, threadA, ids("echo")));
    leave();
    expect(revoke).not.toHaveBeenCalled();
    close();
    expect(revoke.mock.calls).toEqual([["blob:echo"]]);
    sender.fail(failed);
    expect(revoke.mock.calls).toEqual([["blob:echo"], ["blob:failed"]]);
    expect(sender.snapshot().messages).toEqual([]);
  });
});

it("marks only the latest prompt on ACK or echo, independent of model replies", () => {
  const prompt = message("prompt");
  const rows = [message("older"), prompt, { ...message("reply"), role: "assistant" as const }];
  expect(latestSavedUserMessageId(rows, [prompt], ids("older"))).toBeNull();
  expect(latestSavedUserMessageId(rows, [], ids("older"))).toBeNull();
  expect(latestSavedUserMessageId(rows, [{ ...prompt, dispatchAccepted: true }], ids())).toBe(
    prompt.id,
  );
  expect(latestSavedUserMessageId(rows, [], ids("prompt"))).toBe(prompt.id);
});
