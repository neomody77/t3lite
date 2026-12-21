import { SEND_LOG_LIMIT, type SendLogEntry } from "@t3tools/client-runtime/operations/sendLog";
import { expect, it } from "vite-plus/test";
import { appendSendLog, clearSendLog, readSendLog } from "./sendLogStore";

it("keeps the newest 500 concurrent writes across connections and starts clean after clearing", async () => {
  await clearSendLog();
  await using cleanup = new AsyncDisposableStack();
  cleanup.defer(clearSendLog);
  const entries = Array.from({ length: SEND_LOG_LIMIT + 2 }, (_, index): SendLogEntry => ({
    v: 1,
    at: index,
    stage: "intent",
    environmentId: "env",
    threadId: "thread",
    messageId: `message-${index}`,
    commandId: `command-${index}`,
  }));
  await Promise.all(entries.map(appendSendLog));
  expect(await readSendLog()).toEqual(entries.slice(2));
  await clearSendLog();
  expect(await readSendLog()).toEqual([]);
  await appendSendLog(entries[0]!);
  expect(await readSendLog()).toEqual([entries[0]]);
});
