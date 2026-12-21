import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { BulkPacer } from "./bulkPacer";
import { Transfers } from "./transfers";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["performance", "setTimeout", "clearTimeout"] });
});

afterEach(() => {
  vi.useRealTimers();
});

it("ignores idle RTT, holds pressure between watermarks and recovers from stale samples", () => {
  const p = new BulkPacer();
  p.sample(0, 500);
  expect(p.stats().spacingMs).toBe(0);
  p.sample(256 << 10);
  vi.advanceTimersByTime(1000);
  p.sample(128 << 10);
  vi.advanceTimersByTime(1000);
  expect(p.stats().spacingMs).toBe(64);
  p.sample(64 << 10);
  vi.advanceTimersByTime(250);
  expect(p.stats().spacingMs).toBe(32);
  vi.advanceTimersByTime(1000);
  expect(p.stats().spacingMs).toBe(0);
  p.sample(128 << 10, 300);
  expect(p.stats().spacingMs).toBe(64);
  vi.advanceTimersByTime(3000);
  expect(p.stats().spacingMs).toBe(0);
});

it("shares progress across uploads under continuous RPCs and releases waiters on close", async () => {
  const p = new BulkPacer();
  const { signal } = new AbortController();
  p.interactive();
  const first = p.wait(signal);
  const second = p.wait(signal);
  for (let i = 0; i < 6; i++) {
    vi.advanceTimersByTime(10);
    p.interactive();
  }
  expect(p.stats().waiting).toBe(1);
  await expect(first).resolves.toBe(true);
  p.close();
  await expect(second).resolves.toBe(false);
  expect(vi.getTimerCount()).toBe(0);
});

it("pauses only upload data and cancels a blocked chunk without replay", async () => {
  const p = new BulkPacer();
  const frames: string[] = [];
  const transfers = new Transfers(
    {
      send: (data: string | ArrayBuffer) =>
        frames.push(typeof data === "string" ? JSON.parse(data).type : "data"),
    },
    vi.fn(),
    undefined,
    p,
  );
  const controller = new AbortController();
  p.pause(true);
  const result = transfers.request({
    method: "POST",
    path: "/api/attachments/upload/a.b",
    headers: {},
    body: new Blob([new Uint8Array(32768)]),
    signal: controller.signal,
  });
  transfers.receive({ type: "continue", id: 1 });
  await vi.advanceTimersByTimeAsync(100);
  expect(frames).toEqual(["request"]);
  expect(p.stats().waiting).toBe(1);
  p.interactive();
  p.pause(false);
  await vi.advanceTimersByTimeAsync(40);
  expect(transfers.sent).toBe(16384);
  p.pause(true);
  controller.abort();
  await expect(result).rejects.toMatchObject({ name: "AbortError" });
  expect(p.stats().waiting).toBe(0);
  p.pause(false);
  await vi.advanceTimersByTimeAsync(1000);
  expect(frames).toEqual(["request", "data", "cancel"]);
});

it("bounds unacknowledged uploads during RPCs and restores idle credit", async () => {
  const pacer = new BulkPacer();
  const transfers = new Transfers({ send: vi.fn() }, vi.fn(), undefined, pacer);
  const controller = new AbortController();
  const chunk = 16 << 10;
  pacer.interactive();
  const result = transfers.request({
    method: "POST",
    path: "/api/attachments/upload/a.b",
    headers: {},
    body: new Blob([new Uint8Array(20 * chunk)]),
    signal: controller.signal,
  });
  transfers.receive({ type: "continue", id: 1 });
  await vi.advanceTimersByTimeAsync(180);
  expect(transfers.sent).toBe(3 * chunk);
  pacer.interactive();
  transfers.receive({ type: "ack", id: 1, bytes: chunk });
  await vi.advanceTimersByTimeAsync(150);
  expect(transfers.sent).toBe(4 * chunk);
  await vi.advanceTimersByTimeAsync(1600);
  transfers.receive({ type: "ack", id: 1, bytes: chunk });
  await vi.advanceTimersByTimeAsync(100);
  expect(transfers.sent).toBe(18 * chunk);
  // Shrinking a full idle window must not wrap negative credit or send again.
  pacer.interactive();
  transfers.receive({ type: "ack", id: 1, bytes: chunk });
  await vi.advanceTimersByTimeAsync(100);
  expect(transfers.sent).toBe(18 * chunk);
  controller.abort();
  await expect(result).rejects.toMatchObject({ name: "AbortError" });
});
