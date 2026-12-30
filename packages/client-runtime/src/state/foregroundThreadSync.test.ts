import { EnvironmentId, ThreadId } from "@t3tools/contracts";
import * as Option from "effect/Option";
import { AsyncResult, Atom, AtomRegistry } from "effect/reactivity";
import { describe, expect, it } from "vite-plus/test";

import {
  createForegroundThreadSyncAtom,
  prioritizeOpeningThread,
  type ForegroundThreadShellLike,
} from "./foregroundThreadSync.ts";
import { EMPTY_ENVIRONMENT_THREAD_STATE, type EnvironmentThreadState } from "./threadState.ts";

const LOCAL = EnvironmentId.make("local");

function shell(
  id: string,
  status: string,
  updatedAt: string,
  extra?: Partial<Pick<ForegroundThreadShellLike, "archivedAt" | "pendingRuntimeRequest" | "allowDetailPrefetch">>,
): ForegroundThreadShellLike {
  return {
    id: ThreadId.make(id),
    status,
    updatedAt,
    allowDetailPrefetch: true,
    ...extra,
  };
}

function liveState(hasRunningRun = false): AsyncResult.AsyncResult<EnvironmentThreadState> {
  return AsyncResult.success<EnvironmentThreadState>({
    ...EMPTY_ENVIRONMENT_THREAD_STATE,
    status: "live",
    data: Option.some({
      runs: hasRunningRun ? [{ status: "running" }] : [],
    } as never),
  });
}

function makeHarness(options?: { maxConcurrentCatchUp?: number; initialWarmCount?: number }) {
  const tasks: Array<() => void> = [];
  const registry = AtomRegistry.make({
    scheduleTask: (task) => {
      tasks.push(task);
      return () => {};
    },
  });
  const flush = () => {
    for (let task = tasks.shift(); task !== undefined; task = tasks.shift()) task();
  };
  const foregroundAtom = Atom.make(true).pipe(Atom.keepAlive);
  const environmentIdsAtom = Atom.make<ReadonlyArray<EnvironmentId>>([LOCAL]).pipe(Atom.keepAlive);
  const threadsAtom = Atom.family((_environmentId: EnvironmentId) =>
    Atom.make<ReadonlyArray<ForegroundThreadShellLike>>([]).pipe(Atom.keepAlive),
  );
  const keys = new Set<string>();
  const states = Atom.family((_key: string) =>
    Atom.make<AsyncResult.AsyncResult<EnvironmentThreadState>>(
      AsyncResult.success(EMPTY_ENVIRONMENT_THREAD_STATE),
    ),
  );
  const stateAtom = (environmentId: EnvironmentId, threadId: ThreadId) => {
    const key = `${environmentId}:${threadId}`;
    keys.add(key);
    return states(key);
  };
  const syncAtom = createForegroundThreadSyncAtom({
    foregroundAtom,
    environmentIdsAtom,
    threadsAtom,
    stateAtom,
    ...options,
  });
  registry.mount(syncAtom);
  return {
    registry,
    foregroundAtom,
    threadsAtom,
    setThreadState: (threadId: string, next: AsyncResult.AsyncResult<EnvironmentThreadState>) => {
      registry.set(states(`${LOCAL}:${threadId}`), next);
    },
    mountedStreams: () => {
      flush();
      return [...keys].filter((key) => registry.getNodes().has(states(key))).toSorted();
    },
    flush,
  };
}

