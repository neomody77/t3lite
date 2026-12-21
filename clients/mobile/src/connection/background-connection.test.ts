import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { BackgroundConnectionState } from "../../modules/t3-tailcat";

const native = vi.hoisted(() => ({
  appState: { currentState: "active" },
  appListeners: new Set<() => void>(),
  listeners: new Set<(state: BackgroundConnectionState) => void>(),
  register: vi.fn(),
  get: vi.fn(),
  configure: vi.fn(),
  set: vi.fn(),
  permissions: vi.fn(),
  request: vi.fn(),
}));
vi.mock("react-native", () => ({
  AppState: {
    get currentState() {
      return native.appState.currentState;
    },
    addEventListener: (_: string, listener: () => void) => {
      native.appListeners.add(listener);
      return { remove: () => native.appListeners.delete(listener) };
    },
  },
  Platform: { OS: "android" },
  AppRegistry: { registerHeadlessTask: native.register },
}));
vi.mock("expo-notifications", () => ({
  getPermissionsAsync: native.permissions,
  requestPermissionsAsync: native.request,
}));
vi.mock("../../modules/t3-tailcat", () => ({
  default: {
    getBackgroundConnectionState: native.get,
    configureBackgroundConnection: native.configure,
    setBackgroundConnectionEnabled: native.set,
    addListener: (_: string, listener: (state: BackgroundConnectionState) => void) => {
      native.listeners.add(listener);
      return { remove: () => native.listeners.delete(listener) };
    },
  },
}));
vi.mock("gt-react-native", () => ({ msg: (text: string) => text }));
vi.mock("../i18n/messages", () => ({ m: (text: string) => text }));

const off: BackgroundConnectionState = {
  enabled: false,
  running: false,
  starting: false,
  appVisible: false,
  taskToken: null,
  errorCode: null,
};
let cleanup: (() => void) | undefined;
function emit(value: BackgroundConnectionState) {
  for (const listener of native.listeners) listener(value);
}
function appState(value: string) {
  native.appState.currentState = value;
  for (const listener of native.appListeners) listener();
}
async function setup(initial: BackgroundConnectionState = off) {
  native.get.mockResolvedValue(initial);
  const controller = await import("./background-connection");
  cleanup = controller.subscribeBackgroundConnections(() => undefined);
  await Promise.resolve();
  return controller;
}
beforeEach(() => {
  vi.resetModules();
  vi.clearAllMocks();
  native.listeners.clear();
  native.appListeners.clear();
  native.appState.currentState = "active";
  native.configure.mockResolvedValue(undefined);
  native.set.mockResolvedValue(off);
  native.permissions.mockResolvedValue({ granted: true, canAskAgain: false });
});
afterEach(() => {
  cleanup?.();
  cleanup = undefined;
});

describe("Android shared background connection lifecycle", () => {
  it("defaults off, suspends in the background and resumes without changing saved connection intent", async () => {
    const c = await setup();
    expect(c.getBackgroundConnectionState().enabled).toBe(false);
    expect(c.getConnectionActivityStatus()).toBe("active");
    appState("background");
    expect(c.getConnectionActivityStatus()).toBe("suspended");
    appState("active");
    expect(c.getConnectionActivityStatus()).toBe("active");
    expect(native.set).not.toHaveBeenCalled();
    expect(native.request).not.toHaveBeenCalled();
  });

  it("does not mistake a persisted preference for a running service", async () => {
    const c = await setup({ ...off, enabled: true });
    appState("background");
    expect(c.getConnectionActivityStatus()).toBe("suspended");
  });

  it("keeps the existing runtime active throughout a ready service handoff", async () => {
    const ready = { ...off, enabled: true, running: true, appVisible: true };
    const c = await setup(ready);
    const statuses: string[] = [];
    const unsubscribe = c.subscribeBackgroundConnections(() =>
      statuses.push(c.getConnectionActivityStatus()),
    );
    appState("background");
    emit({ ...ready, appVisible: false, taskToken: "owned-task" });
    appState("active");
    emit({ ...ready, taskToken: null });
    unsubscribe();
    expect(statuses.every((status) => status === "active")).toBe(true);
    expect(native.set).not.toHaveBeenCalled();
  });

  it("preserves foreground connections when the notification disables background support", async () => {
    const c = await setup({ ...off, enabled: true, running: true, appVisible: true });
    emit({ ...off, appVisible: true });
    expect(c.getBackgroundConnectionState().enabled).toBe(false);
    expect(c.getConnectionActivityStatus()).toBe("active");
    appState("background");
    emit(off);
    expect(c.getConnectionActivityStatus()).toBe("suspended");
  });

  it("bridges only a native bounded startup, then suspends on actual startup failure", async () => {
    const c = await setup({ ...off, enabled: true, starting: true });
    appState("background");
    expect(c.getConnectionActivityStatus()).toBe("active");
    emit({ ...off, errorCode: "service_start_timeout" });
    expect(c.getConnectionActivityStatus()).toBe("suspended");
    expect(c.getBackgroundConnectionState().enabled).toBe(false);
  });

  it("keeps a permission dialog's still-visible activity active", async () => {
    const c = await setup({ ...off, appVisible: true });
    appState("background");
    expect(c.getConnectionActivityStatus()).toBe("active");
    emit(off);
    expect(c.getConnectionActivityStatus()).toBe("suspended");
  });

  it("requires user notification approval before enabling and exposes a copyable error message", async () => {
    const c = await setup();
    native.permissions.mockResolvedValue({ granted: false, canAskAgain: true });
    native.request.mockResolvedValue({ granted: false, canAskAgain: true });
    await expect(c.setBackgroundConnectionsEnabled(true)).rejects.toThrow("Allow notifications");
    expect(native.request).toHaveBeenCalledTimes(1);
    expect(native.set).not.toHaveBeenCalled();
    expect(c.getBackgroundConnectionState().enabled).toBe(false);
  });

  it("can disable without permission and never replaces an event with an older setter reply", async () => {
    const c = await setup({ ...off, enabled: true, running: true });
    native.set.mockImplementation(async () => {
      emit(off);
      return { ...off, enabled: true, running: true };
    });
    await c.setBackgroundConnectionsEnabled(false);
    expect(native.set).toHaveBeenCalledWith(false);
    expect(native.permissions).not.toHaveBeenCalled();
    expect(c.getBackgroundConnectionState().enabled).toBe(false);
  });

  it("keeps an older initial read from undoing notification Stop", async () => {
    let resolve!: (value: BackgroundConnectionState) => void;
    native.get.mockImplementation(
      () =>
        new Promise<BackgroundConnectionState>((done) => {
          resolve = done;
        }),
    );
    const c = await import("./background-connection");
    cleanup = c.subscribeBackgroundConnections(() => undefined);
    emit(off);
    resolve({ ...off, enabled: true, running: true });
    await Promise.resolve();
    expect(c.getBackgroundConnectionState().running).toBe(false);
  });

  it("finishes only its own headless token after native cleanup, even when running is already false", async () => {
    await setup();
    native.get.mockResolvedValue({ ...off, enabled: true, running: true, taskToken: "task-a" });
    const provider = native.register.mock.calls[0]?.[1] as () => (data: {
      token: string;
    }) => Promise<void>;
    const run = provider();
    let finished = false;
    const task = run({ token: "task-a" }).then(() => {
      finished = true;
    });
    await Promise.resolve();
    emit({ ...off, taskToken: "task-a" });
    await Promise.resolve();
    expect(finished).toBe(false);
    emit({ ...off, taskToken: null });
    await task;
    expect(finished).toBe(true);
    expect(native.listeners.size).toBe(1);
  });
});
