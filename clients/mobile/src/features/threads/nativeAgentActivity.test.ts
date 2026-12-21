import { expect, it } from "vite-plus/test";
import { nativeAgentActivity } from "./nativeAgentActivity";

function tool(seq: number, status: "running" | "completed" | "failed", callOrdinal?: number) {
  return {
    seq,
    at: `t${seq}`,
    label: "Bash",
    kind: "tool" as const,
    status,
    ...(callOrdinal === undefined ? {} : { callOrdinal }),
  };
}

it("pairs same-name calls in reverse finish order and hides redundant counters", () => {
  const activitySteps = [
    tool(1, "running", 1),
    {
      seq: 2,
      at: "t2",
      label: "Bash · 1 tool uses",
      kind: "progress" as const,
      status: "info" as const,
    },
    tool(3, "running", 2),
    tool(4, "failed", 2),
    tool(5, "completed", 1),
  ];
  expect(nativeAgentActivity({ activitySteps }, true)).toMatchObject([
    { id: "step:1", at: "t1", endedAt: "t5", status: "completed" },
    { id: "step:3", at: "t3", endedAt: "t4", status: "failed" },
  ]);
});

it("renders old calls without making up timestamps or success", () => {
  expect(nativeAgentActivity({ progress: "Read\nBash" }, false)).toMatchObject([
    { label: "Read", at: "" },
    { label: "Bash", at: "" },
  ]);
  expect(
    nativeAgentActivity({ activitySteps: [tool(1, "running"), tool(2, "completed")] }, false),
  ).toMatchObject([{ at: "t1", endedAt: "t2" }]);
  expect(
    nativeAgentActivity({ activitySteps: [tool(3, "failed", 2), tool(4, "running", 3)] }, false),
  ).toMatchObject([{ status: "failed" }, { status: "info" }]);
});

it("does not invent durations for ambiguous parallel legacy calls", () => {
  const rows = nativeAgentActivity(
    {
      activitySteps: [
        tool(1, "running"),
        tool(2, "running"),
        tool(3, "completed"),
        tool(4, "failed"),
      ],
    },
    false,
  );
  expect(rows.every((row) => row.endedAt === undefined)).toBe(true);
});

it("enriches repeated starts and merges nonempty details per ordinal through completion", () => {
  const activitySteps = [
    { ...tool(1, "running", 1), detail: { command: "pwd", filePath: "src" } },
    { ...tool(2, "running", 2), detail: { command: "ls" } },
    { ...tool(3, "running", 1), detail: { command: "", offset: 0, limit: 5 } },
    { ...tool(4, "failed", 2), detail: { exitCode: 1, output: "error" } },
    { ...tool(5, "completed", 1), detail: { exitCode: 0, output: "dir", truncated: true } },
    { ...tool(6, "completed", 1), detail: { output: "", truncated: false } },
  ];
  expect(nativeAgentActivity({ activitySteps }, false)).toMatchObject([
    {
      id: "step:1",
      at: "t1",
      endedAt: "t5",
      status: "completed",
      detail: {
        command: "pwd",
        filePath: "src",
        offset: 0,
        limit: 5,
        output: "dir",
        exitCode: 0,
        truncated: true,
      },
    },
    {
      id: "step:2",
      at: "t2",
      endedAt: "t4",
      status: "failed",
      detail: { command: "ls", output: "error", exitCode: 1 },
    },
  ]);
});

it("keeps only the latest cumulative status alongside genuine updates in both formats", () => {
  const lines = [
    "Read · 4 tool uses",
    "Tool · 5 tool uses",
    "Reviewing changes",
    "Write · 6 tool uses",
    "Bash · 7 tool uses",
    "Done",
  ];
  const activitySteps = lines.map((label, seq) => ({
    label,
    seq: seq + 1,
    at: String(seq),
    kind: "progress" as const,
    status: "info" as const,
  }));
  for (const snapshot of [{ activitySteps }, { progress: lines.join("\n") }]) {
    expect(nativeAgentActivity(snapshot, false).map((r) => r.label)).toEqual([
      "Reviewing changes",
      "Bash · 7 tool uses",
      "Done",
    ]);
  }
});

it("does not resurrect a stale counter when the latest update matches a real call", () => {
  const activitySteps = [
    {
      seq: 1,
      kind: "progress" as const,
      label: "Task progress · 2 tool uses",
      status: "info" as const,
      at: "t1",
    },
    tool(2, "running", 1),
    {
      seq: 3,
      kind: "progress" as const,
      label: "Bash · 3 tool uses",
      status: "info" as const,
      at: "t3",
    },
  ];
  expect(nativeAgentActivity({ activitySteps }, true).map((row) => row.label)).toEqual(["Bash"]);
});
