import { recordSendEvent, SEND_LOG_LIMIT } from "@t3tools/client-runtime/operations/sendLog";
import { expect, it, vi } from "vite-plus/test";
import { clearSendLog, copySendLog, installMobileSendLog } from "./send-log";

const openDatabaseAsync = vi.hoisted(() => vi.fn());
vi.mock("expo-sqlite", () => ({ openDatabaseAsync }));

it("retains the last 5,000 events in insertion order across writer replacement and serializes copy and clear", async () => {
  const { DatabaseSync } = await import("node:sqlite");
  const sqlite = new DatabaseSync(":memory:");
  openDatabaseAsync.mockRejectedValueOnce(new Error("storage unavailable")).mockResolvedValue({
    execAsync: async (sql: string) => sqlite.exec(sql),
    runAsync: async (sql: string, ...args: string[]) => sqlite.prepare(sql).run(...args),
    getAllAsync: async (sql: string) => sqlite.prepare(sql).all(),
  });
  const first = installMobileSendLog();
  const send = (index: number) =>
    recordSendEvent({
      stage: "intent",
      environmentId: "env",
      threadId: "thread",
      commandId: "cmd",
      messageId: `m${index}`,
    });
  send(0);
  const dispose = installMobileSendLog();
  first();
  try {
    using now = vi.spyOn(Date, "now");
    const base = SEND_LOG_LIMIT + 1000;
    for (let index = 1; index <= SEND_LOG_LIMIT + 1; index++) {
      now.mockReturnValue(base - index);
      send(index);
    }
    const clipboard = vi.fn(async (_text: string) => true);
    const copied = copySendLog(clipboard);
    const cleared = clearSendLog();
    send(SEND_LOG_LIMIT + 2);
    expect(await copied).toBe("copied");
    await cleared;
    const lines = clipboard.mock.calls[0]![0].split("\n");
    expect(lines).toHaveLength(SEND_LOG_LIMIT);
    expect(JSON.parse(lines[0]!)).toMatchObject({ messageId: "m2", at: base - 2 });
    expect(JSON.parse(lines[SEND_LOG_LIMIT - 1]!)).toMatchObject({
      messageId: `m${SEND_LOG_LIMIT + 1}`,
      at: base - (SEND_LOG_LIMIT + 1),
    });
    expect(await copySendLog(clipboard)).toBe("copied");
    expect(JSON.parse(clipboard.mock.calls[1]![0])).toMatchObject({
      messageId: `m${SEND_LOG_LIMIT + 2}`,
    });
    sqlite.exec(`INSERT INTO events(entry) VALUES ('broken'), ('{"text":"private"}')`);
    expect(await copySendLog(clipboard)).toBe("copied");
    expect(clipboard.mock.calls[2]).toEqual(clipboard.mock.calls[1]);
    await clearSendLog();
    expect(await copySendLog(clipboard)).toBe("empty");
    expect(clipboard).toHaveBeenCalledTimes(3);
  } finally {
    dispose();
    sqlite.close();
  }
});
