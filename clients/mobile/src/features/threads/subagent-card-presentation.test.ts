import * as DateTime from "effect/DateTime";
import { describe, expect, it } from "vite-plus/test";
import { subagentCardElapsed, subagentCardState } from "./subagent-card-presentation";

describe("subagent card", () => {
  const start = DateTime.makeUnsafe("2026-09-21T12:00:00Z");
  const end = DateTime.makeUnsafe("2026-09-21T12:01:00Z");
  const later = DateTime.makeUnsafe("2026-09-21T12:02:00Z");
  const done = { status: "completed" as const, startedAt: start, completedAt: end };

  it("keeps multiline activity and results across live updates and older history pages", () => {
    const running = {
      ...done,
      title: "Read",
      prompt: "Inspect",
      progress: "Read\nSearch",
      status: "running" as const,
      updatedAt: start,
      completedAt: null,
      result: null,
      canStop: true,
    };
    const finished = {
      ...running,
      ...done,
      title: "Report",
      updatedAt: end,
      progress: "Read\nSearch\nWrite",
      result: "line 1\nline 2",
      canStop: false,
    };
    expect(subagentCardState(running, finished)).toEqual(finished);
    expect(subagentCardState(finished, running)).toEqual(finished);
    expect(subagentCardState(finished)).toEqual(finished);
    expect(subagentCardState(finished, { ...running, updatedAt: later })).toMatchObject({
      status: "running",
      completedAt: null,
      result: null,
    });
  });

  it("counts live work but never uses a settled agent's age as its duration", () => {
    const unfinished = { ...done, completedAt: null };
    expect(subagentCardElapsed([unfinished], DateTime.toEpochMillis(later))).toBeNull();
    expect(
      subagentCardElapsed([{ ...unfinished, status: "running" }], DateTime.toEpochMillis(later)),
    ).toBe("2m 0s");
    expect(
      subagentCardElapsed([{ ...unfinished, status: "idle" }], DateTime.toEpochMillis(later)),
    ).toBeNull();
    expect(
      subagentCardElapsed([{ ...done, startedAt: null }], DateTime.toEpochMillis(later)),
    ).toBeNull();
  });
});
