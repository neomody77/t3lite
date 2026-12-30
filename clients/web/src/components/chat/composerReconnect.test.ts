import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import {
  canWaitForComposerReconnect,
  canWaitForNewMessage,
  waitForComposerReconnect,
} from "./composerReconnect";

function setup() {
  vi.useFakeTimers();
  const entry = { enabled: true };
  const connection: { phase: "reconnecting" | "connected" | "offline" } = { phase: "reconnecting" };
  const state = { unchanged: true, committed: false };
  const unsubscribe = vi.fn();
  const wait = waitForComposerReconnect({
    read: () => ({ entry, connection }),
    unchanged: () => state.unchanged,
    committedConnected: () => state.committed,
    subscribe: () => unsubscribe,
  });
  const send = vi.fn();
  const done = wait.result.then((result) => {
    if (result === "ready" && wait.ready()) send();
    return result;
  });
  return { entry, connection, state, wait, unsubscribe, send, done };
}

afterEach(() => vi.useRealTimers());

describe("composer reconnect before dispatch", () => {
  it("only waits for enabled reconnects without a pending approval", () => {
    const entry = { enabled: true };
    const connection = { phase: "reconnecting" } as const;
    expect(canWaitForComposerReconnect({ entry, connection })).toBe(true);
    expect(canWaitForComposerReconnect({ entry: { enabled: false }, connection })).toBe(false);
    expect(
      canWaitForComposerReconnect({ entry, connection: { ...connection, awaitingApproval: true } }),
    ).toBe(false);
    for (const phase of [
      "offline",
      "available",
      "error",
      "unsupported",
      "connecting",
      "connected",
    ] as const) {
      expect(canWaitForComposerReconnect({ entry, connection: { phase } })).toBe(false);
    }
  });

  it("dispatches once after both the runtime and composer reconnect", async () => {
    const { connection, state, wait, send, done, unsubscribe } = setup();
    connection.phase = "connected";
    wait.check();
    await vi.advanceTimersByTimeAsync(10);
    expect(send).not.toHaveBeenCalled();
    state.committed = true;
    wait.check();
    wait.check();
    expect(await done).toBe("ready");
    expect(send).toHaveBeenCalledTimes(1);
    expect(unsubscribe).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);
  });

  it.each(["offline", "disabled", "edited", "timeout"])(
    "does not send after %s",
    async (reason) => {
      const { connection, state, wait, entry, send, done } = setup();
      if (reason === "offline") connection.phase = "offline";
      if (reason === "disabled") entry.enabled = false;
      if (reason === "edited") state.unchanged = false;
      if (reason === "timeout") vi.advanceTimersByTime(3000);
      wait.check();
      connection.phase = "connected";
      entry.enabled = state.committed = state.unchanged = true;
      wait.check();
      expect(await done).toBe(reason === "edited" ? "cancelled" : "unavailable");
      expect(send).not.toHaveBeenCalled();
    },
  );

  it.each(["unmount", "thread or draft change", "deadline"])(
    "rechecks %s before handing off",
    async (reason) => {
      const { connection, state, wait, send, done } = setup();
      connection.phase = "connected";
      state.committed = true;
      wait.check();
      if (reason === "unmount") wait.cancel();
      if (reason === "thread or draft change") state.unchanged = false;
      if (reason === "deadline") vi.setSystemTime(Date.now() + 5000);
      await done;
      expect(send).not.toHaveBeenCalled();
    },
  );
});

it("excludes commands, ambiguous retries, questions, approvals and edits from reconnect waits", () => {
  const input = {
    prompt: "new",
    pendingSend: false,
    editing: false,
    pendingRequest: false,
    multipleModels: false,
    preparing: false,
  };
  expect(canWaitForNewMessage(input)).toBe(true);
  for (const change of [
    { prompt: "   " },
    { prompt: " /clear" },
    { pendingSend: true },
    { editing: true },
    { pendingRequest: true },
    { multipleModels: true },
    { preparing: true },
  ]) {
    expect(canWaitForNewMessage({ ...input, ...change })).toBe(false);
  }
});
