import { useState, useSyncExternalStore } from "react";
import { useGT } from "gt-react-native";
import {
  getBackgroundConnectionState,
  setBackgroundConnectionsEnabled,
  subscribeBackgroundConnections,
  supportsBackgroundConnections,
} from "../../../connection/background-connection";
import { ErrorText } from "../../../components/ui/ErrorText";
import { SettingsSection } from "./SettingsSection";
import { SettingsSwitchRow } from "./SettingsSwitchRow";

export function BackgroundConnectionSection() {
  const gt = useGT();
  const state = useSyncExternalStore(
    subscribeBackgroundConnections,
    getBackgroundConnectionState,
    getBackgroundConnectionState,
  );
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const change = async (enabled: boolean) => {
    setPending(true);
    setError(null);
    try {
      await setBackgroundConnectionsEnabled(enabled);
    } catch (cause) {
      setError(
        cause instanceof Error ? cause.message : gt("Could not change background connections."),
      );
    } finally {
      setPending(false);
    }
  };
  const nativeError =
    state.errorCode === "notifications_not_allowed"
      ? gt(
          "Allow notifications to keep connections in the background. You can enable them in Android settings.",
        )
      : state.errorCode
        ? gt("Background connections stopped. Keep the app open and enable them again. ({code})", {
            code: state.errorCode,
          })
        : null;
  const errorMessage = error ?? nativeError;
  return (
    <SettingsSection
      title={gt("Background connections")}
      footer={gt(
        "When enabled, a service and its notification stay ready even while this app is open. The same connections continue in the background. Turning this off pauses connections only while the app is in the background. This may use more battery; Android can still stop the app.",
      )}
    >
      <SettingsSwitchRow
        label={gt("Keep connections in the background")}
        subtitle={
          !supportsBackgroundConnections
            ? gt("Install a newer Android app build to enable background connections")
            : state.running
              ? gt("Ready to maintain the same connections in the background")
              : state.starting
                ? gt("Starting background connections")
                : gt("Off by default to save battery")
        }
        value={state.enabled}
        disabled={pending || !supportsBackgroundConnections}
        onValueChange={(enabled) => {
          void change(enabled);
        }}
      />
      {errorMessage ? (
        <ErrorText accessibilityRole="alert" className="px-4 pb-3 text-sm text-danger-foreground">
          {errorMessage}
        </ErrorText>
      ) : null}
    </SettingsSection>
  );
}
