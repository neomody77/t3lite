import { describe, expect, it } from "vite-plus/test";

import { archiveListStatus } from "./archiveListStatus";

describe("archive list status", () => {
  it.each([
    { groupCount: 0, isLoading: true, error: null, expected: "loading" },
    { groupCount: 0, isLoading: false, error: null, expected: "empty" },
    { groupCount: 0, isLoading: false, error: "Archive read failed", expected: "error" },
    { groupCount: 0, isLoading: true, error: "Archive read failed", expected: "error" },
    { groupCount: 0, isLoading: false, error: "", expected: "error" },
    { groupCount: 1, isLoading: false, error: null, expected: "content" },
    { groupCount: 1, isLoading: true, error: null, expected: "content" },
    { groupCount: 1, isLoading: false, error: "Refresh failed", expected: "content" },
    { groupCount: 1, isLoading: true, error: "Refresh failed", expected: "content" },
  ])("uses $expected with $groupCount groups, loading=$isLoading, error=$error", ({ expected, ...input }) => {
    expect(archiveListStatus(input)).toBe(expected);
  });
});
