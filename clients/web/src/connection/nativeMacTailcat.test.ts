import { describe, expect, it, vi } from "vite-plus/test";
import * as Effect from "effect/Effect";

import type { NativeMacBridge } from "./nativeMacBridge";
import {
  getNativeTailcatPath,
  makeNativeMacTailcatGateway,
  tailcatAddressKey,
  tailcatIdentityKey,
} from "./nativeMacTailcat";

function makeFakeBridge(overrides?: {
  open?: NativeMacBridge["tailcat"]["open"];
  close?: NativeMacBridge["tailcat"]["close"];
  isHandleOpen?: NativeMacBridge["tailcat"]["isHandleOpen"];
}) {
  const store = new Map<string, string>();
  const openHandles = new Set<string>();
  const listeners = new Set<(handles: ReadonlyArray<string>) => void>();
  let nextHandle = 1;

  const bridge: NativeMacBridge = {
    platform: "darwin",
    tailcat: {
      createIdentity: vi.fn(async () => "privkey:" + "a".repeat(64)),
      open:
        overrides?.open ??
        vi.fn(async () => {
          const handle = `${nextHandle++}`.padStart(32, "0");
          openHandles.add(handle);
          return { handle, httpBaseUrl: "http://127.0.0.1:45123" };
        }),
      close:
        overrides?.close ??
        vi.fn(async (handle: string) => {
          openHandles.delete(handle);
          return true;
        }),
      path: vi.fn(async () => ({ kind: "direct" as const, latencyMs: 12 })),
      describeAddress: vi.fn(async () => "derp.example.test"),
      isHandleOpen:
        overrides?.isHandleOpen ?? vi.fn(async (handle: string) => openHandles.has(handle)),
      onHandlesClosed: (listener) => {
        listeners.add(listener);
        return () => listeners.delete(listener);
      },
    },
    secrets: {
      getItem: vi.fn(async (key: string) => store.get(key) ?? null),
      setItem: vi.fn(async (key: string, value: string) => {
        store.set(key, value);
      }),
      removeItem: vi.fn(async (key: string) => {
        store.delete(key);
      }),
    },
    shell: {
      openExternal: vi.fn(async () => true),
      pickFolder: vi.fn(async () => null),
      onOpenUrl: () => () => {},
      isFullscreen: () => false,
      onFullscreenChange: () => () => {},
      startWindowDrag: () => {},
      toggleMaximize: () => {},
    },
  };

  return {
    bridge,
    store,
    emitClosed: (handles: ReadonlyArray<string>) => {
      for (const h of handles) openHandles.delete(h);
      for (const listener of listeners) listener(handles);
    },
  };
}

