import { describe, expect, it, vi } from "vite-plus/test";
import { EnvironmentId, MessageId, ThreadId, type ScopedThreadRef } from "@t3tools/contracts";
import { Atom, AtomRegistry } from "effect/reactivity";
import * as Haptics from "expo-haptics";
import type { EnvironmentThread } from "@t3tools/client-runtime/state/shell";
import {
  v2Projection,
  v2Now,
} from "../../../../../packages/client-runtime/src/state/orchestrationV2TestFixtures";

const runtime = vi.hoisted(() => ({
  state: "active",
  platform: "android",
  listeners: new Set<(state: string) => void>(),
}));
vi.mock("react-native", () => ({
  AppState: {
    get currentState() {
      return runtime.state;
    },
    addEventListener: (_event: string, listener: (state: string) => void) => {
      runtime.listeners.add(listener);
      return { remove: () => runtime.listeners.delete(listener) };
    },
  },
  Platform: {
    get OS() {
      return runtime.platform;
    },
  },
}));
vi.mock("expo-haptics", () => ({
  selectionAsync: vi.fn(async () => {}),
  performAndroidHapticsAsync: vi.fn(async () => {}),
  AndroidHaptics: { Text_Handle_Move: "text-handle-move" },
}));
const makeSource = () => Atom.make<EnvironmentThread | null>(null);
const sources = new Map<string, ReturnType<typeof makeSource>>();
vi.mock("../../state/threads", () => ({
  environmentThreadDetails: {
    threadAtom: (ref: ScopedThreadRef) => {
      const source = sources.get(ref.threadId);
      if (!source) throw new Error("missing stream test source");
      return source;
    },
  },
}));
import { shouldTickStreamHaptic, threadStreamHaptics } from "./threadStreamHaptics";

function harness(state = "active") {
  runtime.state = state;
  runtime.platform = "android";
  vi.mocked(Haptics.selectionAsync).mockClear();
  vi.mocked(Haptics.performAndroidHapticsAsync).mockClear();
  let now = 1000;
  const clock = vi.spyOn(Date, "now").mockImplementation(() => now);
  const tasks: Array<{ run: () => void; canceled: boolean }> = [];
  const registry = AtomRegistry.make({
    scheduleTask: (run) => {
      const task = { run, canceled: false };
      tasks.push(task);
      return () => {
        task.canceled = true;
      };
    },
  });
  const flush = () => {
    for (let task = tasks.shift(); task; task = tasks.shift()) if (!task.canceled) task.run();
  };
  const scopes: Array<{ stop(): void }> = [];
  const scope = (name = "thread", visible?: () => boolean, initialText?: string) => {
    const ref = { environmentId: EnvironmentId.make("stream-env"), threadId: ThreadId.make(name) };
    const source = makeSource();
    sources.set(ref.threadId, source);
    const value = {
      visible: true,
      snapshot(text: string, id = "message", flushNow = true) {
        registry.set(source, {
          environmentId: ref.environmentId,
          projection: {
            ...v2Projection,
            thread: { ...v2Projection.thread, id: ref.threadId },
            messages: [
              {
                id: MessageId.make(id),
                threadId: ref.threadId,
                runId: null,
                nodeId: null,
                createdBy: "agent",
                creationSource: "provider",
                role: "assistant",
                text,
                attachments: [],
                streaming: true,
                createdAt: v2Now,
                updatedAt: v2Now,
              },
            ],
          },
        });
        if (flushNow) flush();
      },
      stop: () => {},
    };
    if (initialText !== undefined) value.snapshot(initialText);
    const stop = registry.mount(threadStreamHaptics(ref, visible ?? (() => value.visible)));
    value.stop = () => {
      value.visible = false;
      stop();
    };
    scopes.push(value);
    flush();
    return value;
  };
  return {
    scope,
    flush,
    advance: (milliseconds: number) => {
      now += milliseconds;
    },
    appState(state: string) {
      runtime.state = state;
      for (const listener of runtime.listeners) listener(state);
    },
    [Symbol.dispose]() {
      for (const scope of scopes) scope.stop();
      flush();
      registry.dispose();
      sources.clear();
      clock.mockRestore();
    },
  };
}

