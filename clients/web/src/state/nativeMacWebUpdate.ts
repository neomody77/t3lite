import { useSyncExternalStore } from "react";

import {
  getNativeMacBridge,
  type NativeMacWebUpdateBridge,
  type NativeMacWebUpdateState,
} from "../connection/nativeMacBridge";

export interface NativeMacWebUpdateStore {
  readonly subscribe: (listener: () => void) => () => void;
  readonly getSnapshot: () => NativeMacWebUpdateState | null;
  readonly setState: (state: NativeMacWebUpdateState) => void;
}

export function createNativeMacWebUpdateStore(
  getBridge: () => NativeMacWebUpdateBridge | undefined,
): NativeMacWebUpdateStore {
  let snapshot: NativeMacWebUpdateState | null = null;
  let generation = 0;
  let unsubscribeBridge: (() => void) | null = null;
  let initialReadInFlight = false;
  const listeners = new Set<() => void>();

  const notify = () => {
    for (const listener of listeners) listener();
  };

  const setState = (next: NativeMacWebUpdateState) => {
    generation += 1;
    snapshot = next;
    notify();
  };

  const ensureConnected = () => {
    const bridge = getBridge();
    if (!bridge) return;
    if (!unsubscribeBridge) {
      unsubscribeBridge = bridge.onStateChange((next) => {
        setState(next);
      });
    }
    if (snapshot === null && !initialReadInFlight) {
      initialReadInFlight = true;
      const startGeneration = generation;
      void bridge
        .getState()
        .then((initial) => {
          if (generation === startGeneration) {
            snapshot = initial;
            notify();
          }
        })
        .catch(() => {})
        .finally(() => {
          initialReadInFlight = false;
        });
    }
  };

  const subscribe = (listener: () => void) => {
    listeners.add(listener);
    ensureConnected();
    return () => {
      listeners.delete(listener);
      if (listeners.size === 0 && unsubscribeBridge) {
        unsubscribeBridge();
        unsubscribeBridge = null;
      }
    };
  };

  return {
    subscribe,
    getSnapshot: () => snapshot,
    setState,
  };
}

const getWebUpdateBridge = (): NativeMacWebUpdateBridge | undefined =>
  getNativeMacBridge()?.webUpdate;

const defaultStore = createNativeMacWebUpdateStore(getWebUpdateBridge);

export function useNativeMacWebUpdateState(): NativeMacWebUpdateState | null {
  return useSyncExternalStore(defaultStore.subscribe, defaultStore.getSnapshot, () => null);
}

export async function checkNativeMacWebUpdate(options?: {
  readonly autoDownload?: boolean;
  readonly quiet?: boolean;
}): Promise<NativeMacWebUpdateState | null> {
  const bridge = getWebUpdateBridge();
  if (!bridge) return null;
  const next = await bridge.check(options);
  defaultStore.setState(next);
  return next;
}

export async function downloadNativeMacWebUpdate(): Promise<NativeMacWebUpdateState | null> {
  const bridge = getWebUpdateBridge();
  if (!bridge) return null;
  const next = await bridge.download();
  defaultStore.setState(next);
  return next;
}

export async function applyNativeMacWebUpdate(): Promise<NativeMacWebUpdateState | null> {
  const bridge = getWebUpdateBridge();
  if (!bridge) return null;
  const next = await bridge.apply();
  defaultStore.setState(next);
  return next;
}

export async function resetNativeMacWebUpdate(): Promise<NativeMacWebUpdateState | null> {
  const bridge = getWebUpdateBridge();
  if (!bridge) return null;
  const next = await bridge.resetToBundled();
  defaultStore.setState(next);
  return next;
}
