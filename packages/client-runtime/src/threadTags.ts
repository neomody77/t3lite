import { ThreadTag, type EnvironmentId } from "@t3tools/contracts";
import * as Option from "effect/Option";
import * as Schema from "effect/Schema";

const decodeTag = Schema.decodeUnknownOption(ThreadTag);

export function parseThreadTag(input: string): string | null {
  return Option.getOrNull(decodeTag(input));
}

/** # includes a label and -# excludes it; the remaining text is one exact label, including spaces. */
export function threadTagSearchQuery(query: string): string | null {
  const trimmed = query.trim();
  if (trimmed.startsWith("-#")) return trimmed.slice(2).trim();
  return trimmed.startsWith("#") ? trimmed.slice(1).trim() : null;
}

export function matchesThreadTagSearch(tags: readonly string[], query: string): boolean {
  const tag = threadTagSearchQuery(query);
  if (tag === null || tag.length === 0) return false;
  return query.trim().startsWith("-#") ? !tags.includes(tag) : tags.includes(tag);
}

export function knownThreadTags(
  threads: ReadonlyArray<{
    readonly environmentId: EnvironmentId;
    readonly tags: readonly string[];
  }>,
  environmentId: EnvironmentId,
): string[] {
  return [
    ...new Set(
      threads
        .filter((thread) => thread.environmentId === environmentId)
        .flatMap((thread) => thread.tags),
    ),
  ].sort();
}

export interface LabelFolderGroup<T> {
  readonly tag: string;
  readonly threads: readonly T[];
}

export function normalizeFolderTags(
  tags: ReadonlyArray<string> | null | undefined,
): ReadonlySet<string> {
  if (!tags || tags.length === 0) return new Set();
  const normalized = new Set<string>();
  for (const tag of tags) {
    const trimmed = tag.trim();
    if (trimmed !== "") normalized.add(trimmed);
  }
  return normalized;
}

function compareLabelTags(left: string, right: string): number {
  const cmp = left.localeCompare(right, undefined, { sensitivity: "base" });
  if (cmp !== 0) return cmp;
  return left < right ? -1 : left > right ? 1 : 0;
}

export function partitionThreadsByLabelFolders<T>(input: {
  readonly threads: readonly T[];
  readonly getEnvironmentId: (thread: T) => EnvironmentId;
  readonly getTags: (thread: T) => readonly string[];
  readonly folderTagsByEnvironment: ReadonlyMap<EnvironmentId, ReadonlySet<string>>;
}): {
  readonly ungrouped: readonly T[];
  readonly folders: readonly LabelFolderGroup<T>[];
  readonly foldedThreads: ReadonlySet<T>;
} {
  if (input.folderTagsByEnvironment.size === 0 || input.threads.length === 0) {
    return {
      ungrouped: input.threads,
      folders: [],
      foldedThreads: new Set(),
    };
  }
  const ungrouped: T[] = [];
  const foldedThreads = new Set<T>();
  const buckets = new Map<string, T[]>();
  for (const thread of input.threads) {
    const envFolders = input.folderTagsByEnvironment.get(input.getEnvironmentId(thread));
    if (!envFolders || envFolders.size === 0) {
      ungrouped.push(thread);
      continue;
    }
    const matching = new Set<string>();
    for (const tag of input.getTags(thread)) {
      if (envFolders.has(tag)) matching.add(tag);
    }
    if (matching.size === 0) {
      ungrouped.push(thread);
      continue;
    }
    foldedThreads.add(thread);
    for (const tag of matching) {
      let bucket = buckets.get(tag);
      if (!bucket) {
        bucket = [];
        buckets.set(tag, bucket);
      }
      bucket.push(thread);
    }
  }
  const folders = [...buckets.entries()]
    .sort(([left], [right]) => compareLabelTags(left, right))
    .map(([tag, threads]): LabelFolderGroup<T> => ({ tag, threads }));
  return { ungrouped, folders, foldedThreads };
}

export interface ThreadLabelSummary {
  readonly tag: string;
  readonly count: number;
  readonly isFolder: boolean;
}

export interface EnvironmentLabelCatalogEntry {
  readonly tag: string;
  readonly isFolder: boolean;
}

export interface ThreadLabelMenuChoice {
  readonly tag: string;
  readonly assigned: boolean;
  readonly isFolder: boolean;
}

function compareCatalogEntries(
  left: { readonly tag: string; readonly isFolder: boolean },
  right: { readonly tag: string; readonly isFolder: boolean },
): number {
  if (left.isFolder !== right.isFolder) return left.isFolder ? -1 : 1;
  return compareLabelTags(left.tag, right.tag);
}

export function buildEnvironmentLabelCatalog(input: {
  readonly knownTags: readonly string[];
  readonly folderTags: ReadonlySet<string>;
}): EnvironmentLabelCatalogEntry[] {
  const seen = new Map<string, boolean>();
  for (const tag of input.folderTags) {
    const trimmed = tag.trim();
    if (trimmed !== "") seen.set(trimmed, true);
  }
  for (const tag of input.knownTags) {
    const trimmed = tag.trim();
    if (trimmed !== "" && !seen.has(trimmed)) seen.set(trimmed, false);
  }
  return [...seen.entries()]
    .map(([tag, isFolder]): EnvironmentLabelCatalogEntry => ({ tag, isFolder }))
    .sort(compareCatalogEntries);
}

export function buildThreadLabelMenuChoices(input: {
  readonly threadTags: readonly string[];
  readonly catalog: readonly EnvironmentLabelCatalogEntry[];
  readonly folderTags?: ReadonlySet<string> | undefined;
}): ThreadLabelMenuChoice[] {
  const assignedSet = new Set(input.threadTags);
  const catalogMap = new Map<string, boolean>();
  for (const entry of input.catalog) {
    catalogMap.set(entry.tag, entry.isFolder);
  }
  for (const tag of assignedSet) {
    if (!catalogMap.has(tag)) {
      catalogMap.set(tag, input.folderTags?.has(tag) ?? false);
    }
  }
  return [...catalogMap.entries()]
    .map(
      ([tag, isFolder]): ThreadLabelMenuChoice => ({
        tag,
        assigned: assignedSet.has(tag),
        isFolder,
      }),
    )
    .sort(compareCatalogEntries);
}

export function summarizeThreadLabels(input: {
  readonly threads: ReadonlyArray<{
    readonly environmentId: EnvironmentId;
    readonly tags: readonly string[];
  }>;
  readonly folderTagsByEnvironment: ReadonlyMap<EnvironmentId, ReadonlySet<string>>;
}): ThreadLabelSummary[] {
  const counts = new Map<string, number>();
  const folderFlags = new Set<string>();
  for (const tags of input.folderTagsByEnvironment.values()) {
    for (const tag of tags) folderFlags.add(tag);
  }
  for (const thread of input.threads) {
    const seen = new Set<string>();
    for (const tag of thread.tags) {
      if (seen.has(tag)) continue;
      seen.add(tag);
      counts.set(tag, (counts.get(tag) ?? 0) + 1);
    }
  }
  return [...counts.entries()]
    .sort(([left], [right]) => compareLabelTags(left, right))
    .map(([tag, count]): ThreadLabelSummary => ({
      tag,
      count,
      isFolder: folderFlags.has(tag),
    }));
}