describe("createForegroundThreadSyncAtom", () => {
  it("keeps large and unknown projections on shell updates until explicitly opened", () => {
    const h = makeHarness();
    const time = "2026-01-03T00:00:00Z";
    const large = shell("large", "running", time, { allowDetailPrefetch: false });
    const legacy = shell("unknown", "idle", time, { allowDetailPrefetch: undefined });
    h.registry.set(h.threadsAtom(LOCAL), [large, legacy]);
    expect(h.mountedStreams()).toEqual([]);
    const clear = prioritizeOpeningThread(h.registry, LOCAL, large.id);
    expect(h.mountedStreams()).toEqual(["local:large"]);
    clear();
    expect(h.mountedStreams()).toEqual([]);
    h.registry.set(h.threadsAtom(LOCAL), [{ ...large, allowDetailPrefetch: true }]);
    expect(h.mountedStreams()).toEqual(["local:large"]);
    h.setThreadState("large", liveState(true));
    h.registry.set(h.threadsAtom(LOCAL), [large]);
    expect(h.mountedStreams()).toEqual([]);
  });

  it("defers new prefetches until the latest explicitly opened chat is live", () => {
    const h = makeHarness();
    const clearFirst = prioritizeOpeningThread(h.registry, LOCAL, ThreadId.make("first"));
    const clearSecond = prioritizeOpeningThread(h.registry, LOCAL, ThreadId.make("second"));
    clearFirst();
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("busy", "running", "2026-01-03T00:00:00Z"),
      shell("recent", "idle", "2026-01-02T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual(["local:second"]);
    h.setThreadState("second", liveState(true));
    expect(h.mountedStreams()).toEqual(["local:busy", "local:recent"]);
    clearSecond();
  });

  it("starts the newest active snapshots first and retains live streams as slots free up", () => {
    const h = makeHarness();
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("a", "running", "2026-01-01T00:00:00Z"),
      shell("b", "running", "2026-01-02T00:00:00Z"),
      shell("c", "running", "2026-01-03T00:00:00Z"),
      shell("d", "running", "2026-01-04T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual(["local:c", "local:d"]);
    h.setThreadState("d", liveState(true));
    expect(h.mountedStreams()).toEqual(["local:b", "local:c", "local:d"]);
    h.setThreadState("c", liveState(true));
    expect(h.mountedStreams()).toEqual(["local:a", "local:b", "local:c", "local:d"]);
  });

  it("warms only top initialWarmCount settled threads with bounded concurrency", () => {
    const h = makeHarness({ maxConcurrentCatchUp: 2, initialWarmCount: 3 });
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("t1", "idle", "2026-01-05T00:00:00Z"),
      shell("t2", "idle", "2026-01-04T00:00:00Z"),
      shell("t3", "idle", "2026-01-03T00:00:00Z"),
      shell("t4", "idle", "2026-01-02T00:00:00Z"),
      shell("t5", "idle", "2026-01-01T00:00:00Z", { archivedAt: "2026-01-01T01:00:00Z" }),
    ]);

    expect(h.mountedStreams()).toEqual(["local:t1", "local:t2"]);

    h.setThreadState("t1", liveState(false));
    expect(h.mountedStreams()).toEqual(["local:t2", "local:t3"]);

    h.setThreadState("t2", liveState(false));
    expect(h.mountedStreams()).toEqual(["local:t3"]);

    h.setThreadState("t3", liveState(false));
    expect(h.mountedStreams()).toEqual([]);
  });

  it("silently catches up an older thread once its updatedAt changes", () => {
    const h = makeHarness({ maxConcurrentCatchUp: 2, initialWarmCount: 1 });
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("t1", "idle", "2026-01-02T00:00:00Z"),
      shell("old", "idle", "2026-01-01T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual(["local:t1"]);

    h.setThreadState("t1", liveState(false));
    expect(h.mountedStreams()).toEqual([]);

    // Older thread updates remotely.
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("t1", "idle", "2026-01-02T00:00:00Z"),
      shell("old", "idle", "2026-01-03T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual(["local:old"]);

    h.setThreadState("old", liveState(false));
    expect(h.mountedStreams()).toEqual([]);
  });

  it("unmounts all sync streams in background and catches up when returning foreground", () => {
    const h = makeHarness({ maxConcurrentCatchUp: 2, initialWarmCount: 2 });
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("t1", "idle", "2026-01-02T00:00:00Z"),
      shell("t2", "idle", "2026-01-01T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual(["local:t1", "local:t2"]);

    h.registry.set(h.foregroundAtom, false);
    expect(h.mountedStreams()).toEqual([]);

    // Thread updates while app is backgrounded.
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("t1", "idle", "2026-01-04T00:00:00Z"),
      shell("t2", "idle", "2026-01-03T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual([]);

    h.registry.set(h.foregroundAtom, true);
    expect(h.mountedStreams()).toEqual(["local:t1", "local:t2"]);
  });

  it("keeps running threads mounted until both shell and detail settle without double-syncing", () => {
    const h = makeHarness({ maxConcurrentCatchUp: 2, initialWarmCount: 1 });
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("run1", "running", "2026-01-02T00:00:00Z"),
      shell("old", "idle", "2026-01-01T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual(["local:old", "local:run1"]);

    h.setThreadState("old", liveState(false));
    h.setThreadState("run1", liveState(true));
    expect(h.mountedStreams()).toEqual(["local:run1"]);

    // Shell flips to idle while detail still shows running.
    h.registry.set(h.threadsAtom(LOCAL), [
      shell("run1", "idle", "2026-01-02T00:05:00Z"),
      shell("old", "idle", "2026-01-01T00:00:00Z"),
    ]);
    expect(h.mountedStreams()).toEqual(["local:run1"]);

    // Detail settles -> releases immediately without re-entering catch-up.
    h.setThreadState("run1", liveState(false));
    expect(h.mountedStreams()).toEqual([]);
  });
});
