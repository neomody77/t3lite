import { EnvironmentId, ThreadId } from "@t3tools/contracts";
import { expect, it } from "vite-plus/test";
import { toastErrorCopyText } from "./toast.logic";
import { stackedThreadToast } from "./toastHelpers";

const description = "Thread has a queued user message. Send or remove it before settling.";
const source = ThreadId.make("source-thread");

it("keeps a list action error global and copies the failed thread only", () => {
  const toast = stackedThreadToast({
    type: "error",
    title: "Failed to settle thread",
    description,
    data: { copyThreadId: source },
  });
  expect(toast.description).toBe(description);
  expect(toast.data?.threadRef).toBeUndefined();
  expect(toast.data?.threadId).toBeUndefined();
  expect(toastErrorCopyText(description, toast.data)).toBe(
    `${description}\nthreadId: source-thread`,
  );
});

it("prefers the operation source, then the scoped reference, then a legacy thread ID", () => {
  const threadRef = { environmentId: EnvironmentId.make("env"), threadId: ThreadId.make("scoped") };
  const threadId = ThreadId.make("legacy");
  expect(toastErrorCopyText("error", { copyThreadId: source, threadRef, threadId })).toBe(
    "error\nthreadId: source-thread",
  );
  expect(toastErrorCopyText("error", { threadRef, threadId })).toBe("error\nthreadId: scoped");
  expect(toastErrorCopyText("error", { threadId })).toBe("error\nthreadId: legacy");
  expect(toastErrorCopyText("error")).toBe("error");
  const copied = "error\nthreadId: original";
  expect(toastErrorCopyText(copied, { threadId })).toBe(copied);
});

it("does not append malformed thread metadata to a clipboard report", () => {
  for (const value of [
    "https://example.invalid/t/1",
    "id\nother",
    "user@example.invalid",
    "token=value",
  ]) {
    expect(toastErrorCopyText("error", { threadId: ThreadId.make(value) })).toBe("error");
  }
});
