import * as Updates from "expo-updates";
import Constants, { ExecutionEnvironment } from "expo-constants";
import { msg } from "gt-react-native";

import { settlePromise } from "@t3tools/client-runtime/state/runtime";
import { resolveT3liteUpdateUrl } from "../../../../../scripts/lib/mobile-update-source";
import { m } from "../../i18n/messages";

export type AppUpdateCheckState =
  | "idle"
  | "checking"
  | "downloading"
  | "ready"
  | "restarting"
  | "current"
  | "unavailable";

interface UpdateResult {
  readonly manifest?: unknown;
  readonly isRollBackToEmbedded: boolean;
}

export interface AppUpdateClient {
  readonly isEnabled: boolean;
  readonly updateUrl: string | undefined;
  readonly runtimeVersion: string | null;
  readonly isDevelopment: boolean;
  readonly checkForUpdateAsync: () => Promise<UpdateResult & { readonly isAvailable: boolean }>;
  readonly fetchUpdateAsync: () => Promise<UpdateResult & { readonly isNew: boolean }>;
  readonly reloadAsync: () => Promise<void>;
}

export interface AppUpdateEnvironment {
  readonly confirmInstallNow: () => Promise<boolean>;
  readonly flushPendingWrites: () => Promise<void>;
}

export interface AppUpdateDeferral {
  pendingInstall: boolean;
  installInProgress: boolean;
}

export function createAppUpdateDeferral(): AppUpdateDeferral {
  return { pendingInstall: false, installInProgress: false };
}

const appUpdateDeferral = createAppUpdateDeferral();
const nativeClient: AppUpdateClient = {
  isEnabled: Updates.isEnabled,
  updateUrl: Constants.expoConfig?.updates?.url,
  runtimeVersion: Updates.runtimeVersion,
  isDevelopment:
    (typeof __DEV__ !== "undefined" && __DEV__) ||
    Constants.executionEnvironment === ExecutionEnvironment.StoreClient,
  checkForUpdateAsync: Updates.checkForUpdateAsync,
  fetchUpdateAsync: Updates.fetchUpdateAsync,
  reloadAsync: Updates.reloadAsync,
};

export function getAppUpdateAvailability(client: AppUpdateClient = nativeClient) {
  if (client.isDevelopment) return "development";
  if (!client.isEnabled || !client.runtimeVersion) return "disabled";
  try {
    // Native configuration has already gated local HTTP when building the shell.
    if (!resolveT3liteUpdateUrl(client.updateUrl, true)) return "unconfigured";
  } catch {
    return "unconfigured";
  }
  return "available";
}

export function isAppUpdateCheckAvailable(client: AppUpdateClient = nativeClient) {
  return getAppUpdateAvailability(client) === "available";
}

interface AppUpdateCheckOptions {
  readonly applyMode?: "download" | "immediate";
  readonly client?: AppUpdateClient;
  readonly deferral?: AppUpdateDeferral;
  readonly environment?: AppUpdateEnvironment;
  readonly onFailure?: (message: string) => void;
  readonly onStateChange?: (state: AppUpdateCheckState) => void;
}

interface AppUpdateCheckInFlight {
  promise: Promise<void>;
  state: AppUpdateCheckState | undefined;
  failure: string | undefined;
  readonly stateListeners: Set<(state: AppUpdateCheckState) => void>;
  readonly failureListeners: Set<(message: string) => void>;
}
let inFlight: AppUpdateCheckInFlight | undefined;

/** Only About invokes this; failures never escape into connection or chat startup. */
export async function runAppUpdateCheck(options: AppUpdateCheckOptions = {}): Promise<void> {
  if (!inFlight) {
    const operation: AppUpdateCheckInFlight = {
      promise: Promise.resolve(),
      state: undefined,
      failure: undefined,
      stateListeners: new Set(),
      failureListeners: new Set(),
    };
    // Publish before state callbacks can synchronously re-enter.
    inFlight = operation;
    operation.promise = Promise.resolve()
      .then(() =>
        performAppUpdateCheck({
          ...options,
          onStateChange: (state) => {
            operation.state = state;
            for (const listener of Array.from(operation.stateListeners)) listener(state);
          },
          onFailure: (message) => {
            operation.failure = message;
            for (const listener of Array.from(operation.failureListeners)) listener(message);
          },
        }),
      )
      .finally(() => {
        if (inFlight === operation) inFlight = undefined;
      });
  }
  const operation = inFlight;
  if (options.onStateChange) {
    operation.stateListeners.add(options.onStateChange);
    if (operation.state) options.onStateChange(operation.state);
  }
  if (options.onFailure) {
    operation.failureListeners.add(options.onFailure);
    if (operation.failure) options.onFailure(operation.failure);
  }
  try {
    await operation.promise;
  } finally {
    if (options.onStateChange) operation.stateListeners.delete(options.onStateChange);
    if (options.onFailure) operation.failureListeners.delete(options.onFailure);
  }
}

