import type { EnvironmentId } from "@t3tools/contracts";
import type { EnvironmentPresentation } from "../../state/environments";
import type { SettingsTarget } from "./settings-environment-filter";

// The account screen may show existing provider names while the app reconnects
// after browser sign-in. Never keep a separate copy of auth state or codes.
export function providerSettingsTargets(
  environments: readonly EnvironmentPresentation[],
  selected: ReadonlySet<EnvironmentId> | null,
) {
  return environments.filter((environment): environment is SettingsTarget => {
    const { entry, connection, serverConfig, environmentId } = environment;
    if (!entry.enabled || (selected !== null && !selected.has(environmentId))) return false;
    if (serverConfig === null || connection.awaitingApproval) return false;
    return (
      connection.phase === "connected" ||
      connection.phase === "connecting" ||
      connection.phase === "reconnecting" ||
      connection.phase === "offline"
    );
  });
}
