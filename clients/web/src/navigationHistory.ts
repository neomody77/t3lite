import { useSyncExternalStore } from "react";

export type HistoryDirection = "back" | "forward";

const hasNavigationApi = (): boolean =>
  typeof window !== "undefined" &&
  "navigation" in window &&
  window.navigation != null &&
  typeof window.navigation.addEventListener === "function";

let fallbackInstalled = false;
let fallbackMaxIndex = 0;
const fallbackListeners = new Set<() => void>();

function readFallbackHistoryIndex(): number {
  if (typeof window === "undefined") return 0;
  const state = window.history.state as { __TSR_index?: unknown } | null;
  const raw = state?.__TSR_index;
  return typeof raw === "number" && Number.isFinite(raw) && raw >= 0 ? raw : 0;
}

function notifyFallbackListeners(): void {
  const index = readFallbackHistoryIndex();
  if (index > fallbackMaxIndex) fallbackMaxIndex = index;
  for (const listener of fallbackListeners) listener();
}

function installFallbackTracker(): void {
  if (fallbackInstalled || typeof window === "undefined") return;
  fallbackInstalled = true;
  fallbackMaxIndex = readFallbackHistoryIndex();

  const originalPushState = window.history.pushState.bind(window.history);
  window.history.pushState = (...args) => {
    originalPushState(...args);
    // A fresh push truncates any forward stack past the new entry.
    fallbackMaxIndex = readFallbackHistoryIndex();
    notifyFallbackListeners();
  };

  const originalReplaceState = window.history.replaceState.bind(window.history);
  window.history.replaceState = (...args) => {
    originalReplaceState(...args);
    notifyFallbackListeners();
  };

  window.addEventListener("popstate", notifyFallbackListeners);
}

function subscribeToNavigationHistory(onChange: () => void): () => void {
  if (hasNavigationApi()) {
    window.navigation.addEventListener("currententrychange", onChange);
    return () => window.navigation.removeEventListener("currententrychange", onChange);
  }
  installFallbackTracker();
  fallbackListeners.add(onChange);
  return () => {
    fallbackListeners.delete(onChange);
  };
}

export function canNavigateHistory(direction: HistoryDirection): boolean {
  if (hasNavigationApi()) {
    return direction === "back" ? window.navigation.canGoBack : window.navigation.canGoForward;
  }
  installFallbackTracker();
  const index = readFallbackHistoryIndex();
  return direction === "back" ? index > 0 : index < fallbackMaxIndex;
}

export function navigateHistory(direction: HistoryDirection) {
  if (direction === "back") window.history.back();
  else window.history.forward();
}

/** Uses the Navigation API on Chromium/Electron and falls back to history state on WKWebView/Safari. */
export function useCanNavigateHistory(direction: HistoryDirection): boolean {
  return useSyncExternalStore(
    subscribeToNavigationHistory,
    () => canNavigateHistory(direction),
    () => false,
  );
}
