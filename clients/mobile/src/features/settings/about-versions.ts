import type { SupervisorConnectionState } from "@t3tools/client-runtime/connection";

function nonEmpty(value: string | null | undefined): string | null {
  return value?.trim() || null;
}

export function installedAppVersion(input: {
  readonly nativeVersion: string | null;
  readonly nativeBuild: string | null;
}): string | null {
  const version = nonEmpty(input.nativeVersion);
  const build = nonEmpty(input.nativeBuild);
  if (version === null) return null;
  return build === null ? version : `${version} (${build})`;
}

export function runningFrontendVersion(input: {
  readonly isDevelopment: boolean;
  readonly isEnabled: boolean;
  readonly isEmbeddedLaunch: boolean;
  readonly updateId: string | null;
}) {
  return {
    updateId: input.isDevelopment || !input.isEnabled ? null : nonEmpty(input.updateId),
    source: input.isDevelopment
      ? ("development" as const)
      : !input.isEnabled || input.isEmbeddedLaunch
        ? ("embedded" as const)
        : ("ota" as const),
  };
}

export function connectedServerVersion(input: {
  readonly enabled: boolean;
  readonly phase: SupervisorConnectionState["phase"];
  readonly serverVersion: string | null | undefined;
}) {
  const connected = input.enabled && input.phase === "connected";
  return { connected, version: connected ? nonEmpty(input.serverVersion) : null };
}
