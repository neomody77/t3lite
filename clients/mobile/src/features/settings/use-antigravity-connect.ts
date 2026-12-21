import type { ProviderAuthState } from "@t3tools/contracts";
import { useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from "react";

type Attempt = {
  readonly snapshot: ProviderAuthState;
  readonly interaction?: Extract<ProviderAuthState["interaction"], { type: "credentials" }>;
  readonly stage: "sending" | "verifying" | "settled" | "rejected" | "timeout";
};

function reconcile(attempt: Attempt | null, state: ProviderAuthState | null): Attempt | null {
  if (!state) return attempt;
  if (state.phase === "verifying" && state.flowId && attempt?.snapshot.flowId !== state.flowId) {
    return { snapshot: state, stage: "verifying" };
  }
  if (!attempt) return null;
  if (state.phase === "idle")
    return attempt.stage === "sending" || attempt.stage === "verifying" ? attempt : null;
  if (state.flowId !== attempt.snapshot.flowId) return null;
  if (state.phase === attempt.snapshot.phase && state.phase !== "waiting") return attempt;
  if (state.phase === "failed" || state.phase === "cancelled" || state.phase === "succeeded") {
    return { ...attempt, snapshot: state, stage: "settled" };
  }
  // A subscription may replay waiting after the RPC has already acknowledged the code.
  if (attempt.stage === "settled") return attempt;
  if (state.phase === "verifying") {
    return {
      ...attempt,
      snapshot: state,
      stage: attempt.stage === "timeout" ? "timeout" : "verifying",
    };
  }
  if (attempt.interaction && state.interaction && state.interaction.id !== attempt.interaction.id)
    return null;
  return attempt;
}

export function useAntigravityConnect(
  state: ProviderAuthState | null,
  refreshProviders: () => Promise<unknown>,
  refreshAuth: () => void,
) {
  const [attempt, setAttempt] = useState<Attempt | null>(null);
  const request = useRef<AbortController | null>(null);
  const current = reconcile(attempt, state);
  const stage = current?.stage;
  const snapshot = current?.snapshot;
  const flowId = snapshot?.flowId;
  const expiresAt = snapshot?.expiresAt;
  const refresh = useEffectEvent(refreshProviders);
  const resubscribe = useEffectEvent(refreshAuth);

  // Remember advances from the subscription even if the next render has no query data.
  if (current !== attempt) setAttempt(current);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- release the outstanding respond RPC when the subscription overtakes it or the row unmounts
  useLayoutEffect(() => {
    function release() {
      request.current?.abort();
      request.current = null;
    }
    if (stage !== "sending") release();
    else return release;
  }, [stage]);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- bound the RPC and subscription wait and reconnect the stream on timeout
  useEffect(() => {
    if (stage !== "sending" && stage !== "verifying") return;
    // Give the server's 60s verification deadline time to reach the subscription.
    const limit = stage === "sending" ? 30_000 : 70_000;
    const remaining = stage === "sending" && expiresAt ? Date.parse(expiresAt) - Date.now() : limit;
    const timer = setTimeout(
      () => {
        setAttempt((previous) =>
          previous?.stage === stage && previous.snapshot.flowId === flowId
            ? { ...previous, stage: "timeout" }
            : previous,
        );
        resubscribe();
      },
      Math.max(0, Math.min(remaining, limit)),
    );
    return () => clearTimeout(timer);
  }, [flowId, stage, expiresAt]);

  const succeeded = snapshot?.phase === "succeeded";
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- rescan this provider's account after the auth stream confirms a new sign-in
  useEffect(() => {
    if (succeeded && flowId) void refresh().catch(() => {});
  }, [succeeded, flowId]);

  function submit(send: (signal: AbortSignal) => Promise<ProviderAuthState | null>) {
    if (
      request.current ||
      !state?.flowId ||
      state.phase !== "waiting" ||
      state.interaction?.type !== "credentials" ||
      (stage && stage !== "rejected" && stage !== "timeout")
    )
      return;
    const controller = new AbortController();
    request.current = controller;
    setAttempt({ snapshot: state, interaction: state.interaction, stage: "sending" });
    void send(controller.signal)
      .catch(() => null)
      .then((result) => {
        if (controller.signal.aborted) return;
        setAttempt((previous) => {
          if (
            !previous ||
            previous.stage !== "sending" ||
            previous.snapshot.flowId !== state.flowId
          )
            return previous;
          if (!result || result.flowId !== state.flowId) return { ...previous, stage: "rejected" };
          return reconcile({ ...previous, stage: "verifying" }, result);
        });
      });
  }

  const connecting = stage === "sending" || stage === "verifying";
  return {
    submit,
    connecting,
    pendingInteraction: connecting ? current?.interaction : undefined,
    succeeded,
    stage,
    state: snapshot ?? state,
    recheck: () => {
      if (stage === "timeout" && snapshot?.phase === "verifying" && current) {
        setAttempt({ ...current, stage: "verifying" });
      }
      refreshAuth();
    },
    cancelled: (result: ProviderAuthState) =>
      setAttempt((previous) =>
        previous?.snapshot.flowId === result.flowId ? reconcile(previous, result) : previous,
      ),
  };
}
