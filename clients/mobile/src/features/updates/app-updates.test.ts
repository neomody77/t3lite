import * as Updates from "expo-updates";
import { describe, expect, it, vi } from "vite-plus/test";
import {
  createAppUpdateDeferral,
  getAppUpdateAvailability,
  installAppUpdateChecks,
  runAppUpdateCheck,
  type AppUpdateCheckState,
  type AppUpdateClient,
  type AppUpdateEnvironment,
} from "./app-updates";

vi.mock("expo-updates", () => ({
  isEnabled: true,
  runtimeVersion: "a".repeat(40),
  checkForUpdateAsync: vi.fn(),
  fetchUpdateAsync: vi.fn(),
  reloadAsync: vi.fn(),
}));
vi.mock("expo-constants", () => ({
  default: {
    expoConfig: { updates: { url: "https://updates.example.test/updates/manifest" } },
    executionEnvironment: "standalone",
  },
  ExecutionEnvironment: { StoreClient: "storeClient" },
}));

const runtimeVersion = "a".repeat(40);
function setup(
  overrides: Partial<AppUpdateClient> = {},
  environmentOverrides: Partial<AppUpdateEnvironment> = {},
) {
  const client: AppUpdateClient = {
    isEnabled: true,
    updateUrl: "https://updates.example.test/t3lite-updates",
    runtimeVersion,
    isDevelopment: false,
    checkForUpdateAsync: vi.fn(async () => ({
      isAvailable: true,
      isRollBackToEmbedded: false,
      manifest: { runtimeVersion },
    })),
    fetchUpdateAsync: vi.fn(async () => ({
      isNew: true,
      isRollBackToEmbedded: false,
      manifest: { runtimeVersion },
    })),
    reloadAsync: vi.fn(async () => {}),
    ...overrides,
  };
  const environment: AppUpdateEnvironment = {
    confirmInstallNow: vi.fn(async () => true),
    flushPendingWrites: vi.fn(async () => {}),
    ...environmentOverrides,
  };
  const states: AppUpdateCheckState[] = [];
  const failures: string[] = [];
  const options = {
    client,
    environment,
    deferral: createAppUpdateDeferral(),
    onStateChange: (state: AppUpdateCheckState) => states.push(state),
    onFailure: (message: string) => failures.push(message),
  };
  return { client, environment, states, failures, options };
}

