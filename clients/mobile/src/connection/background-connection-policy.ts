import type { BackgroundConnectionState } from "../../modules/t3-tailcat";

export function connectionActivityStatus(
  appState: string | null | undefined,
  native: Pick<BackgroundConnectionState, "running" | "starting" | "appVisible">,
): "active" | "suspended" {
  // Native starting is a foreground-launched handoff bounded to four seconds.
  return appState === "active" ||
    appState === "inactive" ||
    native.appVisible ||
    native.running ||
    native.starting
    ? "active"
    : "suspended";
}
