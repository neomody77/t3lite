import { recordDiagnosticEvent } from "../diagnostics.ts";
import {
  ConnectionBlockedReason,
  ConnectionTransientReason,
  type SupervisorConnectionState,
} from "./model.ts";

const phases = ["available", "offline", "connecting", "backoff", "connected", "blocked"] as const;
const failureReasons = [...ConnectionBlockedReason.literals, ...ConnectionTransientReason.literals];

export interface SendConnection {
  readonly phase: SupervisorConnectionState["phase"];
  readonly generation: number;
  readonly attempt: number;
  readonly since: number;
  readonly disconnectedAt?: number;
  readonly failure?: (typeof failureReasons)[number];
}

// Sample the supervisor at send milestones instead of filling the log during a long outage.
const connections = new Map<string, SendConnection>();
export const currentSendConnection = (environmentId: string) => connections.get(environmentId);

export function trackSendConnection(environmentId: string) {
  let previous: SendConnection | undefined;
  return {
    update(state: SupervisorConnectionState, now: number) {
      const { phase, generation, attempt } = state;
      const lost = previous?.phase === "connected" && phase !== "connected";
      const disconnectedAt = lost ? now : previous?.disconnectedAt;
      const failure = state.lastFailure?.reason ?? (lost ? undefined : previous?.failure);
      const changed =
        previous?.phase !== phase ||
        previous?.generation !== generation ||
        previous?.failure !== failure;
      previous = {
        phase,
        generation,
        attempt,
        since:
          previous?.phase === phase && previous.generation === generation ? previous.since : now,
        ...(disconnectedAt === undefined ? {} : { disconnectedAt }),
        ...(failure === undefined ? {} : { failure }),
      };
      connections.set(environmentId, previous);
      if (changed && phase !== "connected") {
        const detail = failure ? `phase:${phase}:${failure}` : `phase:${phase}`;
        const event = phase === "blocked" || phase === "backoff" ? "error" : "sync";
        recordDiagnosticEvent(environmentId, event, detail);
      }
    },
    dispose() {
      if (connections.get(environmentId) === previous) connections.delete(environmentId);
    },
  };
}

const count = (n: number) => Number.isSafeInteger(n) && n >= 0;

export function selectSendConnection(
  value: SendConnection | undefined,
): SendConnection | undefined {
  if (!value) return;
  const { phase, generation, attempt, since, disconnectedAt, failure } = value;
  if (!phases.includes(phase) || !count(generation) || !count(attempt) || !count(since)) return;
  return {
    phase,
    generation,
    attempt,
    since,
    ...(disconnectedAt !== undefined && count(disconnectedAt) ? { disconnectedAt } : {}),
    ...(failure && failureReasons.includes(failure) ? { failure } : {}),
  };
}