describe("self-hosted app updates", () => {
  it.each([
    [{ isEnabled: false }, "disabled"],
    [{ isDevelopment: true }, "development"],
    [{ runtimeVersion: null }, "disabled"],
    [{ updateUrl: undefined }, "unconfigured"],
    [{ updateUrl: "https://u.expo.dev/upstream" }, "unconfigured"],
  ] as const)("keeps unsupported clients unavailable (%j)", async (overrides, reason) => {
    const test = setup(overrides);
    expect(getAppUpdateAvailability(test.client)).toBe(reason);
    await runAppUpdateCheck(test.options);
    expect(test.states).toEqual(["unavailable"]);
    expect(test.client.checkForUpdateAsync).not.toHaveBeenCalled();
  });

  it("downloads manually, then confirms and flushes before a separate restart", async () => {
    const test = setup();
    await runAppUpdateCheck(test.options);
    expect(test.states).toEqual(["checking", "downloading", "ready"]);
    expect(test.client.reloadAsync).not.toHaveBeenCalled();
    expect(test.environment.confirmInstallNow).not.toHaveBeenCalled();
    await runAppUpdateCheck({ ...test.options, applyMode: "immediate" });
    expect(test.client.checkForUpdateAsync).toHaveBeenCalledOnce();
    expect(test.client.reloadAsync).toHaveBeenCalledOnce();
    expect(vi.mocked(test.environment.confirmInstallNow).mock.invocationCallOrder[0]).toBeLessThan(
      vi.mocked(test.environment.flushPendingWrites).mock.invocationCallOrder[0]!,
    );
    expect(vi.mocked(test.environment.flushPendingWrites).mock.invocationCallOrder[0]).toBeLessThan(
      vi.mocked(test.client.reloadAsync).mock.invocationCallOrder[0]!,
    );
  });

  it("leaves a downloaded update ready when restart is declined or saving fails", async () => {
    const test = setup({}, { confirmInstallNow: vi.fn(async () => false) });
    await runAppUpdateCheck({ ...test.options, applyMode: "immediate" });
    expect(test.client.reloadAsync).not.toHaveBeenCalled();
    expect(test.options.deferral.pendingInstall).toBe(true);
    vi.mocked(test.environment.confirmInstallNow).mockResolvedValue(true);
    vi.mocked(test.environment.flushPendingWrites).mockRejectedValue(new Error("disk full"));
    await runAppUpdateCheck({ ...test.options, applyMode: "immediate" });
    expect(test.client.reloadAsync).not.toHaveBeenCalled();
    expect(test.states.at(-1)).toBe("ready");
    expect(test.failures).toHaveLength(1);
  });

  it.each(["check", "fetch", "reload"] as const)(
    "settles a %s failure without exposing server error credentials",
    async (step) => {
      const test = setup();
      const operation =
        step === "check"
          ? test.client.checkForUpdateAsync
          : step === "fetch"
            ? test.client.fetchUpdateAsync
            : test.client.reloadAsync;
      vi.mocked(operation).mockRejectedValue(
        new Error("https://user:credential@host/private?token=secret"),
      );
      await expect(
        runAppUpdateCheck({ ...test.options, applyMode: "immediate" }),
      ).resolves.toBeUndefined();
      expect(test.failures).toHaveLength(1);
      expect(test.failures.join()).not.toContain("credential");
      expect(test.states.at(-1)).toBe(step === "reload" ? "ready" : "idle");
    },
  );

  it("does not fetch an incompatible runtime, or reload a changed runtime returned by fetch", async () => {
    const test = setup({
      checkForUpdateAsync: vi.fn(async () => ({
        isAvailable: true,
        isRollBackToEmbedded: false,
        manifest: { runtimeVersion: "b".repeat(40) },
      })),
    });
    await runAppUpdateCheck({ ...test.options, applyMode: "immediate" });
    expect(test.client.fetchUpdateAsync).not.toHaveBeenCalled();
    vi.mocked(test.client.checkForUpdateAsync).mockResolvedValue({
      isAvailable: true,
      isRollBackToEmbedded: false,
      manifest: { runtimeVersion },
    });
    vi.mocked(test.client.fetchUpdateAsync).mockResolvedValue({
      isNew: true,
      isRollBackToEmbedded: false,
      manifest: { runtimeVersion: "b".repeat(40) },
    });
    await runAppUpdateCheck({ ...test.options, applyMode: "immediate" });
    expect(test.client.reloadAsync).not.toHaveBeenCalled();
    expect(test.options.deferral.pendingInstall).toBe(false);
  });

  it("reports no update without downloading and keeps rollback manual", async () => {
    const test = setup({
      checkForUpdateAsync: vi.fn(async () => ({ isAvailable: false, isRollBackToEmbedded: false })),
    });
    await runAppUpdateCheck(test.options);
    expect(test.states).toEqual(["checking", "current"]);
    expect(test.client.fetchUpdateAsync).not.toHaveBeenCalled();
    vi.mocked(test.client.checkForUpdateAsync).mockResolvedValue({
      isAvailable: false,
      isRollBackToEmbedded: true,
    });
    vi.mocked(test.client.fetchUpdateAsync).mockResolvedValue({
      isNew: false,
      isRollBackToEmbedded: true,
    });
    await runAppUpdateCheck(test.options);
    expect(test.states.at(-1)).toBe("ready");
    expect(test.client.reloadAsync).not.toHaveBeenCalled();
  });

  it("coalesces overlapping and synchronously reentrant checks", async () => {
    const test = setup();
    let nested: Promise<void> | undefined;
    const first = runAppUpdateCheck({
      ...test.options,
      onStateChange: (state) => {
        if (state === "checking") nested = runAppUpdateCheck(test.options);
      },
    });
    const second = runAppUpdateCheck(test.options);
    await Promise.all([first, second]);
    await nested;
    expect(test.client.checkForUpdateAsync).toHaveBeenCalledOnce();
    expect(test.client.fetchUpdateAsync).toHaveBeenCalledOnce();
  });

  it("does not request anything at startup even when a native feed is available", async () => {
    expect(getAppUpdateAvailability()).toBe("available");
    const dispose = installAppUpdateChecks();
    dispose();
    await Promise.resolve();
    expect(Updates.checkForUpdateAsync).not.toHaveBeenCalled();
    expect(Updates.fetchUpdateAsync).not.toHaveBeenCalled();
    expect(Updates.reloadAsync).not.toHaveBeenCalled();
  });
});
