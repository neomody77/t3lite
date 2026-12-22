import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import type {
  NativeMacWebUpdateBridge,
  NativeMacWebUpdateState,
} from "../connection/nativeMacBridge";
import { createNativeMacWebUpdateStore } from "./nativeMacWebUpdate";

const baseState: NativeMacWebUpdateState = {
  enabled: true,
  status: "idle",
  bridgeVersion: 1,
  current: {
    source: "bundled",
    bundleHash: "a".repeat(64),
    version: "0.1.0",
  },
};

afterEach(() => {
  vi.restoreAllMocks();
});

describe("createNativeMacWebUpdateStore", () => {
  it("returns null when the webUpdate bridge is absent", () => {
    const store = createNativeMacWebUpdateStore(() => undefined);
    const listener = vi.fn();
    const unsub = store.subscribe(listener);
    expect(store.getSnapshot()).toBeNull();
    expect(listener).not.toHaveBeenCalled();
    unsub();
  });

  it("does not let a slower initial getState overwrite a newer pushed event", async () => {
    let resolveInitial: ((state: NativeMacWebUpdateState) => void) | undefined;
    let pushState: ((state: NativeMacWebUpdateState) => void) | undefined;

    const bridge: NativeMacWebUpdateBridge = {
      getState: () =>
        new Promise<NativeMacWebUpdateState>((resolve) => {
          resolveInitial = resolve;
        }),
      check: vi.fn(async () => baseState),
      download: vi.fn(async () => baseState),
      apply: vi.fn(async () => baseState),
      resetToBundled: vi.fn(async () => baseState),
      onStateChange: (listener) => {
        pushState = listener;
        return () => {
          pushState = undefined;
        };
      },
      onCheckRequested: () => () => {},
    };

    const store = createNativeMacWebUpdateStore(() => bridge);
    const listener = vi.fn();
    const unsub = store.subscribe(listener);

    expect(pushState).toBeDefined();
    const newerState: NativeMacWebUpdateState = { ...baseState, status: "downloading" };
    pushState?.(newerState);
    expect(store.getSnapshot()).toEqual(newerState);

    resolveInitial?.(baseState);
    await Promise.resolve();
    await Promise.resolve();

    expect(store.getSnapshot()).toEqual(newerState);
    expect(listener).toHaveBeenCalledTimes(1);
    unsub();
  });

  it("tracks state transitions and cleans up bridge subscription when last listener leaves", async () => {
    const unsubscribe = vi.fn();
    let pushState: ((state: NativeMacWebUpdateState) => void) | undefined;

    const bridge: NativeMacWebUpdateBridge = {
      getState: vi.fn(async () => baseState),
      check: vi.fn(async () => baseState),
      download: vi.fn(async () => baseState),
      apply: vi.fn(async () => baseState),
      resetToBundled: vi.fn(async () => baseState),
      onStateChange: (listener) => {
        pushState = listener;
        return unsubscribe;
      },
      onCheckRequested: () => () => {},
    };

    const store = createNativeMacWebUpdateStore(() => bridge);
    const listener = vi.fn();
    const unsub = store.subscribe(listener);

    await vi.waitFor(() => expect(store.getSnapshot()).toEqual(baseState));
    const readyState: NativeMacWebUpdateState = { ...baseState, status: "ready" };
    pushState?.(readyState);
    expect(store.getSnapshot()).toEqual(readyState);

    unsub();
    expect(unsubscribe).toHaveBeenCalledOnce();
  });
});
