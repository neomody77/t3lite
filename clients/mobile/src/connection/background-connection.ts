import { AppRegistry, AppState, Platform } from "react-native";
import * as Notifications from "expo-notifications";
import { msg } from "gt-react-native";
import TailcatNative, { type BackgroundConnectionState } from "../../modules/t3-tailcat";
import { m } from "../i18n/messages";
import { connectionActivityStatus } from "./background-connection-policy";

const initialState: BackgroundConnectionState = {
  enabled: false,
  running: false,
  starting: false,
  appVisible: false,
  taskToken: null,
  errorCode: null,
};
let state = initialState;
let revision = 0;
let observing = false;
let disposeObservation: (() => void) | null = null;
const listeners = new Set<() => void>();

export const supportsBackgroundConnections =
  Platform.OS === "android" &&
  typeof TailcatNative?.getBackgroundConnectionState === "function" &&
  typeof TailcatNative?.setBackgroundConnectionEnabled === "function" &&
  typeof TailcatNative?.configureBackgroundConnection === "function" &&
  typeof TailcatNative?.addListener === "function";

export const getBackgroundConnectionState = () => state;
export const getConnectionActivityStatus = () =>
  connectionActivityStatus(AppState.currentState, state);
const notify = () => {
  for (const listener of listeners) listener();
};
function publish(value: BackgroundConnectionState) {
  revision++;
  state = value;
  notify();
}

function observe() {
  if (observing) return;
  observing = true;
  const subscription = AppState.addEventListener("change", notify);
  const nativeSubscription = supportsBackgroundConnections
    ? TailcatNative?.addListener?.("onBackgroundConnectionState", publish)
    : undefined;
  const before = revision;
  if (supportsBackgroundConnections) {
    void TailcatNative!.getBackgroundConnectionState!()
      .then((value) => {
        if (observing && revision === before) publish(value);
      })
      .catch(() => {
        if (observing && revision === before)
          publish({ ...initialState, errorCode: "native_state_unavailable" });
      });
  }
  disposeObservation = () => {
    observing = false;
    revision++;
    subscription.remove();
    nativeSubscription?.remove();
  };
}

export function subscribeBackgroundConnections(listener: () => void) {
  listeners.add(listener);
  observe();
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) {
      disposeObservation?.();
      disposeObservation = null;
    }
  };
}

export async function setBackgroundConnectionsEnabled(enabled: boolean): Promise<void> {
  if (!supportsBackgroundConnections)
    throw new Error(m(msg("Background connections require a newer Android app build.")));
  if (enabled) {
    await TailcatNative!.configureBackgroundConnection!(
      m(msg("Background connections")),
      m(
        msg(
          "Keeping your computer connections available. Tap Stop to disable background connections.",
        ),
      ),
      m(msg("Stop", { $context: "stop background connections notification action" })),
      m(msg("Background connections")),
    );
    const existing = await Notifications.getPermissionsAsync();
    const permission =
      existing.granted || !existing.canAskAgain
        ? existing
        : await Notifications.requestPermissionsAsync();
    if (!permission.granted) {
      throw new Error(
        m(
          msg(
            "Allow notifications to keep connections in the background. You can enable them in Android settings.",
          ),
        ),
      );
    }
  }
  const before = revision;
  try {
    const next = await TailcatNative!.setBackgroundConnectionEnabled!(enabled);
    if (before === revision) publish(next);
    if (next.errorCode) throw new Error(next.errorCode);
  } catch (error) {
    const code =
      error instanceof Error && /notifications_not_allowed|app_not_visible/.test(error.message)
        ? error.message.includes("notifications_not_allowed")
          ? "notifications_not_allowed"
          : "app_not_visible"
        : "service_start_failed";
    if (code === "notifications_not_allowed") {
      throw new Error(
        m(
          msg(
            "Allow notifications to keep connections in the background. You can enable them in Android settings.",
          ),
        ),
        { cause: error },
      );
    }
    throw new Error(
      m(
        msg("Could not change background connections. Keep the app open and try again. ({code})", {
          code,
        }),
      ),
      { cause: error },
    );
  }
}

// A single service-owned token keeps the existing runtime's timers alive. No second client or retry loop.
if (Platform.OS === "android") {
  AppRegistry.registerHeadlessTask(
    "T3BackgroundConnection",
    () => async (data: { token: string }) => {
      await new Promise<void>((resolve) => {
        let finished = false;
        let subscription: { remove(): void } | undefined;
        const finish = () => {
          if (!finished) {
            finished = true;
            subscription?.remove();
            resolve();
          }
        };
        subscription = TailcatNative?.addListener?.("onBackgroundConnectionState", (next) => {
          if (next.taskToken !== data.token) finish();
        });
        if (!TailcatNative?.getBackgroundConnectionState) {
          finish();
          return;
        }
        void TailcatNative.getBackgroundConnectionState()
          .then((next) => {
            if (next.taskToken !== data.token) finish();
          })
          .catch(finish);
      });
    },
  );
}
