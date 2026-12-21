// @effect-diagnostics globalDate:off - The tracker runs in an atom subscription, outside an Effect runtime.
import type { EnvironmentThread } from "@t3tools/client-runtime/state/shell";
import type { ScopedThreadRef } from "@t3tools/contracts";
import { Atom } from "effect/reactivity";
import * as Haptics from "expo-haptics";
import { AppState, Platform } from "react-native";

import { environmentThreadDetails } from "../../state/threads";

export interface StreamingMessageMark {
  readonly id: string;
  readonly textLength: number;
}

const STREAM_HAPTIC_THROTTLE_MS = 320;

function latestStreamingAssistantMessage(
  thread: EnvironmentThread | null,
): StreamingMessageMark | null {
  const messages = thread?.projection.messages ?? [];
  for (let index = messages.length - 1; index >= 0; index -= 1) {
    const message = messages[index];
    if (message?.role === "assistant" && message.streaming) {
      return { id: message.id, textLength: message.text.length };
    }
  }
  return null;
}

/** A new stream ticks immediately; continued growth ticks at most every 320ms. */
export function shouldTickStreamHaptic(input: {
  readonly previous: StreamingMessageMark | null;
  readonly latest: StreamingMessageMark | null;
  readonly lastTickAt: number;
  readonly now: number;
}): boolean {
  const { previous, latest } = input;
  if (latest === null) return false;
  if (previous?.id !== latest.id) return true;
  if (latest.textLength <= previous.textLength) return false;
  return input.now - input.lastTickAt >= STREAM_HAPTIC_THROTTLE_MS;
}

const noStreamHaptics = Atom.make<void>(undefined).pipe(
  Atom.withLabel("thread-stream-haptics:none"),
);

/** One focused screen owns this tracker; background transport stays subscribed elsewhere. */
export function threadStreamHaptics(
  ref: ScopedThreadRef | null,
  isScreenVisible: () => boolean,
): Atom.Atom<void> {
  if (ref === null) return noStreamHaptics;
  return Atom.make((get) => {
    let disposed = false;
    let seeded = false;
    let previous: StreamingMessageMark | null = null;
    let lastTickAt = 0;
    const allowed = () => !disposed && AppState.currentState === "active" && isScreenVisible();
    const lifecycle = AppState.addEventListener("change", () => {
      // The first observed snapshot after any interruption becomes the baseline.
      seeded = false;
      lastTickAt = 0;
    });
    get.addFinalizer(() => {
      disposed = true;
      lifecycle.remove();
    });
    get.subscribe(
      environmentThreadDetails.threadAtom(ref),
      (thread) => {
        const latest = latestStreamingAssistantMessage(thread);
        const now = Date.now();
        const eligible = allowed();
        const tick =
          eligible && seeded && shouldTickStreamHaptic({ previous, latest, lastTickAt, now });
        if (eligible && !seeded) lastTickAt = now;
        previous = latest;
        seeded = eligible;
        if (!tick) return;
        // Check native visibility again at the actual feedback boundary.
        if (!allowed()) {
          seeded = false;
          return;
        }
        lastTickAt = now;
        // Android's View feedback path honors the window and system touch-feedback setting.
        const feedback =
          Platform.OS === "android"
            ? Haptics.performAndroidHapticsAsync(Haptics.AndroidHaptics.Text_Handle_Move)
            : Haptics.selectionAsync();
        void feedback.catch(() => {});
      },
      { immediate: true },
    );
  }).pipe(Atom.setIdleTTL(0), Atom.withLabel(`thread-stream-haptics:${ref.threadId}`));
}
