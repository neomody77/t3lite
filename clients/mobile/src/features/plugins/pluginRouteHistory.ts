export interface PluginRouteState {
  readonly path: string;
  readonly params: Readonly<Record<string, string>>;
}

export function serializePluginRouteKey(route: PluginRouteState): string {
  const sortedEntries = Object.entries(route.params).sort(([a], [b]) => a.localeCompare(b));
  return JSON.stringify([route.path, sortedEntries]);
}

export function pushPluginRouteHistory(
  stack: readonly PluginRouteState[],
  nextRoute: PluginRouteState,
  options?: { readonly replace?: boolean; readonly maxEntries?: number },
): PluginRouteState[] {
  const maxEntries = options?.maxEntries ?? 50;
  if (options?.replace || stack.length === 0) {
    const base = stack.length === 0 ? [] : stack.slice(0, -1);
    const updated = [...base, nextRoute];
    return updated.length > maxEntries ? updated.slice(updated.length - maxEntries) : updated;
  }
  const top = stack[stack.length - 1]!;
  if (serializePluginRouteKey(top) === serializePluginRouteKey(nextRoute)) {
    return [...stack];
  }
  const updated = [...stack, nextRoute];
  return updated.length > maxEntries ? updated.slice(updated.length - maxEntries) : updated;
}

export function popPluginRouteHistory(
  stack: readonly PluginRouteState[],
): { readonly stack: PluginRouteState[]; readonly previous: PluginRouteState } | null {
  if (stack.length <= 1) return null;
  const nextStack = stack.slice(0, -1);
  return { stack: nextStack, previous: nextStack[nextStack.length - 1]! };
}

export type PluginBackStep =
  | { readonly kind: "overlay" }
  | {
      readonly kind: "route";
      readonly stack: PluginRouteState[];
      readonly previous: PluginRouteState;
    }
  | { readonly kind: "webview" }
  | { readonly kind: "exit" };

/**
 * Resolve plugin back navigation with SPA route history ahead of WebView history,
 * so Android WebView's initial `about:blank` entry never hijacks in-plugin back.
 */
export function resolvePluginBackStep(input: {
  readonly hasOverlay: boolean;
  readonly routeStack: readonly PluginRouteState[];
  readonly webCanGoBack: boolean;
}): PluginBackStep {
  if (input.hasOverlay) return { kind: "overlay" };
  const popped = popPluginRouteHistory(input.routeStack);
  if (popped) {
    return { kind: "route", stack: popped.stack, previous: popped.previous };
  }
  if (input.webCanGoBack) return { kind: "webview" };
  return { kind: "exit" };
}
