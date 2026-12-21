import { useState } from "react";
import { useAppActive } from "../lib/appState";
import { useDelayedStatus } from "../lib/useDelayedStatus";

// Presentation only. A cached view never grants permission to dispatch an RPC.
// Keep the same mounted subtree through a transient transport or session check,
// but forget it immediately when the target changes or access is denied.
export function useReconnectPresentation(key: string, ready: boolean, denied: boolean) {
  const [visibleKey, setVisibleKey] = useState<string | null>(null);
  const visible = !denied && (ready || visibleKey === key);
  const next = visible ? key : null;
  if (next !== visibleKey) setVisibleKey(next);
  const paused = !ready && !denied;
  const active = useAppActive();
  const delayed = useDelayedStatus(key, paused && active ? true : null, 1500);
  return { visible, paused, showNotice: paused && (!visible || delayed === true) };
}

// Only a display value is retained, in the mounted consumer. Never use this
// for the current session, permissions, callbacks or the result of a write.
export function useReconnectValue<A>(key: string, value: A | null, pending: boolean): A | null {
  const [last, setLast] = useState<{ key: string; value: A } | null>(null);
  if (pending && last?.key === key) return last.value;
  if (value === null) {
    if (last !== null) setLast(null);
  } else if (last?.key !== key || last.value !== value) {
    setLast({ key, value });
  }
  return value;
}