const mark = (id: string, textLength: number) => ({ id, textLength });
describe("shouldTickStreamHaptic", () => {
  it("ticks for a new stream even inside the throttle window", () => {
    expect(
      shouldTickStreamHaptic({
        previous: mark("a", 40),
        latest: mark("b", 1),
        lastTickAt: 0,
        now: 10,
      }),
    ).toBe(true);
    expect(
      shouldTickStreamHaptic({ previous: null, latest: mark("a", 1), lastTickAt: 0, now: 10 }),
    ).toBe(true);
  });
  it("throttles growth of the same stream", () => {
    const growth = { previous: mark("a", 10), latest: mark("a", 20), lastTickAt: 1000 };
    expect(shouldTickStreamHaptic({ ...growth, now: 1200 })).toBe(false);
    expect(shouldTickStreamHaptic({ ...growth, now: 1320 })).toBe(true);
  });
  it("stays quiet when nothing streams or text did not grow", () => {
    expect(
      shouldTickStreamHaptic({ previous: mark("a", 10), latest: null, lastTickAt: 0, now: 5000 }),
    ).toBe(false);
    expect(
      shouldTickStreamHaptic({
        previous: mark("a", 10),
        latest: mark("a", 10),
        lastTickAt: 0,
        now: 5000,
      }),
    ).toBe(false);
  });
});

describe("focused foreground stream subscription", () => {
  it("preserves active-chat throttling using Android View feedback, not direct waveform vibration", () => {
    using test = harness();
    const chat = test.scope();
    chat.snapshot("a");
    expect(Haptics.performAndroidHapticsAsync).toHaveBeenCalledExactlyOnceWith(
      Haptics.AndroidHaptics.Text_Handle_Move,
    );
    test.advance(200);
    chat.snapshot("ab");
    expect(Haptics.performAndroidHapticsAsync).toHaveBeenCalledTimes(1);
    test.advance(120);
    chat.snapshot("abc");
    expect(Haptics.performAndroidHapticsAsync).toHaveBeenCalledTimes(2);
    expect(Haptics.selectionAsync).not.toHaveBeenCalled();
  });

  it.each(["background", "inactive"])(
    "does not trigger native haptics for %s stream growth",
    (state) => {
      using test = harness(state);
      const chat = test.scope();
      chat.snapshot("background text");
      test.advance(1000);
      chat.snapshot("background text keeps growing");
      expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
      expect(Haptics.selectionAsync).not.toHaveBeenCalled();
    },
  );

  it("rejects stale snapshots delivered to an unfocused screen", () => {
    using test = harness();
    const chat = test.scope();
    chat.visible = false;
    chat.snapshot("queued", "message", false);
    test.flush();
    test.advance(1000);
    chat.snapshot("queued and growing");
    expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
  });

  it("rechecks visibility immediately before the native call", () => {
    using test = harness();
    let reads = 0;
    const chat = test.scope("thread", () => ++reads === 1);
    reads = 0;
    chat.snapshot("new stream");
    expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
    expect(reads).toBe(2);
  });

  it("rejects a stale snapshot delivered after the app backgrounds", () => {
    using test = harness();
    const chat = test.scope();
    test.appState("background");
    chat.snapshot("queued", "message", false);
    test.flush();
    expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
  });

  it("reseeds on rapid foreground changes and never replays accumulated text", () => {
    using test = harness();
    const chat = test.scope("thread", undefined, "initial");
    test.appState("background");
    chat.snapshot("initial plus background tokens");
    test.appState("active");
    test.appState("inactive");
    test.appState("active");
    test.advance(1000);
    chat.snapshot("initial plus background tokens");
    expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
    chat.snapshot("initial plus background tokens and queued growth");
    expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
    test.advance(320);
    chat.snapshot("initial plus background tokens and queued growth and a new token");
    expect(Haptics.performAndroidHapticsAsync).toHaveBeenCalledTimes(1);
  });

  it("isolates thread/focus scopes and removes listeners on unmount", () => {
    using test = harness();
    const first = test.scope("first", undefined, "old stream");
    first.stop();
    first.snapshot("queued old growth", "message", false);
    const second = test.scope("second", undefined, "already accumulated");
    test.flush();
    first.snapshot("late old growth");
    expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
    test.advance(320);
    second.snapshot("already accumulated plus new");
    expect(Haptics.performAndroidHapticsAsync).toHaveBeenCalledTimes(1);
    second.stop();
    test.flush();
    expect(runtime.listeners.size).toBe(0);
  });

  it("keeps iOS selection feedback and seeds an already-streaming snapshot silently", () => {
    using test = harness();
    runtime.platform = "ios";
    const chat = test.scope("ios", undefined, "already streaming");
    expect(Haptics.selectionAsync).not.toHaveBeenCalled();
    test.advance(320);
    chat.snapshot("already streaming plus new");
    expect(Haptics.selectionAsync).toHaveBeenCalledOnce();
    expect(Haptics.performAndroidHapticsAsync).not.toHaveBeenCalled();
  });
});
