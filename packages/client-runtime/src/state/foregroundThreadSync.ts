import type { EnvironmentId, ThreadId } from "@t3tools/contracts";
import * as DateTime from "effect/DateTime";
import * as Option from "effect/Option";
import { AsyncResult, Atom, type AtomRegistry } from "effect/reactivity";

import { threadKey } from "./entities.ts";
import type { EnvironmentThreadState } from "./threadState.ts";

const openingThreadAtom = Atom.make<{ environmentId: EnvironmentId; threadId: ThreadId } | null>(null);

export function prioritizeOpeningThread(
  registry: AtomRegistry.AtomRegistry,
  environmentId: EnvironmentId,
  threadId: ThreadId,
) {
  const target = { environmentId, threadId };
  registry.set(openingThreadAtom, target);
  return () => {
    if (registry.get(openingThreadAtom) === target) registry.set(openingThreadAtom, null);
  };
}

export interface ForegroundThreadShellLike {
  readonly allowDetailPrefetch?: boolean | undefined;
  readonly id: ThreadId;
  readonly status: string;
  readonly updatedAt: DateTime.Utc | string;
  readonly archivedAt?: DateTime.Utc | string | null | undefined;
  readonly pendingRuntimeRequest?: unknown | null | undefined;
}

interface ShellDigestRow {
  readonly id: ThreadId;
  readonly updatedAtKey: string;
  readonly updatedAtMs: number;
  readonly active: boolean;
}

interface DirtyCandidate<E> {
  readonly envId: EnvironmentId;
  readonly row: ShellDigestRow;
  readonly key: string;
  readonly atom: Atom.Atom<AsyncResult.AsyncResult<EnvironmentThreadState, E>>;
}

type MountedThreads = ReadonlyMap<EnvironmentId, ReadonlySet<ThreadId>>;

const isRunningStatus = (status: string) =>
  status === "preparing" || status === "queued" || status === "starting" || status === "running";

const isShellActive = (thread: ForegroundThreadShellLike) =>
  isRunningStatus(thread.status) ||
  (thread.pendingRuntimeRequest !== undefined && thread.pendingRuntimeRequest !== null);

function normalizeUpdatedAt(value: DateTime.Utc | string): { key: string; ms: number } {
  if (typeof value === "string") {
    const ms = Date.parse(value);
    return { key: value, ms: Number.isFinite(ms) ? ms : 0 };
  }
  const ms = DateTime.toEpochMillis(value);
  return { key: String(ms), ms };
}

function isDetailTerminalOrLiveSettled<E>(
  result: AsyncResult.AsyncResult<EnvironmentThreadState, E>,
): boolean {
  if (AsyncResult.isFailure(result)) return true;
  if (!AsyncResult.isSuccess(result)) return false;
  const { status, data, error } = result.value;
  if (status === "deleted" || Option.isSome(error)) return true;
  return (
    status === "live" &&
    !Option.exists(data, (thread) => thread.runs.some((run) => isRunningStatus(run.status)))
  );
}

function isDetailLive<E>(result: AsyncResult.AsyncResult<EnvironmentThreadState, E>): boolean {
  return (
    AsyncResult.isSuccess(result) &&
    result.value.status === "live" &&
    Option.isSome(result.value.data)
  );
}

function compareDigestDesc(a: ShellDigestRow, b: ShellDigestRow): number {
  if (a.updatedAtMs !== b.updatedAtMs) return b.updatedAtMs - a.updatedAtMs;
  if (a.updatedAtKey === b.updatedAtKey) return 0;
  return a.updatedAtKey > b.updatedAtKey ? -1 : 1;
}

function digestEqual(
  prev: ReadonlyArray<ShellDigestRow>,
  next: ReadonlyArray<ShellDigestRow>,
): boolean {
  if (prev.length !== next.length) return false;
  for (let i = 0; i < prev.length; i++) {
    const a = prev[i]!;
    const b = next[i]!;
    if (a.id !== b.id || a.updatedAtKey !== b.updatedAtKey || a.active !== b.active) return false;
  }
  return true;
}

/**
 * Keeps active threads live and silently catches up updated settled threads while the app
 * is in the foreground, releasing all silent sync leases immediately when backgrounded.
 */
