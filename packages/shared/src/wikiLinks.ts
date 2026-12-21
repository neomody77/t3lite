import { fileBasename } from "./path.ts";

export const WIKI_LINK_PROTOCOL = "t3-wiki";
const WIKI_LINK_PREFIX = `${WIKI_LINK_PROTOCOL}://`;
const MAX_LABEL_CHARS = 200;
const WIKI_LINK_PATTERN = /\[([^[\]\n]{1,512})\]\((?:<(t3-wiki:\/\/[^\s<>]+)>|(t3-wiki:\/\/[^\s>)]+))\)/g;

export interface WikiLink {
  readonly space: string;
  readonly path: string;
}

export interface WikiLinkOccurrence extends WikiLink {
  readonly label: string;
  readonly source: string;
  readonly start: number;
  readonly end: number;
}

function encodeLinkComponent(value: string): string {
  return encodeURIComponent(value).replace(/[()]/g, (ch) =>
    `%${ch.charCodeAt(0).toString(16).toUpperCase()}`,
  );
}

function sanitizeWikiLinkLabel(raw: string, fallbackPath: string): string {
  const fallback = fileBasename(fallbackPath).replace(/\.(md|markdown)$/i, "") || fallbackPath;
  const base = raw.trim() || fallback;
  const cleaned = base
    .replace(/[\r\n[\]\\]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
  if (!cleaned) return fallback;
  if (cleaned.length <= MAX_LABEL_CHARS) return cleaned;
  let end = MAX_LABEL_CHARS;
  const before = cleaned.charCodeAt(end - 1);
  const after = cleaned.charCodeAt(end);
  if (before >= 0xd800 && before <= 0xdbff && after >= 0xdc00 && after <= 0xdfff) {
    end -= 1;
  }
  return cleaned.slice(0, end).trim() || fallback;
}

export function formatWikiLinkHref(link: WikiLink): string {
  const space = link.space.trim() || "global";
  const path = link.path.replace(/\\/g, "/").replace(/^\/+/, "");
  const encodedSpace = encodeLinkComponent(space);
  const encodedPath = path
    .split("/")
    .filter(Boolean)
    .map(encodeLinkComponent)
    .join("/");
  return `${WIKI_LINK_PREFIX}${encodedSpace}/${encodedPath}`;
}

export function parseWikiLinkHref(href: string): WikiLink | null {
  let candidate = href.trim();
  if (candidate.startsWith("<") && candidate.endsWith(">")) {
    candidate = candidate.slice(1, -1).trim();
  }
  if (!candidate.startsWith(WIKI_LINK_PREFIX)) return null;
  const rest = candidate.slice(WIKI_LINK_PREFIX.length);
  const slash = rest.indexOf("/");
  if (slash <= 0 || slash === rest.length - 1) return null;
  const encodedSpace = rest.slice(0, slash);
  const encodedPath = rest.slice(slash + 1);
  let space: string;
  try {
    space = decodeURIComponent(encodedSpace);
  } catch {
    return null;
  }
  if (!space || space.includes("\0") || space.includes("/") || space.includes("\\")) return null;
  const rawSegments = encodedPath.split("/");
  const segments: string[] = [];
  for (const raw of rawSegments) {
    if (!raw) return null;
    let decoded: string;
    try {
      decoded = decodeURIComponent(raw);
    } catch {
      return null;
    }
    if (
      !decoded ||
      decoded === "." ||
      decoded === ".." ||
      decoded.includes("\0") ||
      decoded.includes("/") ||
      decoded.includes("\\")
    ) {
      return null;
    }
    segments.push(decoded);
  }
  if (segments.length === 0) return null;
  return { space, path: segments.join("/") };
}

export function serializeWikiLink(input: {
  readonly space: string;
  readonly path: string;
  readonly title?: string;
}): string {
  const label = sanitizeWikiLinkLabel(input.title ?? "", input.path);
  return `[${label}](${formatWikiLinkHref(input)})`;
}

export function collectWikiLinks(text: string): WikiLinkOccurrence[] {
  if (!text.includes(WIKI_LINK_PREFIX)) return [];
  const occurrences: WikiLinkOccurrence[] = [];
  for (const match of text.matchAll(WIKI_LINK_PATTERN)) {
    const rawHref = match[2] ?? match[3] ?? "";
    const parsed = parseWikiLinkHref(rawHref);
    if (!parsed) continue;
    const source = match[0];
    const start = match.index ?? 0;
    occurrences.push({
      ...parsed,
      label: match[1]!.trim() || parsed.path,
      source,
      start,
      end: start + source.length,
    });
  }
  return occurrences;
}