function matchesRuntime(manifest: unknown, runtimeVersion: string | null) {
  return (
    typeof manifest === "object" &&
    manifest !== null &&
    "runtimeVersion" in manifest &&
    manifest.runtimeVersion === runtimeVersion
  );
}

async function performAppUpdateCheck(options: AppUpdateCheckOptions): Promise<void> {
  const client = options.client ?? nativeClient;
  const state = options.onStateChange ?? (() => {});
  if (!isAppUpdateCheckAvailable(client)) {
    state("unavailable");
    return;
  }
  const pending = options.deferral ?? appUpdateDeferral;
  const environment = options.environment ?? defaultEnvironment;
  const fail = (message: string) => {
    options.onFailure?.(message);
    state(pending.pendingInstall ? "ready" : "idle");
  };

  if (!pending.pendingInstall) {
    state("checking");
    const check = await settlePromise(client.checkForUpdateAsync);
    if (check._tag !== "Success") {
      fail(m(msg("Could not check for updates.")));
      return;
    }
    if (!check.value.isAvailable && !check.value.isRollBackToEmbedded) {
      state("current");
      return;
    }
    if (
      !check.value.isRollBackToEmbedded &&
      !matchesRuntime(check.value.manifest, client.runtimeVersion)
    ) {
      fail(m(msg("This update needs a different app build.")));
      return;
    }
    state("downloading");
    const fetched = await settlePromise(client.fetchUpdateAsync);
    if (fetched._tag !== "Success") {
      fail(m(msg("Could not download the update.")));
      return;
    }
    if (
      !fetched.value.isRollBackToEmbedded &&
      (!fetched.value.isNew || !matchesRuntime(fetched.value.manifest, client.runtimeVersion))
    ) {
      fail(m(msg("The update could not be prepared for this app build.")));
      return;
    }
    pending.pendingInstall = true;
  }
  state("ready");
  if (options.applyMode !== "immediate" || pending.installInProgress) return;

  const accepted = await settlePromise(environment.confirmInstallNow);
  if (accepted._tag !== "Success" || !accepted.value) return;
  pending.installInProgress = true;
  const flushed = await settlePromise(environment.flushPendingWrites);
  if (flushed._tag !== "Success") {
    pending.installInProgress = false;
    fail(m(msg("Could not save pending state. Please try restarting again.")));
    return;
  }
  state("restarting");
  const restarted = await settlePromise(client.reloadAsync);
  pending.installInProgress = false;
  if (restarted._tag !== "Success") {
    fail(m(msg("Downloaded, but could not restart the app.")));
  }
}

const defaultEnvironment: AppUpdateEnvironment = {
  async confirmInstallNow() {
    const Dialog = await import("../../components/ui/Dialog");
    return new Promise<boolean>((resolve) => {
      Dialog.alert(
        m(msg("Update ready")),
        m(msg("Restart now to apply the downloaded update?")),
        [
          { onPress: () => resolve(false), style: "cancel", text: m(msg("Later")) },
          { onPress: () => resolve(true), text: m(msg("Restart Now")) },
        ],
        { cancelable: true, onDismiss: () => resolve(false) },
      );
    });
  },
  async flushPendingWrites() {
    const results = await Promise.allSettled([
      import("../../state/use-composer-drafts").then((drafts) => drafts.flushComposerDrafts()),
      import("../../state/thread-outbox").then((outbox) => outbox.flushThreadOutbox()),
    ]);
    const failed = results.find((result) => result.status === "rejected");
    if (failed?.status === "rejected") throw failed.reason;
  },
};

// Keep the existing startup disposer without registering listeners or issuing requests.
export function installAppUpdateChecks(): () => void {
  return () => undefined;
}
