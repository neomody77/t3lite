import { useAtomValue } from "@effect/atom-react";
import type { EnvironmentId } from "@t3tools/contracts";
import { Atom, AsyncResult } from "effect/reactivity";
import { useEffect, useState } from "react";

import { filesystemEnvironment } from "~/state/filesystem";

const EMPTY_WATCH_ATOM = Atom.make(
  AsyncResult.initial<{
    readonly path: string;
    readonly revision: string;
    readonly changedPaths: ReadonlyArray<string>;
    readonly timestamp: string;
  }>(false),
);

const MAX_WATCHED_SUBDIRECTORIES = 64;
const SUBDIRECTORY_DEBOUNCE_MS = 250;

function normalizeSubdirectoriesKey(dirs: readonly string[]): string {
  const unique = new Set<string>();
  for (const dir of dirs) {
    const cleaned = dir.trim().replace(/\/+$/, "");
    if (!cleaned || cleaned === ".") continue;
    unique.add(cleaned);
    if (unique.size >= MAX_WATCHED_SUBDIRECTORIES) break;
  }
  return JSON.stringify([...unique].toSorted());
}

export interface DirectoryWatchState {
  readonly revision: string | null;
  readonly changedPaths: ReadonlyArray<string>;
  readonly lastUpdatedAt: string | null;
  readonly isWatching: boolean;
}

export function useDirectoryWatch(input: {
  readonly environmentId: EnvironmentId;
  readonly path: string;
  readonly subdirectories: readonly string[];
  readonly enabled: boolean;
}): DirectoryWatchState {
  const rawKey = normalizeSubdirectoriesKey(input.subdirectories);
  const [debouncedKey, setDebouncedKey] = useState(rawKey);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- debounces subdirectory subscription churn when expanding multiple folders rapidly
  useEffect(() => {
    if (rawKey === debouncedKey) return;
    const timer = setTimeout(() => setDebouncedKey(rawKey), SUBDIRECTORY_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [rawKey, debouncedKey]);

  const active = input.enabled && input.path.trim().length > 0;
  const subdirectories = JSON.parse(debouncedKey) as string[];
  const atom = active
    ? filesystemEnvironment.watchDirectory({
        environmentId: input.environmentId,
        input: {
          path: input.path,
          ...(subdirectories.length > 0 ? { subdirectories } : {}),
        },
      })
    : EMPTY_WATCH_ATOM;
  const result = useAtomValue(atom);
  if (!active || result._tag !== "Success") {
    return {
      revision: null,
      changedPaths: [],
      lastUpdatedAt: null,
      isWatching: false,
    };
  }
  return {
    revision: result.value.revision,
    changedPaths: result.value.changedPaths,
    lastUpdatedAt: result.value.timestamp,
    isWatching: true,
  };
}
