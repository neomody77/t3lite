import { RegistryContext } from "@effect/atom-react";
import { sessionDeniesScope } from "@t3tools/client-runtime/state/session";
import {
  AuthAccessWriteScope,
  AuthFilesystemWriteScope,
  AuthOrchestrationOperateScope,
  type EnvironmentId,
  sessionGrantsScope,
} from "@t3tools/contracts";
import { useContext, useEffect } from "react";

import { readPrimaryEnvironmentTarget } from "../environments/primary/target";
import { startAssetSession } from "../rtc/session";
import { usePrimaryEnvironmentId } from "../state/environments";
import { environmentSession } from "../state/session";

export function PrimaryAssetSession() {
  const environmentId = usePrimaryEnvironmentId();
  if (!environmentId) return null;
  const primary = readPrimaryEnvironmentTarget();
  if (!primary || primary.source === "desktop-managed") return null;
  const { httpBaseUrl, wsBaseUrl } = primary.target;
  const wsOrigin = window.location.origin.replace(/^http/, "ws");
  if (
    new URL(httpBaseUrl).origin !== window.location.origin ||
    new URL(wsBaseUrl).origin !== wsOrigin
  )
    return null;
  return <AuthorizedAssetSession key={environmentId} environmentId={environmentId} />;
}

function AuthorizedAssetSession({ environmentId }: { environmentId: EnvironmentId }) {
  const registry = useContext(RegistryContext);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- Bind the external RTC session to the authenticated primary environment's lifetime.
  useEffect(() => {
    let stop: (() => void) | undefined;
    const unsubscribe = registry.subscribe(
      environmentSession.sessionStateAtom(environmentId),
      (session) => {
        // Preserve in-flight transfers while the socket reconnects or a lookup retries.
        if (session._tag !== "Success" && !sessionDeniesScope(session, AuthAccessWriteScope))
          return;
        if (
          session._tag === "Success" &&
          session.value.sessionMethod === "browser-session-cookie" &&
          sessionGrantsScope(session.value, AuthAccessWriteScope) &&
          sessionGrantsScope(session.value, AuthOrchestrationOperateScope) &&
          sessionGrantsScope(session.value, AuthFilesystemWriteScope)
        ) {
          stop ??= startAssetSession(environmentId);
        } else {
          stop?.();
          stop = undefined;
        }
      },
      { immediate: true },
    );
    return () => {
      unsubscribe();
      stop?.();
    };
  }, [environmentId, registry]);
  return null;
}
