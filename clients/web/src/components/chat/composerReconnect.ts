import type { EnvironmentConnectionPresentation } from "@t3tools/client-runtime/connection";

type Connection =
  | {
      entry: { enabled: boolean };
      connection: Pick<EnvironmentConnectionPresentation, "phase" | "awaitingApproval">;
    }
  | null
  | undefined;

export function canWaitForComposerReconnect(environment: Connection) {
  return (
    environment?.entry.enabled === true &&
    environment.connection.phase === "reconnecting" &&
    !environment.connection.awaitingApproval
  );
}

export function canWaitForNewMessage(input: {
  prompt: string;
  pendingSend: boolean;
  editing: boolean;
  pendingRequest: boolean;
  multipleModels: boolean;
  preparing: boolean;
}) {
  return (
    !input.pendingSend &&
    !input.editing &&
    !input.pendingRequest &&
    !input.multipleModels &&
    !input.preparing &&
    input.prompt.trim().length > 0 &&
    !input.prompt.trimStart().startsWith("/")
  );
}

const WAIT_MS = 3000;

// The runtime may connect before React commits the composer with the new permissions and state.
export function waitForComposerReconnect(input: {
  read: () => Connection;
  unchanged: () => boolean;
  committedConnected: () => boolean;
  subscribe: (check: () => void) => () => void;
}) {
  const deadline = Date.now() + WAIT_MS;
  const { promise, resolve } = Promise.withResolvers<"ready" | "cancelled" | "unavailable">();
  let cancelled = false;
  const cancel = () => {
    cancelled = true;
    resolve("cancelled");
  };
  const ready = () => {
    const environment = input.read();
    return (
      !cancelled &&
      Date.now() < deadline &&
      environment?.entry.enabled &&
      environment.connection.phase === "connected" &&
      input.committedConnected() &&
      input.unchanged()
    );
  };
  const check = () => {
    if (!input.unchanged()) return cancel();
    const environment = input.read();
    if (Date.now() >= deadline || !environment?.entry.enabled) return resolve("unavailable");
    if (environment.connection.phase === "connected") {
      if (input.committedConnected()) resolve("ready");
    } else if (!canWaitForComposerReconnect(environment)) resolve("unavailable");
  };
  const timer = setTimeout(() => resolve("unavailable"), WAIT_MS);
  const unsubscribe = input.subscribe(check);
  check();
  return {
    check,
    cancel,
    ready,
    result: promise.finally(() => {
      clearTimeout(timer);
      unsubscribe();
    }),
  };
}
