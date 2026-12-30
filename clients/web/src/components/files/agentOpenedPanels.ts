import { scopeThreadRef } from "@t3tools/client-runtime/environment";
import type { EnvironmentId, PanelStreamEvent, ThreadId } from "@t3tools/contracts";

import { useRightPanelStore } from "~/rightPanelStore";
import { appAtomRegistry } from "~/rpc/atomRegistry";
import { environmentSummaries } from "~/state/presentation";
import { serverEnvironment } from "~/state/server";

const lastSequenceByEnvironment = new Map<EnvironmentId, number>();

export function handlePanelStreamEvent(
  environmentId: EnvironmentId,
  event: PanelStreamEvent,
): void {
  const seen = lastSequenceByEnvironment.get(environmentId) ?? -1;
  if (event.type === "ready") {
    if (event.sequence > seen) {
      lastSequenceByEnvironment.set(environmentId, event.sequence);
    }
    return;
  }
  if (event.sequence <= seen) return;
  lastSequenceByEnvironment.set(environmentId, event.sequence);
  const threadRef = scopeThreadRef(environmentId, event.threadId as ThreadId);
  const store = useRightPanelStore.getState();
  if (event.kind === "directory") {
    store.openFolder(threadRef, event.path, {
      ...(event.title ? { title: event.title } : {}),
      focus: event.focus ?? true,
      automatic: true,
    });
  } else {
    store.openFile(threadRef, event.path);
  }
}

export function resetAgentOpenedPanelsForTests(): void {
  lastSequenceByEnvironment.clear();
}

/**
 * Watches connected environments for agent-initiated `panel.open` events so an
 * agent can open a directory or file in its thread's right sidebar live.
 */
export function startAgentOpenedPanels(): () => void {
  const unmounts = new Map<EnvironmentId, () => void>();
  const syncEnvironments = (environmentIds: ReadonlyArray<EnvironmentId>) => {
    for (const [environmentId, unmount] of unmounts) {
      if (environmentIds.includes(environmentId)) continue;
      unmount();
      unmounts.delete(environmentId);
    }
    for (const environmentId of environmentIds) {
      if (!unmounts.has(environmentId)) {
        const atom = serverEnvironment.watchPanelEvents(
          environmentId,
          () => lastSequenceByEnvironment.get(environmentId),
          (event) => handlePanelStreamEvent(environmentId, event),
        );
        unmounts.set(environmentId, appAtomRegistry.mount(atom));
      }
    }
  };
  const stop = appAtomRegistry.subscribe(
    environmentSummaries.connectedEnvironmentIdsAtom,
    syncEnvironments,
    { immediate: true },
  );
  return () => {
    stop();
    for (const unmount of unmounts.values()) unmount();
    unmounts.clear();
  };
}
