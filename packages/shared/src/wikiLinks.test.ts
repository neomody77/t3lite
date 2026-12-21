import { describe, expect, it } from "vite-plus/test";

import {
  collectWikiLinks,
  formatWikiLinkHref,
  parseWikiLinkHref,
  serializeWikiLink,
} from "./wikiLinks.ts";

describe("wikiLinks", () => {
  it("formats and parses global and project space wiki links", () => {
    const globalHref = formatWikiLinkHref({ space: "global", path: "notes/guide.md" });
    expect(globalHref).toBe("t3-wiki://global/notes/guide.md");
    expect(parseWikiLinkHref(globalHref)).toEqual({ space: "global", path: "notes/guide.md" });

    const projectHref = formatWikiLinkHref({
      space: "project:p1:docs",
      path: "设计/架构 (v2).md",
    });
    expect(projectHref).toContain("t3-wiki://project%3Ap1%3Adocs/");
    expect(projectHref).not.toContain("(");
    expect(projectHref).not.toContain(")");
    expect(parseWikiLinkHref(projectHref)).toEqual({
      space: "project:p1:docs",
      path: "设计/架构 (v2).md",
    });
  });

  it("rejects traversal, empty parts, and malformed encoding", () => {
    expect(parseWikiLinkHref("t3-wiki://global/../secret.md")).toBeNull();
    expect(parseWikiLinkHref("t3-wiki://global/%2e%2e/secret.md")).toBeNull();
    expect(parseWikiLinkHref("t3-wiki://global/./secret.md")).toBeNull();
    expect(parseWikiLinkHref("t3-wiki://global/")).toBeNull();
    expect(parseWikiLinkHref("t3-wiki:///notes/a.md")).toBeNull();
    expect(parseWikiLinkHref("t3-wiki://global/notes//a.md")).toBeNull();
    expect(parseWikiLinkHref("t3-wiki://global/%E0%A4%A.md")).toBeNull();
    expect(parseWikiLinkHref("https://example.com/wiki/a.md")).toBeNull();
  });

  it("serializes and collects wiki links from text", () => {
    const link1 = serializeWikiLink({
      space: "global",
      path: "notes/peerlink.md",
      title: "Peerlink [v2] 总结",
    });
    expect(link1).toBe("[Peerlink v2 总结](t3-wiki://global/notes/peerlink.md)");
    const link2 = serializeWikiLink({
      space: "project:p1:docs",
      path: "arch/overview (draft).md",
    });
    const text = `Please check ${link1} and ${link2} before shipping.`;
    const found = collectWikiLinks(text);
    expect(found).toHaveLength(2);
    expect(found[0]).toMatchObject({
      space: "global",
      path: "notes/peerlink.md",
      label: "Peerlink v2 总结",
      source: link1,
    });
    expect(found[1]).toMatchObject({
      space: "project:p1:docs",
      path: "arch/overview (draft).md",
      label: "overview (draft)",
      source: link2,
    });
  });
});
