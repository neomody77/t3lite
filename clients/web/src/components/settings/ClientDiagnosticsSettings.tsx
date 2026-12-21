import { retainClientRecordingFor } from "../../clientDiagnosticsScope";
import { clientDiagnostics, formatLocalDiagnostics } from "@t3tools/client-runtime/diagnostics";
import { useGT } from "gt-react";
import { useLayoutEffect, useState, useSyncExternalStore } from "react";
import { Button } from "../ui/button";
import {
  Dialog,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogPopup,
  DialogTitle,
} from "../ui/dialog";
import { Switch } from "../ui/switch";
import { useSettingsScope } from "./SettingsScopeContext";
import { SettingsSection } from "./settingsLayout";

type Snapshot = ReturnType<typeof clientDiagnostics.snapshot>;

function useDiagnosticsTarget() {
  const { scope, environment } = useSettingsScope();
  return scope.environmentIds.length === 1 && scope.environmentIds[0] === environment?.environmentId
    ? environment
    : null;
}

export function useDiagnosticsScopeChange() {
  const environmentId = useDiagnosticsTarget()?.environmentId ?? "";
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- Revoke any pending server pull grant on scope changes without clearing the local rolling log.
  useLayoutEffect(() => {
    retainClientRecordingFor(environmentId);
  }, [environmentId]);
}

function formatPreview(report: Snapshot) {
  if ((report.entries?.length ?? 0) > 0) return formatLocalDiagnostics(report.entries);
  return report.events.map(({ atMs, event, route }) => `+${atMs} ms  ${event}  ${route}`).join("\n");
}

function Preview({ report }: { report: Snapshot }) {
  const gt = useGT();
  const text = formatPreview(report);
  return (
    <pre
      tabIndex={0}
      aria-label={gt("Report preview")}
      className="max-h-48 overflow-auto rounded-md border bg-muted/40 p-3 font-mono text-xs leading-5 whitespace-pre-wrap wrap-anywhere"
    >
      {text || gt("No events recorded.")}
    </pre>
  );
}

export function ClientDiagnosticsSettings() {
  const target = useDiagnosticsTarget();
  const environmentId = target?.environmentId ?? "";
  return (
    <DiagnosticsControls
      key={environmentId}
      environmentId={environmentId}
      label={target?.label ?? ""}
    />
  );
}

function DiagnosticsControls({ environmentId, label }: { environmentId: string; label: string }) {
  const gt = useGT();
  const report = useSyncExternalStore(clientDiagnostics.subscribe, () =>
    clientDiagnostics.snapshot(environmentId),
  );
  const [confirmation, setConfirmation] = useState<Snapshot | "pull" | null>(null);
  const [copyStatus, setCopyStatus] = useState<"idle" | "copied" | "failed">("idle");
  const allowed = report.remote;
  const pull = confirmation === "pull";
  const entries = report.entries ?? [];
  const hasLocal = entries.length > 0 || report.events.length > 0;
  const server = gt("Server: {name} ({id})", { name: label, id: environmentId });
  const policy = gt(
    "Always records allowlisted events locally, including disconnects and send errors. No message content is included. Nothing is sent until you upload or allow a pull.",
  );
  const permission = gt(
    "This server can fetch the recent report once, including events recorded after confirmation. Access ends after at most 15 minutes or on disconnect. You can revoke it at any time.",
  );
  const status = {
    idle: "",
    uploaded: gt("Report uploaded."),
    pulled: gt("Server retrieved the report."),
    failed: gt("Report transfer failed."),
    expired: gt("Pull access expired."),
  }[report.result];
  const canUpload =
    !!environmentId && report.available && !allowed && !report.sending && report.events.length > 0;
  const canAllow = !!environmentId && report.available && !allowed && !report.sending;
  const canConfirm = pull ? canAllow : canUpload;
  if (confirmation && !canConfirm) setConfirmation(null);

  const copyLocal = async () => {
    const text = formatPreview(report);
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      setCopyStatus("copied");
    } catch {
      setCopyStatus("failed");
    }
  };

  return (
    <SettingsSection title={gt("Client diagnostics")}>
      <div className="space-y-3 px-3 py-3 text-sm sm:px-4">
        <p className="wrap-anywhere font-medium">
          {environmentId ? server : gt("Select one server to view client diagnostics.")}
        </p>
        <p className="text-muted-foreground">{policy}</p>
        <div className="flex flex-wrap gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={!environmentId || !hasLocal}
            onClick={() => void copyLocal()}
          >
            {copyStatus === "copied"
              ? gt("Copied")
              : copyStatus === "failed"
                ? gt("Copy failed")
                : gt("Copy local log")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!environmentId || !hasLocal || report.sending}
            onClick={() => {
              setConfirmation(null);
              setCopyStatus("idle");
              clientDiagnostics.clear(environmentId);
            }}
          >
            {gt("Clear local log")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!canUpload}
            onClick={() => setConfirmation(report)}
          >
            {gt("Review and upload…")}
          </Button>
        </div>
        {hasLocal && <Preview report={report} />}
        <div className="flex items-center justify-between gap-3">
          <span className="font-medium">{gt("Allow one server pull")}</span>
          <Switch
            aria-label={gt("Allow one server pull")}
            checked={allowed}
            disabled={!allowed && !canAllow}
            onCheckedChange={(checked) => {
              if (checked) setConfirmation("pull");
              else clientDiagnostics.revoke(environmentId);
            }}
          />
        </div>
        <p className="text-muted-foreground">{permission}</p>
        <div role="status" className="space-y-1 wrap-anywhere empty:hidden">
          {allowed && report.expiresAt > 0 && (
            <p>
              {gt("Pull access ends at {time}.", {
                time: new Date(report.expiresAt).toLocaleTimeString(),
              })}
            </p>
          )}
          {environmentId && !report.available
            ? gt("Disconnected — showing local rolling log.")
            : report.sending
              ? gt("Sending report…")
              : status}
          {report.code && (report.result === "uploaded" || report.result === "pulled") && (
            <p>{gt("Report code: {code}", { code: report.code })}</p>
          )}
        </div>
      </div>
      <Dialog
        open={confirmation !== null}
        onOpenChange={(open) => {
          if (!open) setConfirmation(null);
        }}
      >
        <DialogPopup>
          <DialogHeader>
            <DialogTitle>
              {pull ? gt("Allow one server pull?") : gt("Upload this report once?")}
            </DialogTitle>
            <DialogDescription className="wrap-anywhere">{server}</DialogDescription>
          </DialogHeader>
          <DialogPanel>
            <div className="space-y-3 text-sm">
              <p>{policy}</p>
              {pull && <p>{permission}</p>}
              {confirmation && <Preview report={confirmation === "pull" ? report : confirmation} />}
            </div>
          </DialogPanel>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirmation(null)}>
              {gt("Cancel")}
            </Button>
            <Button
              disabled={!canConfirm}
              onClick={() => {
                if (!confirmation || !canConfirm) return;
                setConfirmation(null);
                if (confirmation === "pull") clientDiagnostics.allowOnce(environmentId);
                else clientDiagnostics.upload(environmentId, confirmation);
              }}
            >
              {pull ? gt("Allow once") : gt("Upload once")}
            </Button>
          </DialogFooter>
        </DialogPopup>
      </Dialog>
    </SettingsSection>
  );
}
