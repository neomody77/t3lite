import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import {
  bindDiagnostics,
  clientDiagnostics as api,
  DIAGNOSTICS_BUFFER_LIMIT,
  formatLocalDiagnostics,
  installDiagnosticsStore,
  recordDiagnosticEvent,
  type StoredDiagnosticEntry,
} from "./diagnostics.ts";

const id = "environment-one";
const create = (envId = id, route: Parameters<typeof bindDiagnostics>[1] = "rtc") => {
  const wait = Promise.withResolvers<{ status: string }>();
  const call = vi.fn<Parameters<typeof bindDiagnostics>[2]>(async (input) => {
    if (input.action === "wait") return wait.promise;
    return { status: "stored", code: "report1" };
  });
  const binding = bindDiagnostics(envId, route, call);
  return { call, wait, binding };
};

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(1_700_000_000_000);
});

afterEach(() => {
  api.stop(id);
  api.stop("other");
  vi.useRealTimers();
});

it("records locally by default without phoning home or opening a pull", () => {
  const { binding, call } = create();
  binding.record("message");
  recordDiagnosticEvent(id, "error", "send:rejected:refused");
  const snap = api.snapshot(id);
  expect(snap).toMatchObject({
    available: true,
    recording: true,
    remote: false,
    events: [
      { event: "connected", route: "rtc", atMs: 0 },
      { event: "message", route: "rtc", atMs: 0 },
      { event: "error", route: "rtc", atMs: 0 },
    ],
  });
  expect(snap.entries[2]).toMatchObject({
    event: "error",
    route: "rtc",
    detail: "send:rejected:refused",
  });
  expect(vi.getTimerCount()).toBe(0);
  expect(call).not.toHaveBeenCalled();
  binding.close();
  expect(api.snapshot(id).available).toBe(false);
  expect(api.snapshot(id).events.at(-1)).toMatchObject({ event: "disconnected", route: "rtc" });
});

it("retains the local rolling buffer across disconnects and caps wire projection at 100 recent rows within 15 minutes", async () => {
  const { binding, call } = create();
  // Seed an old event 20 minutes before newest to ensure wire atMs stays <= 900000.
  vi.setSystemTime(1_700_000_000_000 + 20 * 60_000);
  for (let i = 0; i < DIAGNOSTICS_BUFFER_LIMIT + 20; i++) {
    binding.record("sync");
  }
  const snap = api.snapshot(id);
  expect(snap.entries).toHaveLength(DIAGNOSTICS_BUFFER_LIMIT);
  expect(snap.events).toHaveLength(100);
  expect(snap.events.every((e) => e.atMs >= 0 && e.atMs <= 900_000)).toBe(true);
  binding.close();
  expect(api.snapshot(id).entries).toHaveLength(DIAGNOSTICS_BUFFER_LIMIT);
  expect(api.snapshot(id).entries.at(-1)?.event).toBe("disconnected");
  expect(call).not.toHaveBeenCalled();
  expect(formatLocalDiagnostics(api.snapshot(id).entries.slice(-1))).toContain("disconnected");
});

it("sends only the exact local preview and refuses forged, stale, or cross-device snapshots", async () => {
  const { binding, call } = create();
  binding.record("steer");
  const preview = api.snapshot(id);
  binding.record("message");
  expect(call).not.toHaveBeenCalled();
  api.upload(id, { ...preview });
  expect(call).not.toHaveBeenCalled();
  api.upload(id, preview);
  await vi.advanceTimersByTimeAsync(1);
  expect(call).toHaveBeenCalledOnce();
  expect(call.mock.calls[0]?.[0]).toEqual({
    action: "upload",
    events: [
      { event: "connected", route: "rtc", atMs: 0 },
      { event: "steer", route: "rtc", atMs: 0 },
    ],
  });
  expect(api.snapshot(id).result).toBe("uploaded");
  expect(api.snapshot(id).remote).toBe(false);

  const second = create("other", "ws");
  api.upload("other", preview);
  expect(call).toHaveBeenCalledOnce();
  second.binding.close();
  binding.close();
});

