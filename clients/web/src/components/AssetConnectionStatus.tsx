import { useGT } from "gt-react";
import { useSyncExternalStore } from "react";

import {
  getNativeTailcatPath,
  subscribeNativeTailcatPath,
} from "../connection/nativeMacTailcat";
import { getAssetState, subscribeAssetSession } from "../rtc/session";
import { ConnectionStatusDot } from "./ConnectionStatusDot";

function formatLatency(latencyMs: number | undefined): string | null {
  if (typeof latencyMs !== "number" || !Number.isFinite(latencyMs) || latencyMs < 0) {
    return null;
  }
  return latencyMs < 1 ? "<1 ms" : `${Math.round(latencyMs)} ms`;
}

export function AssetConnectionStatus({
  environmentId,
  activeConnectionId,
}: {
  readonly environmentId?: string | null;
  readonly activeConnectionId?: string | null;
}) {
  const gt = useGT();
  const nativeTailcatPath = useSyncExternalStore(
    subscribeNativeTailcatPath,
    () => getNativeTailcatPath(environmentId, activeConnectionId),
    () => null,
  );
  const state = useSyncExternalStore(
    subscribeAssetSession,
    getAssetState,
    () => "inactive" as const,
  );

  if (nativeTailcatPath !== null) {
    const latency = formatLatency(nativeTailcatPath.latencyMs);
    const baseLabel =
      nativeTailcatPath.kind === "direct"
        ? gt("Tailcat · Direct")
        : nativeTailcatPath.kind === "relay"
          ? gt("Tailcat · Relay")
          : gt("Tailcat · Checking path…");
    const label = latency ? `${baseLabel} (${latency})` : baseLabel;
    const dotClassName = nativeTailcatPath.kind === "direct" ? "bg-success" : "bg-warning";
    return (
      <div
        role="status"
        className="flex shrink-0 items-center gap-1.5 bg-background pl-(--workspace-gutter-start) pr-(--workspace-gutter-end) pt-1.5 text-xs leading-5 text-muted-foreground"
      >
        <ConnectionStatusDot dotClassName={dotClassName} />
        <span>{label}</span>
      </div>
    );
  }

  if (state === "inactive") return null;
  const labels = {
    connecting: gt("Attachments · Trying direct connection"),
    direct: gt("Attachments · Direct"),
    relay: gt("Attachments · Relay connection, speed limited"),
    reconnecting: gt("Attachments · Reconnecting"),
    offline: gt("Attachments · Disconnected"),
  };
  const dotClassName =
    state === "direct" ? "bg-success" : state === "offline" ? "bg-destructive" : "bg-warning";
  return (
    <div
      role="status"
      className="flex shrink-0 items-center gap-1.5 bg-background pl-(--workspace-gutter-start) pr-(--workspace-gutter-end) text-xs leading-5 text-muted-foreground"
    >
      <ConnectionStatusDot dotClassName={dotClassName} />
      <span>{labels[state]}</span>
    </div>
  );
}
