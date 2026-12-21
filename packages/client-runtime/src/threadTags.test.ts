import { EnvironmentId } from "@t3tools/contracts";
import { describe, expect, it } from "vite-plus/test";
import {
  buildEnvironmentLabelCatalog,
  buildThreadLabelMenuChoices,
  knownThreadTags,
  matchesThreadTagSearch,
  normalizeFolderTags,
  parseThreadTag,
  partitionThreadsByLabelFolders,
  summarizeThreadLabels,
  threadTagSearchQuery,
} from "./threadTags.ts";

describe("thread labels", () => {
  it.each([
    [" 待验收 ", "待验收"],
    ["Needs review", "Needs review"],
    ["x".repeat(64), "x".repeat(64)],
    ["x".repeat(65), null],
    [" ", null],
    ["review\nnext", null],
    ["review\u0000", null],
    ["review\tother", null],
  ])("validates labels with the wire contract (%j)", (input, expected) => {
    expect(parseThreadTag(input)).toBe(expected);
  });

  it("matches the whole label with exact case and supports spaces", () => {
    const tags = ["待验收", "Needs review"];
    expect(threadTagSearchQuery(" title search ")).toBeNull();
    expect(threadTagSearchQuery(" #Needs review ")).toBe("Needs review");
    for (const query of ["#待验收", " #Needs review "])
      expect(matchesThreadTagSearch(tags, query)).toBe(true);
    for (const query of ["#Needs", "#needs review", "#", "待验收", "#待验收 #other"])
      expect(matchesThreadTagSearch(tags, query)).toBe(false);
  });

  it("excludes the exact label while preserving other and unlabeled threads", () => {
    expect(threadTagSearchQuery(" -#Needs review ")).toBe("Needs review");
    expect(matchesThreadTagSearch(["待验收", "排障"], "-#排障")).toBe(false);
    expect(matchesThreadTagSearch(["待验收"], "-#排障")).toBe(true);
    expect(matchesThreadTagSearch([], "-#排障")).toBe(true);
    expect(matchesThreadTagSearch(["Needs review"], " -#Needs review ")).toBe(false);
    expect(matchesThreadTagSearch(["needs review"], "-#Needs review")).toBe(true);
    expect(matchesThreadTagSearch(["Needs review later"], "-#Needs review")).toBe(true);
    expect(matchesThreadTagSearch(["Needs review"], "-#Needs")).toBe(true);
    for (const tags of [[], ["排障"]]) {
      expect(matchesThreadTagSearch(tags, "-#")).toBe(false);
      expect(matchesThreadTagSearch(tags, " -# ")).toBe(false);
    }
    expect(threadTagSearchQuery("title -#排障")).toBeNull();
  });

  it("suggests only labels observed in the selected environment without folding case", () => {
    const local = EnvironmentId.make("local");
    const remote = EnvironmentId.make("remote");
    expect(
      knownThreadTags(
        [
          { environmentId: local, tags: ["待验收", "Review"] },
          { environmentId: local, tags: ["Review", "review"] },
          { environmentId: remote, tags: ["Remote only"] },
        ],
        local,
      ),
    ).toEqual(["Review", "review", "待验收"]);
  });

  it("folds matching threads into sorted folders per environment and preserves multi-tag visibility", () => {
    const envA = EnvironmentId.make("env-a");
    const envB = EnvironmentId.make("env-b");
    const t1 = { id: "1", environmentId: envA, tags: ["Notes", "Later"] };
    const t2 = { id: "2", environmentId: envA, tags: ["Notes", "Notes"] };
    const t3 = { id: "3", environmentId: envA, tags: ["Plain"] };
    const t4 = { id: "4", environmentId: envB, tags: ["Notes"] };
    const t5 = { id: "5", environmentId: envA, tags: [] as string[] };
    const folderTagsByEnvironment = new Map<EnvironmentId, ReadonlySet<string>>([
      [envA, normalizeFolderTags([" Notes ", "Later", ""])],
      [envB, normalizeFolderTags([])],
    ]);

    const emptyResult = partitionThreadsByLabelFolders({
      threads: [t1, t3],
      getEnvironmentId: (t) => t.environmentId,
      getTags: (t) => t.tags,
      folderTagsByEnvironment: new Map(),
    });
    expect(emptyResult.ungrouped).toEqual([t1, t3]);
    expect(emptyResult.folders).toEqual([]);
    expect(emptyResult.foldedThreads.size).toBe(0);

    const result = partitionThreadsByLabelFolders({
      threads: [t1, t2, t3, t4, t5],
      getEnvironmentId: (t) => t.environmentId,
      getTags: (t) => t.tags,
      folderTagsByEnvironment,
    });
    expect(result.ungrouped).toEqual([t3, t4, t5]);
    expect(result.foldedThreads).toEqual(new Set([t1, t2]));
    expect(result.folders.map((folder) => [folder.tag, folder.threads.map((t) => t.id)])).toEqual([
      ["Later", ["1"]],
      ["Notes", ["1", "2"]],
    ]);

    expect(
      summarizeThreadLabels({
        threads: [t1, t2, t3, t4],
        folderTagsByEnvironment,
      }),
    ).toEqual([
      { tag: "Later", count: 1, isFolder: true },
      { tag: "Notes", count: 3, isFolder: true },
      { tag: "Plain", count: 1, isFolder: false },
    ]);
  });

  it("builds sorted label catalogs and per-thread menu choices with folders first", () => {
    const folderTags = normalizeFolderTags(["Notes", "Later"]);
    const catalog = buildEnvironmentLabelCatalog({
      knownTags: ["zeta", "alpha", "Notes"],
      folderTags,
    });
    expect(catalog).toEqual([
      { tag: "Later", isFolder: true },
      { tag: "Notes", isFolder: true },
      { tag: "alpha", isFolder: false },
      { tag: "zeta", isFolder: false },
    ]);

    const choices = buildThreadLabelMenuChoices({
      threadTags: ["alpha", "OnlyOnThread"],
      catalog,
      folderTags,
    });
    expect(choices).toEqual([
      { tag: "Later", assigned: false, isFolder: true },
      { tag: "Notes", assigned: false, isFolder: true },
      { tag: "alpha", assigned: true, isFolder: false },
      { tag: "OnlyOnThread", assigned: true, isFolder: false },
      { tag: "zeta", assigned: false, isFolder: false },
    ]);
  });
});
