import {
  clientDiagnostics,
  formatLocalDiagnostics,
} from "@t3tools/client-runtime/diagnostics";
import { useGT } from "gt-react-native";
import { useState, useSyncExternalStore } from "react";
import { View } from "react-native";

import { AppText as Text } from "../../components/ui/AppText";
import * as Dialog from "../../components/ui/Dialog";
import { ListActionRow } from "../../components/ui/ListActionRow";
import { tryCopyTextWithHaptic } from "../../lib/copyTextWithHaptic";
import { useEnvironments } from "../../state/environments";
import { SettingsSection } from "../settings/components/SettingsSection";
import { SettingsSwitchRow } from "../settings/components/SettingsSwitchRow";
import { useSettingsEnvironmentFilter } from "../settings/settings-environment-filter";

type Snapshot = ReturnType<typeof clientDiagnostics.snapshot>;

export function ClientDiagnosticsSection() {
  const gt = useGT();
  const { environments } = useEnvironments();
  const { selectedIds, diagnosticTarget, selectDiagnosticTarget } =
    useSettingsEnvironmentFilter();
  // Include disconnected environments so users can inspect/copy the local rolling log while reconnecting.
  const targets = environments.filter(
    (entry) => selectedIds === null || selectedIds.has(entry.environmentId),
  );
  const target =
    targets.find((entry) => entry.environmentId === diagnosticTarget) ??
    (diagnosticTarget === null && targets.length === 1 ? targets[0] : undefined);
  const id = target?.environmentId ?? "";
  const state = useSyncExternalStore(clientDiagnostics.subscribe, () =>
    clientDiagnostics.snapshot(id),
  );
  const server = target ? `${target.label} (${id})` : "";
  const count = state.entries?.length ?? state.events.length;
  return (
    <View className="gap-3">
      <SettingsSection
        title={gt("Client diagnostics")}
        footer={gt(
          "Always records allowlisted events locally, including disconnects and send errors. No message content is included. Nothing is sent until you upload or allow a pull.",
        )}
      >
        {!target || targets.length > 1
          ? targets.map((entry) => (
              <ListActionRow
                key={entry.environmentId}
                label={entry.label}
                description={entry.environmentId}
                disabled={entry === target}
                onPress={() => selectDiagnosticTarget(entry.environmentId)}
              />
            ))
          : null}
        <ListActionRow
          label={gt("Always recording locally")}
          description={
            target
              ? `${server} · ${state.available ? gt("Connected") : gt("Disconnected")} · ${count}`
              : targets.length
                ? gt("Choose one server")
                : gt("No server selected")
          }
          disabled
          onPress={() => {}}
        />
      </SettingsSection>
      <ReportControls
        key={`${id}:${state.available}:${state.expiresAt}`}
        id={id}
        server={server}
        state={state}
      />
      {state.result !== "idle" ? (
        <Text
          accessibilityLiveRegion="polite"
          className="px-2 text-sm leading-normal text-foreground-muted"
        >
          {state.result === "uploaded"
            ? gt("Report uploaded")
            : state.result === "pulled"
              ? gt("Server retrieved the report")
              : state.result === "expired"
                ? gt("Pull access expired")
                : gt("Report transfer failed")}
          {state.code ? ` · ${state.code}` : null}
        </Text>
      ) : null}
    </View>
  );
}

function ReportControls({ id, server, state }: { id: string; server: string; state: Snapshot }) {
  const gt = useGT();
  const [preview, setPreview] = useState<Snapshot | null>(null);
  const [confirmPull, setConfirmPull] = useState(false);
  const [copyStatus, setCopyStatus] = useState<"idle" | "copied" | "failed">("idle");
  const entries = state.entries ?? [];
  const hasLocal = entries.length > 0 || state.events.length > 0;
  const uploadDisabled = !id || !state.available || !state.events.length || state.sending;
  const pullDisabled = !id || !state.available || (!state.remote && state.sending);
  const copyLocal = async () => {
    const text =
      entries.length > 0
        ? formatLocalDiagnostics(entries)
        : state.events.map(({ atMs, event, route }) => `+${atMs} ms · ${event} · ${route}`).join("\n");
    if (!text) return;
    const ok = await tryCopyTextWithHaptic(text, { target: "client diagnostics" });
    setCopyStatus(ok ? "copied" : "failed");
  };
  const confirmClear = () =>
    Dialog.alert(gt("Clear local diagnostics log?"), undefined, [
      { text: gt("Cancel"), style: "cancel" },
      {
        text: gt("Clear"),
        style: "destructive",
        onPress: () => {
          setPreview(null);
          setCopyStatus("idle");
          clientDiagnostics.clear(id);
        },
      },
    ]);
  const previewText = preview
    ? (preview.entries?.length ?? 0) > 0
      ? formatLocalDiagnostics(preview.entries)
      : preview.events
          .map(({ atMs, event, route }) => `+${atMs} ms · ${event} · ${route}`)
          .join("\n")
    : "";
  return (
    <>
      <SettingsSection>
        <ListActionRow
          label={gt("Preview report")}
          disabled={!id || !hasLocal || state.sending}
          loading={state.sending}
          onPress={() => {
            setConfirmPull(false);
            setPreview(state);
          }}
        />
        <ListActionRow
          label={
            copyStatus === "copied"
              ? gt("Copied")
              : copyStatus === "failed"
                ? gt("Copy failed")
                : gt("Copy local log")
          }
          disabled={!id || !hasLocal}
          onPress={() => void copyLocal()}
        />
        <ListActionRow
          icon="trash"
          tone="danger"
          label={gt("Clear local log")}
          disabled={!id || !hasLocal || state.sending}
          onPress={confirmClear}
        />
        <SettingsSwitchRow
          label={gt("Allow one server pull")}
          subtitle={gt(
            "Off by default. Expires after 15 minutes or on disconnect. Turn off to revoke immediately.",
          )}
          value={state.remote}
          disabled={pullDisabled}
          onValueChange={(enabled) => {
            if (!enabled) clientDiagnostics.revoke(id);
            else {
              setPreview(null);
              setConfirmPull(true);
            }
          }}
        />
      </SettingsSection>
      {confirmPull && !state.remote && !pullDisabled ? (
        <SettingsSection
          title={gt(
            "Allow this server to retrieve the recent report once, including new events up to retrieval?",
          )}
        >
          <ListActionRow
            label={gt("Allow once")}
            description={server}
            disabled={state.sending}
            onPress={() => {
              setConfirmPull(false);
              clientDiagnostics.allowOnce(id);
            }}
          />
          <ListActionRow label={gt("Cancel")} onPress={() => setConfirmPull(false)} />
        </SettingsSection>
      ) : null}
      {preview ? (
        <>
          <Text selectable className="px-2 text-sm leading-normal text-foreground">
            {previewText}
          </Text>
          <SettingsSection>
            <ListActionRow
              label={gt("Upload this report once")}
              description={server}
              disabled={uploadDisabled || state.remote || !state.available}
              onPress={() => {
                setPreview(null);
                clientDiagnostics.upload(id, preview);
              }}
            />
            <ListActionRow label={gt("Cancel")} onPress={() => setPreview(null)} />
          </SettingsSection>
        </>
      ) : null}
    </>
  );
}
