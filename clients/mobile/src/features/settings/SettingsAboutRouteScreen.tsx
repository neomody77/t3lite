import { useAtomValue } from "@effect/atom-react";
import { type ConnectionCatalogEntry } from "@t3tools/client-runtime/connection";
import type { EnvironmentId } from "@t3tools/contracts";
import { AsyncResult } from "effect/reactivity";
import * as Option from "effect/Option";
import { useGT } from "gt-react-native";
import * as Dialog from "../../components/ui/Dialog";
import { ScreenScrollView as ScrollView } from "../../components/ui/ScreenScrollView";
import * as Application from "expo-application";
import Constants, { ExecutionEnvironment } from "expo-constants";
import * as Updates from "expo-updates";
import { settlePromise } from "@t3tools/client-runtime/state/runtime";
import { useRef, useState } from "react";
import { View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { AppText as Text } from "../../components/ui/AppText";
import { ListRowLayout } from "../../components/ui/ListRowLayout";
import { environmentCatalog } from "../../connection/catalog";
import { useDeadlinePassed } from "../../lib/clock";
import { environmentSession } from "../../state/session";
import {
  connectedServerVersion,
  installedAppVersion,
  runningFrontendVersion,
} from "./about-versions";
import {
  type AppUpdateCheckState,
  getAppUpdateAvailability,
  runAppUpdateCheck,
} from "../updates/app-updates";
import { SettingsRow } from "./components/SettingsRow";
import { SettingsSection } from "./components/SettingsSection";
import { SettingsScreen } from "./components/SettingsScreen";

export function SettingsAboutRouteScreen() {
  const gt = useGT();
  const insets = useSafeAreaInsets();

  return (
    <SettingsScreen title={gt("About")}>
      <ScrollView
        contentInsetAdjustmentBehavior="automatic"
        showsVerticalScrollIndicator={false}
        className="flex-1"
        contentContainerClassName="gap-6 px-5 pt-4"
        contentContainerStyle={{ paddingTop: 16, paddingBottom: Math.max(insets.bottom, 18) + 18 }}
      >
        <ClientVersionsSection />
        <ServerVersionsSection />
        <AppSettingsSection />
      </ScrollView>
    </SettingsScreen>
  );
}

function ClientVersionsSection() {
  const gt = useGT();
  const [checkState, setCheckState] = useState<{
    readonly state: AppUpdateCheckState;
    // "Up to date" is a confirmation that fades back to idle.
    readonly settledUntil: number | null;
  }>({ state: "idle", settledUntil: null });
  const confirmationExpired = useDeadlinePassed(checkState.settledUntil);
  const updateState =
    checkState.state === "current" && confirmationExpired ? "idle" : checkState.state;
  const updateInFlight = useRef(false);
  const version = installedAppVersion({
    nativeVersion: Application.nativeApplicationVersion,
    nativeBuild: Application.nativeBuildVersion,
  });
  const frontend = runningFrontendVersion({
    isDevelopment:
      (typeof __DEV__ !== "undefined" && __DEV__) ||
      Constants.executionEnvironment === ExecutionEnvironment.StoreClient,
    isEnabled: Updates.isEnabled,
    isEmbeddedLaunch: Updates.isEmbeddedLaunch,
    updateId: Updates.updateId,
  });
  const frontendSource =
    frontend.source === "development"
      ? gt("Development bundle")
      : frontend.source === "embedded"
        ? gt("Built into the app")
        : gt("Downloaded update (OTA)");
  const updateAvailability = getAppUpdateAvailability();
  const updateCheckAvailable = updateAvailability === "available";
  const busy =
    updateState === "checking" || updateState === "downloading" || updateState === "restarting";

  async function checkForUpdate() {
    // disabled updates next render; the ref blocks same-frame double taps.
    if (updateInFlight.current) return;
    updateInFlight.current = true;
    // Failures arrive through onFailure; the settled result only matters for unlocking.
    await settlePromise(() =>
      runAppUpdateCheck({
        applyMode: updateState === "ready" ? "immediate" : "download",
        onFailure: (message) => Dialog.error(gt("Update failed"), message),
        onStateChange: (state) =>
          setCheckState({
            state,
            settledUntil: state === "current" ? Date.now() + 3000 : null,
          }),
      }),
    );
    updateInFlight.current = false;
  }

  const unavailableLabel =
    updateAvailability === "development"
      ? gt("Updates require an installed release build.")
      : gt("Self-hosted updates are not enabled in this app build.");

  const statusLabel =
    updateState === "checking"
      ? gt("Checking…")
      : updateState === "downloading"
        ? gt("Downloading…")
        : updateState === "ready"
          ? gt("Update ready")
          : updateState === "restarting"
            ? gt("Restarting…")
            : updateState === "current"
              ? gt("Up to date")
              : null;

  return (
    <SettingsSection title={gt("Client / frontend")}>
      <AboutVersionRow label={gt("Installed app")} value={version ?? gt("Version unknown")} />
      <AboutVersionRow
        label={gt("Frontend code ID")}
        value={frontend.updateId ?? gt("Code ID unavailable")}
        description={frontendSource}
      />
      <SettingsRow
        icon="arrow.down.circle"
        label={updateState === "ready" ? gt("Restart to apply update") : gt("Check for updates")}
        value={updateCheckAvailable ? (statusLabel ?? gt("Self-hosted updates")) : unavailableLabel}
        valuePosition="below"
        disabled={!updateCheckAvailable || busy}
        onPress={() => void checkForUpdate()}
      />
    </SettingsSection>
  );
}

function AboutVersionRow(props: {
  readonly label: string;
  readonly value: string;
  readonly description?: string;
}) {
  return (
    <ListRowLayout
      icon="info.circle"
      label={props.label}
      meta={
        <View className="min-w-0 gap-1">
          <Text selectable textRole="footnote" className="shrink text-foreground-muted">
            {props.value}
          </Text>
          {props.description ? (
            <Text textRole="footnote" className="text-foreground-muted">
              {props.description}
            </Text>
          ) : null}
        </View>
      }
    />
  );
}

function ServerVersionsSection() {
  const gt = useGT();
  const catalog = useAtomValue(environmentCatalog.catalogValueAtom);
  return (
    <SettingsSection
      title={gt("Server / backend")}
      footer={gt("Versions reported by each connected environment.")}
    >
      {catalog.entries.size > 0 ? (
        [...catalog.entries].map(([environmentId, entry]) => (
          <ServerVersionRow key={environmentId} environmentId={environmentId} entry={entry} />
        ))
      ) : (
        <ListRowLayout label={catalog.isReady ? gt("No environments connected") : gt("Loading…")} />
      )}
    </SettingsSection>
  );
}

function ServerVersionRow(props: {
  readonly environmentId: EnvironmentId;
  readonly entry: ConnectionCatalogEntry;
}) {
  const gt = useGT();
  // Observe the existing supervisor; config/session queries would start network requests.
  const state = useAtomValue(environmentCatalog.stateAtom(props.environmentId));
  const prepared = useAtomValue(
    environmentSession.preparedConnectionValueAtom(props.environmentId),
  );
  const server = connectedServerVersion({
    enabled: props.entry.enabled,
    phase: AsyncResult.getOrElse(state, () => null)?.phase ?? "available",
    serverVersion: Option.getOrNull(prepared)?.descriptor?.serverVersion,
  });
  return (
    <AboutVersionRow
      label={props.entry.target.label}
      value={server.version ?? gt("Version unknown")}
      description={
        server.connected ? gt("Connected", { $context: "connection status" }) : gt("Not connected")
      }
    />
  );
}

function AppSettingsSection() {
  const gt = useGT();
  return (
    <SettingsSection title={gt("App", { $context: "settings section about this mobile app" })}>
      <SettingsRow
        icon="internaldrive"
        label={gt("Client Storage")}
        target="SettingsClientStorage"
      />
      <SettingsRow icon="stethoscope" label={gt("Diagnostics")} target="SettingsDiagnostics" />
      <SettingsRow
        icon="doc.on.doc"
        label={gt("Open source licenses")}
        target="SettingsOpenSourceLicenses"
      />
    </SettingsSection>
  );
}