export function createForegroundThreadSyncAtom<E>(input: {
  readonly foregroundAtom: Atom.Atom<boolean>;
  readonly environmentIdsAtom: Atom.Atom<ReadonlyArray<EnvironmentId>>;
  readonly threadsAtom: (
    environmentId: EnvironmentId,
  ) => Atom.Atom<ReadonlyArray<ForegroundThreadShellLike>>;
  readonly stateAtom: (
    environmentId: EnvironmentId,
    threadId: ThreadId,
  ) => Atom.Atom<AsyncResult.AsyncResult<EnvironmentThreadState, E>>;
  readonly maxConcurrentCatchUp?: number;
  readonly initialWarmCount?: number;
  readonly maxActiveMounts?: number;
}) {
  const maxConcurrentCatchUp = input.maxConcurrentCatchUp ?? 1;
  const initialWarmCount = input.initialWarmCount ?? 2;
  const maxActiveMounts = input.maxActiveMounts ?? 8;

  const shellDigestAtom = Atom.family((environmentId: EnvironmentId) => {
    let previous: ReadonlyArray<ShellDigestRow> = [];
    return Atom.make((get) => {
      const next: ShellDigestRow[] = [];
      for (const thread of get(input.threadsAtom(environmentId))) {
        if (thread.archivedAt != null || thread.allowDetailPrefetch !== true) continue;
        const { key, ms } = normalizeUpdatedAt(thread.updatedAt);
        next.push({
          id: thread.id,
          updatedAtKey: key,
          updatedAtMs: ms,
          active: isShellActive(thread),
        });
      }
      if (digestEqual(previous, next)) return previous;
      previous = next;
      return next;
    }).pipe(Atom.withLabel(`foreground-thread-digest:${environmentId}`));
  });

  const seededEnvs = new Set<EnvironmentId>();
  const syncedUpdatedAt = new Map<string, string>();
  const inFlightCatchUp = new Map<string, string>();
  const keptActive = new Map<EnvironmentId, Set<ThreadId>>();

  return Atom.make((get): MountedThreads => {
    const isForeground = get(input.foregroundAtom);
    const environmentIds = get(input.environmentIdsAtom);
    const envRows = new Map<EnvironmentId, ReadonlyArray<ShellDigestRow>>();

    for (const envId of environmentIds) {
      const rows = get(shellDigestAtom(envId));
      envRows.set(envId, rows);
      if (!seededEnvs.has(envId) && rows.length > 0) {
        seededEnvs.add(envId);
        const settled = rows.filter((row) => !row.active).toSorted(compareDigestDesc);
        for (let i = initialWarmCount; i < settled.length; i++) {
          const row = settled[i]!;
          syncedUpdatedAt.set(
            threadKey({ environmentId: envId, threadId: row.id }),
            row.updatedAtKey,
          );
        }
      }
    }

    if (!isForeground) {
      inFlightCatchUp.clear();
      keptActive.clear();
      return new Map();
    }

    const target = get(openingThreadAtom);
    let pausedEnvironment: EnvironmentId | undefined;
    if (target !== null && environmentIds.includes(target.environmentId)) {
      const atom = input.stateAtom(target.environmentId, target.threadId);
      const state = get.once(atom);
      if (!isDetailLive(state) && !isDetailTerminalOrLiveSettled(state)) {
        pausedEnvironment = target.environmentId;
        get.subscribe(atom, (next) => {
          if (isDetailLive(next) || isDetailTerminalOrLiveSettled(next)) get.refreshSelf();
        });
      }
    }

    const mountedMap = new Map<EnvironmentId, Set<ThreadId>>();
    const nextKeptActive = new Map<EnvironmentId, Set<ThreadId>>();
    const activeKeys = new Set<string>();
    const dirtyCandidates: DirtyCandidate<E>[] = [];

    for (const envId of environmentIds) {
      const rows = envRows.get(envId) ?? [];
      const rowById = new Map<ThreadId, ShellDigestRow>();
      for (const row of rows) rowById.set(row.id, row);

      const envMounted = new Set<ThreadId>();
      const envActive = new Set<ThreadId>();

      // Keep established streams, but don't start eight cold snapshots ahead of an open chat.
      const previous = keptActive.get(envId);
      const activeRows = rows.filter((row) => row.active).sort((a, b) => {
        const retained = Number(previous?.has(b.id) ?? false) - Number(previous?.has(a.id) ?? false);
        return retained || compareDigestDesc(a, b);
      });
      let opening = 0;
      for (const row of activeRows) {
        if (envActive.size >= maxActiveMounts) break;
        if ((envId === pausedEnvironment || opening >= 2) && !previous?.has(row.id)) break;
        const key = threadKey({ environmentId: envId, threadId: row.id });
        const atom = input.stateAtom(envId, row.id);
        const detail = get.once(atom);
        if (isDetailLive(detail)) {
          syncedUpdatedAt.set(key, row.updatedAtKey);
        } else if (!isDetailTerminalOrLiveSettled(detail)) {
          opening++;
          get.subscribe(atom, (state) => {
            if (isDetailLive(state) || isDetailTerminalOrLiveSettled(state)) get.refreshSelf();
          });
        }
        inFlightCatchUp.delete(key);
        envActive.add(row.id);
        envMounted.add(row.id);
        activeKeys.add(key);
      }

      for (const threadId of keptActive.get(envId) ?? []) {
        if (envActive.has(threadId)) continue;
        const row = rowById.get(threadId);
        if (!row) continue;
        const key = threadKey({ environmentId: envId, threadId });
        const atom = input.stateAtom(envId, threadId);
        if (isDetailTerminalOrLiveSettled(get.once(atom))) {
          syncedUpdatedAt.set(key, row.updatedAtKey);
          continue;
        }
        envActive.add(threadId);
        envMounted.add(threadId);
        activeKeys.add(key);
        get.subscribe(atom, (state) => {
          if (isDetailTerminalOrLiveSettled(state)) get.refreshSelf();
        });
      }

      for (const threadId of envActive) {
        get.mount(input.stateAtom(envId, threadId));
      }
      if (envActive.size > 0) nextKeptActive.set(envId, envActive);
      mountedMap.set(envId, envMounted);

      for (const row of rows) {
        if (row.active) continue;
        const key = threadKey({ environmentId: envId, threadId: row.id });
        if (activeKeys.has(key)) continue;
        if (envId === pausedEnvironment && !inFlightCatchUp.has(key)) continue;
        if (syncedUpdatedAt.get(key) === row.updatedAtKey) continue;

        const atom = input.stateAtom(envId, row.id);
        if (inFlightCatchUp.get(key) === row.updatedAtKey) {
          if (isDetailTerminalOrLiveSettled(get.once(atom))) {
            syncedUpdatedAt.set(key, row.updatedAtKey);
            inFlightCatchUp.delete(key);
            continue;
          }
        }
        dirtyCandidates.push({ envId, row, key, atom });
      }
    }

    keptActive.clear();
    for (const [envId, set] of nextKeptActive) keptActive.set(envId, set);

    dirtyCandidates.sort((a, b) => {
      const aInFlight = inFlightCatchUp.has(a.key) ? 1 : 0;
      const bInFlight = inFlightCatchUp.has(b.key) ? 1 : 0;
      if (aInFlight !== bInFlight) return bInFlight - aInFlight;
      return compareDigestDesc(a.row, b.row);
    });

    const nextInFlight = new Map<string, string>();
    for (const candidate of dirtyCandidates) {
      if (nextInFlight.size >= maxConcurrentCatchUp) break;
      const alreadyInFlight = inFlightCatchUp.has(candidate.key);
      if (!alreadyInFlight && isDetailTerminalOrLiveSettled(get.once(candidate.atom))) {
        syncedUpdatedAt.set(candidate.key, candidate.row.updatedAtKey);
        continue;
      }
      nextInFlight.set(candidate.key, candidate.row.updatedAtKey);
      const envMounted = mountedMap.get(candidate.envId) ?? new Set<ThreadId>();
      envMounted.add(candidate.row.id);
      mountedMap.set(candidate.envId, envMounted);
      get.mount(candidate.atom);
      get.subscribe(candidate.atom, (state) => {
        if (isDetailTerminalOrLiveSettled(state)) get.refreshSelf();
      });
    }

    inFlightCatchUp.clear();
    for (const [key, updatedAt] of nextInFlight) inFlightCatchUp.set(key, updatedAt);

    return mountedMap;
  }).pipe(Atom.withLabel("foreground-thread-sync"));
}
