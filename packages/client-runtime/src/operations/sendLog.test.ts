import { expect, it } from "@effect/vitest";
import { AVAILABLE_CONNECTION_STATE, ConnectionTransientError } from "../connection/model.ts";
import { trackSendConnection } from "../connection/sendDiagnostics.ts";
import {
  formatSendLog,
  installSendLogWriter,
  recordSendEvent,
  SEND_LOG_LIMIT,
  type SendLogEntry,
} from "./sendLog.ts";

it("samples connection changes only for the sender and strips private failure details", () => {
  const entries: SendLogEntry[] = [];
  const stop = installSendLogWriter((entry) => {
    entries.push(entry);
  });
  const tracker = trackSendConnection("lab");
  const ids = { environmentId: "lab", threadId: "t", messageId: "m", commandId: "c" };
  const connected = {
    ...AVAILABLE_CONNECTION_STATE,
    phase: "connected" as const,
    generation: 1,
    attempt: 1,
  };
  try {
    tracker.update(connected, 10);
    recordSendEvent({ ...ids, stage: "dispatch" });
    tracker.update(
      {
        ...connected,
        phase: "backoff",
        lastFailure: new ConnectionTransientError({
          reason: "network",
          detail: "private error",
          verificationCode: "private code",
        }),
      },
      20,
    );
    recordSendEvent({ ...ids, stage: "unconfirmed" });
    tracker.update({ ...connected, generation: 2 }, 30);
    recordSendEvent({ ...ids, stage: "reconciled" });
    recordSendEvent({ ...ids, environmentId: "other", stage: "intent" });
    tracker.dispose();
    recordSendEvent({ ...ids, stage: "intent" });
  } finally {
    tracker.dispose();
    stop();
  }
  expect(entries.map((entry) => entry.connection?.phase)).toEqual([
    "connected",
    "backoff",
    "connected",
    undefined,
    undefined,
  ]);
  expect(entries[2]?.connection).toMatchObject({
    generation: 2,
    disconnectedAt: 20,
    since: 30,
    failure: "network",
  });
  expect(JSON.stringify(entries)).not.toContain("private");
  const injected = {
    ...entries[2]!,
    connection: { ...entries[2]!.connection!, detail: "private" },
  };
  expect(formatSendLog([injected])).not.toContain("private");
});

it("allowlists fields before writing and again when exporting local JSONL", () => {
  const entries: SendLogEntry[] = [];
  const stop = installSendLogWriter((entry) => {
    entries.push(entry);
  });
  const event = {
    stage: "intent" as const,
    environmentId: "lab",
    threadId: "thread:fixture",
    messageId: "m",
    commandId: "c",
    text: "private",
    attachments: [{ name: "private.jpg" }],
    context: { path: "/private" },
  };
  try {
    recordSendEvent(event);
    recordSendEvent({ ...event, messageId: "https://private.test" });
  } finally {
    stop();
  }
  expect(entries).toHaveLength(1);
  expect(JSON.stringify(entries)).not.toContain("private");
  const injected = { ...entries[0]!, error: "private", url: "private" };
  const exported = formatSendLog([injected, { ...injected, commandId: "line\nbreak" }]);
  expect(exported).toBe(JSON.stringify(entries[0]));
  const lines = formatSendLog(
    Array.from({ length: SEND_LOG_LIMIT + 1 }, (_, at) => ({ ...injected, at })),
  ).split("\n");
  expect(lines).toHaveLength(SEND_LOG_LIMIT);
  expect(JSON.parse(lines[0]!)).toMatchObject({ at: 1 });
});
