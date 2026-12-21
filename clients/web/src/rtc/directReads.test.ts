import { afterEach, expect, it, vi } from "vite-plus/test";
import { DirectReads } from "./directReads";

afterEach(() => {
  vi.useRealTimers();
});
it("avoids duplicate full relay reads during recovery, but lets new reads use fallback", () => {
  vi.useFakeTimers();
  const reads = new DirectReads();
  const a = new AbortController().signal;
  const b = new AbortController().signal;
  reads.begin("asset", a);
  reads.begin("asset", a);
  reads.begin("asset", b);
  reads.end(a);
  expect(reads.blocksRelay("asset", undefined)).toBe(true);
  expect(reads.blocksRelay("other", undefined)).toBe(false);
  reads.end(b);
  expect(reads.blocksRelay("asset", undefined)).toBe(false);
  expect(reads.blocksRelay("asset", "bytes=65536-")).toBe(true);
  vi.advanceTimersByTime(30001);
  expect(reads.blocksRelay("asset", "bytes=65536-")).toBe(false);
});
