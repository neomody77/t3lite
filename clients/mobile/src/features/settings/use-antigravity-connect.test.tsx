import type { ProviderAuthState } from "@t3tools/contracts";
import { act, useImperativeHandle } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { useAntigravityConnect } from "./use-antigravity-connect";

function snapshot(phase: ProviderAuthState["phase"], flowId = "a"): ProviderAuthState {
  return {
    instanceId: "antigravity",
    phase,
    flowId,
    interaction: phase === "waiting" ? { type: "credentials", id: flowId, fields: [] } : null,
    expiresAt: null,
    message: null,
    authorizationUrl: null,
  } as ProviderAuthState;
}

describe("Antigravity code submission", () => {
  let root: Root;
  let connect: ReturnType<typeof useAntigravityConnect>;
  const refresh = vi.fn(async () => {});
  const resubscribe = vi.fn();
  function Row({ state }: { state: ProviderAuthState | null }) {
    const result = useAntigravityConnect(state, refresh, resubscribe);
    useImperativeHandle(
      (value: typeof result | null) => {
        if (value) connect = value;
      },
      () => result,
    );
    return null;
  }
  function render(state: ProviderAuthState | null) {
    act(() => root.render(<Row state={state} />));
  }
  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    vi.useFakeTimers();
    root = createRoot(document.createElement("div"));
    render(snapshot("waiting"));
  });
  afterEach(() => {
    act(() => root.unmount());
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.clearAllMocks();
  });

  it("locks immediately, ignores stale waiting and refreshes once on success", async () => {
    const rpc = Promise.withResolvers<ProviderAuthState>();
    const send = vi.fn(() => rpc.promise);
    act(() => {
      connect.submit(send);
      connect.submit(send);
    });
    expect(send).toHaveBeenCalledTimes(1);
    expect(connect.connecting).toBe(true);
    await act(async () => rpc.resolve(snapshot("verifying")));
    for (const state of [null, snapshot("idle"), snapshot("waiting"), snapshot("verifying")]) {
      render(state);
      act(() => connect.submit(send));
      expect(connect.connecting).toBe(true);
      expect(connect.state?.phase).toBe("verifying");
    }
    expect(send).toHaveBeenCalledTimes(1);
    render(snapshot("succeeded"));
    render(snapshot("waiting"));
    expect(connect.succeeded).toBe(true);
    expect(connect.connecting).toBe(false);
    expect(refresh).toHaveBeenCalledTimes(1);
    render(snapshot("idle"));
    expect(connect.succeeded).toBe(false);
  });

  it("does not let a late rejection overwrite verification or another flow", async () => {
    const rpc = Promise.withResolvers<ProviderAuthState>();
    act(() => connect.submit(() => rpc.promise));
    render(snapshot("verifying"));
    render(snapshot("waiting"));
    expect(connect.stage).toBe("verifying");
    render(snapshot("waiting", "b"));
    await act(async () => rpc.reject(new Error("offline")));
    expect(connect.stage).toBeUndefined();
    expect(connect.state?.flowId).toBe("b");
  });

  it("allows a fresh attempt after a network rejection and clears errors on failure", async () => {
    await act(async () => connect.submit(() => Promise.reject(new Error("offline"))));
    expect(connect.stage).toBe("rejected");
    await act(async () => connect.submit(async () => snapshot("verifying")));
    expect(connect.connecting).toBe(true);
    render(snapshot("failed"));
    expect(connect.stage).toBe("settled");
    expect(connect.state?.phase).toBe("failed");
    expect(refresh).not.toHaveBeenCalled();
  });

  it("restores verification without a draft, keeps Cancel's flow, and rechecks without resending", () => {
    render(snapshot("verifying"));
    render(null);
    render(snapshot("waiting"));
    expect(connect.connecting).toBe(true);
    expect(connect.state?.flowId).toBe("a");
    expect(connect.pendingInteraction).toBeUndefined();
    act(() => vi.advanceTimersByTime(69_999));
    expect(connect.connecting).toBe(true);
    act(() => vi.advanceTimersByTime(1));
    expect(connect.stage).toBe("timeout");
    act(() => connect.recheck());
    expect(connect.connecting).toBe(true);
    expect(resubscribe).toHaveBeenCalledTimes(2);
    render(snapshot("succeeded"));
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("does not adopt another client's verification", () => {
    render({ ...snapshot("verifying"), flowId: null });
    expect(connect.connecting).toBe(false);
  });

  it("releases a stalled request and ignores a late response after cancellation", async () => {
    const rpc = Promise.withResolvers<ProviderAuthState>();
    act(() => connect.submit(() => rpc.promise));
    act(() => vi.advanceTimersByTime(30_000));
    expect(connect.stage).toBe("timeout");
    expect(resubscribe).toHaveBeenCalledTimes(1);
    act(() => connect.cancelled(snapshot("cancelled")));
    await act(async () => rpc.resolve(snapshot("verifying")));
    expect(connect.state?.phase).toBe("cancelled");
    expect(connect.connecting).toBe(false);
  });
});