describe("makeNativeMacTailcatGateway", () => {
  it("generates and reuses identity and ref-counts shared transports", async () => {
    const { bridge, store } = makeFakeBridge();
    await Effect.runPromise(
      Effect.scoped(
        Effect.gen(function* () {
          const gateway = yield* makeNativeMacTailcatGateway(bridge);
          const connectionId = "tailcat:env-1:3773";
          yield* gateway.saveAddress(connectionId, "tcSecretAddr");

          const first = yield* gateway.open({ connectionId, remotePort: 3773 });
          const second = yield* gateway.open({ connectionId, remotePort: 3773 });
          expect(first.httpBaseUrl).toBe("http://127.0.0.1:45123/");
          expect(second.httpBaseUrl).toBe("http://127.0.0.1:45123/");
          expect(bridge.tailcat.createIdentity).toHaveBeenCalledTimes(1);
          expect(bridge.tailcat.open).toHaveBeenCalledTimes(1);
          expect(store.get(tailcatAddressKey(connectionId))).toBe("tcSecretAddr");
          expect(store.get(tailcatIdentityKey(connectionId))).toMatch(/^privkey:/);

          yield* first.close;
          expect(bridge.tailcat.close).not.toHaveBeenCalled();

          yield* second.close;
          expect(bridge.tailcat.close).toHaveBeenCalledTimes(1);

          yield* gateway.removeAddress(connectionId);
          expect(store.has(tailcatAddressKey(connectionId))).toBe(false);
          expect(store.has(tailcatIdentityKey(connectionId))).toBe(false);
        }),
      ),
    );
  });

  it("rejects non-loopback endpoints and closes the returned handle", async () => {
    const closeSpy = vi.fn(async (_handle: string) => true);
    const { bridge } = makeFakeBridge({
      open: vi.fn(async () => ({
        handle: "0".repeat(32),
        httpBaseUrl: "http://example.com:45123",
      })),
      close: closeSpy,
    });

    const exit = await Effect.runPromiseExit(
      Effect.scoped(
        Effect.gen(function* () {
          const gateway = yield* makeNativeMacTailcatGateway(bridge);
          return yield* gateway.open({
            connectionId: "tailcat:bad:3773",
            remotePort: 3773,
            address: "tcBad",
          });
        }),
      ),
    );

    expect(exit._tag).toBe("Failure");
    expect(closeSpy).toHaveBeenCalledWith("0".repeat(32));
  });

  it("invalidates cached handles when onHandlesClosed fires", async () => {
    const { bridge, emitClosed } = makeFakeBridge();
    await Effect.runPromise(
      Effect.scoped(
        Effect.gen(function* () {
          const gateway = yield* makeNativeMacTailcatGateway(bridge);
          const connectionId = "tailcat:env-2:3773";
          const first = yield* gateway.open({
            connectionId,
            remotePort: 3773,
            address: "tcAddr",
          });
          emitClosed(["1".padStart(32, "0")]);
          const second = yield* gateway.open({
            connectionId,
            remotePort: 3773,
            address: "tcAddr",
          });
          expect(bridge.tailcat.open).toHaveBeenCalledTimes(2);
          yield* first.close;
          yield* second.close;
        }),
      ),
    );
  });

  it("tracks native Tailcat path status per environment and clears on close", async () => {
    const { bridge } = makeFakeBridge();
    await Effect.runPromise(
      Effect.scoped(
        Effect.gen(function* () {
          const gateway = yield* makeNativeMacTailcatGateway(bridge);
          const connectionId = "tailcat:env-path:3773";
          const lease = yield* gateway.open({
            connectionId,
            remotePort: 3773,
            address: "tcAddr",
          });

          yield* Effect.promise(async () => {
            for (let i = 0; i < 20; i++) {
              if (getNativeTailcatPath("env-path")?.kind === "direct") break;
              await new Promise((resolve) => setTimeout(resolve, 10));
            }
          });

          expect(bridge.tailcat.path).toHaveBeenCalled();
          expect(getNativeTailcatPath("env-path")).toEqual({ kind: "direct", latencyMs: 12 });

          yield* lease.close;
          expect(getNativeTailcatPath("env-path")).toBeNull();
        }),
      ),
    );
  });

  it("exposes describeAddress and tracks multiple Tailcat routes independently per connectionId", async () => {
    const pathSpy = vi.fn(async (handle: string) =>
      handle.endsWith("1")
        ? { kind: "relay" as const, latencyMs: 85 }
        : { kind: "direct" as const, latencyMs: 5 },
    );
    const { bridge } = makeFakeBridge();
    const multiBridge: NativeMacBridge = {
      ...bridge,
      tailcat: { ...bridge.tailcat, path: pathSpy },
    };

    await Effect.runPromise(
      Effect.scoped(
        Effect.gen(function* () {
          const gateway = yield* makeNativeMacTailcatGateway(multiBridge);
          const hint = yield* gateway.describeAddress?.("tcRegionOne") ?? Effect.succeed(null);
          expect(hint).toBe("derp.example.test");

          const connA = "tailcat:env-multi:3773:1111111111111111";
          const connB = "tailcat:env-multi:3773:2222222222222222";
          const leaseA = yield* gateway.open({
            connectionId: connA,
            remotePort: 3773,
            address: "tcA",
          });
          const leaseB = yield* gateway.open({
            connectionId: connB,
            remotePort: 3773,
            address: "tcB",
          });

          yield* Effect.promise(async () => {
            for (let i = 0; i < 30; i++) {
              if (
                getNativeTailcatPath("env-multi", connA)?.kind === "relay" &&
                getNativeTailcatPath("env-multi", connB)?.kind === "direct"
              ) {
                break;
              }
              await new Promise((resolve) => setTimeout(resolve, 10));
            }
          });

          expect(getNativeTailcatPath("env-multi", connA)).toEqual({
            kind: "relay",
            latencyMs: 85,
          });
          expect(getNativeTailcatPath("env-multi", connB)).toEqual({
            kind: "direct",
            latencyMs: 5,
          });
          expect(getNativeTailcatPath("env-multi")).toEqual({ kind: "direct", latencyMs: 5 });

          yield* leaseB.close;
          expect(getNativeTailcatPath("env-multi")).toEqual({ kind: "relay", latencyMs: 85 });

          yield* leaseA.close;
          expect(getNativeTailcatPath("env-multi")).toBeNull();
        }),
      ),
    );
  });
});
