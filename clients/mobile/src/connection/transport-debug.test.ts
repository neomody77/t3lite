import * as Effect from "effect/Effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { TailcatPath } from "../../modules/t3-tailcat";
import { commandSent, observeTransport } from "./transport-debug";

const connection = {
  httpBaseUrl: "https://private.example",
  socketUrl: "wss://private.example/?token=secret",
};
function setup() {
  vi.useFakeTimers();
  const log = vi.spyOn(console, "info").mockImplementation(() => {});
  const remove = vi.fn();
  let change = (_state: string) => {};
  const activity = {
    currentState: "active",
    addEventListener: vi.fn((_event: "change", listener: typeof change) => {
      change = listener;
      return { remove };
    }),
  };
  const closeTransport = Effect.sync(() => {});
  const path = vi.fn<() => Promise<TailcatPath>>(async () => ({
    kind: "direct" as const,
    latencyMs: 12.3,
    address: "private",
  }));
  const probes = new WeakMap([[closeTransport, { valid: () => true, path }]]);
  return {
    activity,
    change: (state: string) => change(state),
    remove,
    path,
    probes,
    log,
    native: { ...connection, closeTransport },
  };
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("mobile transport debug", () => {
  it("correlates dispatch with its own lease and rate-limits foreground probes", async () => {
    const { activity, change, native, probes, log, path } = setup();
    const stop = observeTransport(native, activity, probes);
    await vi.advanceTimersByTimeAsync(5100);
    commandSent(native, "steer", probes);
    commandSent(native, "stop", probes);
    commandSent(connection, "message", probes);
    await vi.advanceTimersByTimeAsync(1);
    expect(path).toHaveBeenCalledTimes(2);
    const records = log.mock.calls.map(([line]) =>
      JSON.parse(String(line).slice("[T3LiteTransport] ".length)),
    );
    expect(records[2]).toMatchObject({
      event: "rpc-dispatch",
      connection: records[0].connection,
      operation: "steer",
      route: "native-tailcat",
    });
    expect(records[4].connection).not.toBe(records[0].connection);
    expect(records[5]).toMatchObject({ event: "tailcat-probe", connection: records[0].connection });
    change("background");
    await vi.advanceTimersByTimeAsync(31000);
    commandSent(native, "promote", probes);
    stop();
    expect(path).toHaveBeenCalledTimes(2);
    expect(vi.getTimerCount()).toBe(0);
    expect(JSON.stringify(log.mock.calls)).not.toMatch(/private|secret/);
  });
  it.each([undefined, "0", "true", "1"])("enables only the explicit flag (%s)", async (value) => {
    vi.stubEnv("EXPO_PUBLIC_T3LITE_TRANSPORT_DEBUG", value);
    vi.resetModules();
    const debug = await import("./transport-debug");
    vi.unstubAllEnvs();
    const { native, activity, log } = setup();
    expect(debug.transportDebugEnabled).toBe(value === "1");
    if (value === "1") {
      expect(debug.tailcatProbes).toBeDefined();
      return;
    }
    debug.observeTransport(native, activity)();
    expect(log).not.toHaveBeenCalled();
    expect(activity.addEventListener).not.toHaveBeenCalled();
  });

  it("never attributes an unrelated probe to a business socket", () => {
    const { activity, log, probes, path } = setup();
    observeTransport(connection, activity, probes)();
    observeTransport({ ...connection, closeTransport: Effect.void }, activity, probes)();
    expect(log.mock.calls[0]?.[0]).toContain('"route":"http-ws","http":"https","socket":"wss"');
    expect(log.mock.calls[2]?.[0]).toContain('"route":"unknown"');
    expect(JSON.stringify(log.mock.calls)).not.toMatch(/private|secret/);
    expect(path).not.toHaveBeenCalled();
  });

  it("rejects unexpected native values and detects changes to relay", async () => {
    const { activity, native, log, probes, path } = setup();
    path
      .mockResolvedValueOnce({ kind: "secret", latencyMs: "private" } as unknown as TailcatPath)
      .mockResolvedValueOnce({ kind: "relay" });
    const stop = observeTransport(native, activity, probes);
    await vi.advanceTimersByTimeAsync(30_000);
    stop();
    expect(log.mock.calls[2]?.[0]).toContain('"kind":"relay","previous":"unknown"');
    expect(JSON.stringify(log.mock.calls)).not.toMatch(/private|secret/);
  });

  it("samples only in foreground, whitelists output and releases resources", async () => {
    const { activity, native, log, change, probes, path, remove } = setup();
    activity.currentState = "background";
    const stop = observeTransport(native, activity, probes);
    expect(path).not.toHaveBeenCalled();
    change("active");
    await vi.advanceTimersByTimeAsync(0);
    expect(log.mock.calls[0]?.[0]).toContain("native-tailcat");
    expect(log.mock.calls[1]?.[0]).toContain('"kind":"direct","latencyMs":12');
    path.mockRejectedValueOnce(new Error("secret"));
    await vi.advanceTimersByTimeAsync(30_000);
    expect(log.mock.calls[2]?.[0]).toContain('"kind":"unknown","previous":"direct"');
    change("background");
    await vi.advanceTimersByTimeAsync(90_000);
    expect(path).toHaveBeenCalledTimes(2);
    change("active");
    stop();
    await vi.advanceTimersByTimeAsync(90_000);
    expect(log).toHaveBeenCalledTimes(4);
    expect(remove).toHaveBeenCalledOnce();
    expect(vi.getTimerCount()).toBe(0);
    expect(JSON.stringify(log.mock.calls)).not.toMatch(/private|secret/);
  });
});