it.each(["revoke", "stop", "clear", "disconnect", "replace", "expire"])(
  "revokes or aborts a late pull after %s",
  async (mode) => {
    const { binding, call, wait } = create();
    const preview = api.snapshot(id);
    api.allowOnce(id);
    expect(call.mock.calls[0]?.[0]).toEqual({ action: "wait" });
    let next: ReturnType<typeof create> | undefined;
    if (mode === "revoke") api.revoke(id);
    if (mode === "stop") api.stop(id);
    if (mode === "clear") api.clear(id);
    if (mode === "disconnect") binding.close();
    if (mode === "replace") {
      next = create(id, "ws");
      api.upload(id, preview);
    }
    if (mode === "expire") await vi.advanceTimersByTimeAsync(900_001);
    wait.resolve({ status: "requested" });
    await vi.advanceTimersByTimeAsync(1);
    if (mode !== "clear") {
      expect(call.mock.calls[0]?.[1].aborted).toBe(true);
      expect(api.snapshot(id).remote).toBe(false);
    } else {
      expect(call.mock.calls[0]?.[1].aborted).toBe(true);
      expect(api.snapshot(id).remote).toBe(false);
    }
    if (mode === "stop" || mode === "clear") {
      expect(api.snapshot(id).events).toHaveLength(0);
    } else if (mode === "disconnect" || mode === "expire" || mode === "revoke") {
      // Local rolling history survives revoke, disconnect, and remote pull expiry.
      expect(api.snapshot(id).entries.length).toBeGreaterThan(0);
    }
    expect(call).toHaveBeenCalledOnce();
    binding.close();
    next?.binding.close();
  },
);

it("hydrates persisted entries without losing startup events and ignores invalid rows", async () => {
  const hydrateId = "hydrate-env";
  const persisted: StoredDiagnosticEntry[] = [
    {
      v: 1,
      environmentId: hydrateId,
      at: 1_699_999_990_000,
      event: "disconnected",
      route: "rtc",
      detail: "phase:backoff:timeout",
    },
    {
      v: 1,
      environmentId: hydrateId,
      at: 1_699_999_995_000,
      event: "error",
      route: "rtc",
      detail: "BAD FREE TEXT SHOULD BE DROPPED",
    },
  ];
  const append = vi.fn();
  const clear = vi.fn();
  const dispose = installDiagnosticsStore({
    load: async () => persisted,
    append,
    clear,
  });
  try {
    const { binding } = create(hydrateId);
    await Promise.resolve();
    await Promise.resolve();
    const snap = api.snapshot(hydrateId);
    expect(snap.entries.map((e) => e.event)).toEqual(["disconnected", "error", "connected"]);
    expect(snap.entries[0]?.detail).toBe("phase:backoff:timeout");
    expect(snap.entries[1]?.detail).toBeUndefined();
    expect(append).toHaveBeenCalled();
    api.clear(hydrateId);
    expect(clear).toHaveBeenCalledWith(hydrateId);
    binding.close();
  } finally {
    dispose();
  }
});

it("limits a single pull to 100 rows and consumes the grant", async () => {
  const { binding, call, wait } = create();
  for (let i = 0; i < 150; i++) binding.record("sync");
  api.allowOnce(id);
  api.allowOnce(id);
  wait.resolve({ status: "requested" });
  await vi.advanceTimersByTimeAsync(1);
  expect(call).toHaveBeenCalledTimes(2);
  expect(call.mock.calls[1]?.[0].action).toBe("respond");
  expect(call.mock.calls[1]?.[0].events).toHaveLength(100);
  expect(api.snapshot(id)).toMatchObject({ remote: false, result: "pulled" });
  binding.close();
});
