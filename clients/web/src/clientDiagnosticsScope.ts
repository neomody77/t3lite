import { clientDiagnostics } from "@t3tools/client-runtime/diagnostics";

// Local diagnostic capture is always on per environment. Changing settings scope only
// revokes any pending server pull grant without erasing the local rolling trail.
let grantedEnvironmentId = "";

export function startClientRecording(environmentId: string) {
  retainClientRecordingFor(environmentId);
  grantedEnvironmentId = environmentId;
}

export function retainClientRecordingFor(environmentId: string) {
  if (grantedEnvironmentId && grantedEnvironmentId !== environmentId) {
    clientDiagnostics.revoke(grantedEnvironmentId);
    grantedEnvironmentId = "";
  }
  if (environmentId) grantedEnvironmentId = environmentId;
}

export function stopClientRecording(environmentId: string) {
  clientDiagnostics.revoke(environmentId);
  clientDiagnostics.clear(environmentId);
  if (grantedEnvironmentId === environmentId) grantedEnvironmentId = "";
}
