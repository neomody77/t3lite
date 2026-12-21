import { PluginId, type EnvironmentId } from "@t3tools/contracts";
import { useAtomValue } from "@effect/atom-react";
import { useEffect, useRef, useState } from "react";

import { useDebouncedValue } from "../../state/queries";
import { environmentServerConfigsAtom, serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";

export interface WikiSearchHit {
  readonly space: string;
  readonly spaceLabel: string;
  readonly path: string;
  readonly title: string;
  readonly tags: ReadonlyArray<string>;
  readonly snippet: string;
}

const CACHE_TTL_MS = 15_000;
const WIKI_PLUGIN_ID = PluginId.make("wiki");
const EMPTY_HITS: ReadonlyArray<WikiSearchHit> = [];
const wikiSearchCache = new Map<string, { at: number; hits: ReadonlyArray<WikiSearchHit> }>();

function parseWikiHits(result: unknown): WikiSearchHit[] {
  if (!result || typeof result !== "object") return [];
  const rawResults = (result as Record<string, unknown>).results;
  if (!Array.isArray(rawResults)) return [];
  const out: WikiSearchHit[] = [];
  for (const raw of rawResults) {
    if (!raw || typeof raw !== "object") continue;
    const item = raw as Record<string, unknown>;
    const space = typeof item.space === "string" && item.space.trim() ? item.space.trim() : "global";
    const path = typeof item.path === "string" ? item.path.trim() : "";
    if (!path) continue;
    const title = typeof item.title === "string" && item.title.trim() ? item.title.trim() : path;
    const spaceLabel =
      typeof item.spaceLabel === "string" && item.spaceLabel.trim()
        ? item.spaceLabel.trim()
        : space === "global"
          ? "Global Wiki"
          : space;
    const tags = Array.isArray(item.tags)
      ? item.tags.filter((tag): tag is string => typeof tag === "string")
      : [];
    const snippet = typeof item.snippet === "string" ? item.snippet : "";
    out.push({ space, spaceLabel, path, title, tags, snippet });
  }
  return out;
}

export function useComposerWikiSearch(input: {
  readonly environmentId: EnvironmentId | null;
  readonly query: string | null;
}): {
  readonly entries: ReadonlyArray<WikiSearchHit>;
  readonly isLoading: boolean;
} {
  const configs = useAtomValue(environmentServerConfigsAtom);
  const callPlugin = useAtomCommand(serverEnvironment.callPlugin, { reportFailure: false });
  const envId = input.environmentId;
  const wikiEnabled = Boolean(
    envId &&
      configs.get(envId)?.plugins?.some((plugin) => plugin.id === "wiki" && plugin.enabled),
  );
  const active = wikiEnabled && envId !== null && input.query !== null;
  const trimmedQuery = input.query?.trim() ?? "";
  const debouncedQuery = useDebouncedValue(active ? trimmedQuery : "", 120);
  const reqSeqRef = useRef(0);
  const [state, setState] = useState<{
    key: string;
    entries: ReadonlyArray<WikiSearchHit>;
    loading: boolean;
  }>({ key: "", entries: EMPTY_HITS, loading: false });

  useEffect(() => {
    if (!active || envId === null) return;
    const cacheKey = `${envId}\u0000${debouncedQuery}`;
    const cached = wikiSearchCache.get(cacheKey);
    if (cached && Date.now() - cached.at < CACHE_TTL_MS) {
      setState({ key: cacheKey, entries: cached.hits, loading: false });
      return;
    }
    const seq = ++reqSeqRef.current;
    setState((prev) => ({
      key: cacheKey,
      entries: prev.entries,
      loading: true,
    }));
    void callPlugin({
      environmentId: envId,
      input: {
        pluginId: WIKI_PLUGIN_ID,
        method: "wiki.search",
        params: { query: debouncedQuery, limit: 8 },
      },
    }).then((result) => {
      if (seq !== reqSeqRef.current) return;
      if (result._tag === "Success") {
        const hits = parseWikiHits(result.value.result);
        wikiSearchCache.set(cacheKey, { at: Date.now(), hits });
        setState({ key: cacheKey, entries: hits, loading: false });
      } else {
        setState({ key: cacheKey, entries: EMPTY_HITS, loading: false });
      }
    });
  }, [active, callPlugin, debouncedQuery, envId]);

  if (!active || envId === null) {
    return { entries: EMPTY_HITS, isLoading: false };
  }
  const currentKey = `${envId}\u0000${debouncedQuery}`;
  return {
    entries: state.entries,
    isLoading: state.key !== currentKey || state.loading || debouncedQuery !== trimmedQuery,
  };
}
