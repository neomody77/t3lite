import type { OrchestrationV2Subagent } from "@t3tools/contracts";

type Step = NonNullable<OrchestrationV2Subagent["activitySteps"]>[number];
export type NativeAgentActivity = Pick<Step, "label" | "kind" | "status" | "at" | "detail"> & {
  readonly id: string;
  readonly endedAt?: string;
};

// A snapshot can repeat the start with more arguments, or send output alone at completion.
function mergeDetail(previous: Step["detail"], incoming: Step["detail"]): Pick<Step, "detail"> {
  const fields = Object.entries(incoming ?? {}).filter(([, value]) =>
    typeof value === "string" ? value.trim() !== "" : value !== undefined && value !== false,
  );
  const detail: NonNullable<Step["detail"]> = { ...previous, ...Object.fromEntries(fields) };
  return Object.keys(detail).length ? { detail } : {};
}

export function visibleAgentDetail({ label, detail }: NativeAgentActivity): Step["detail"] {
  if (!detail) return undefined;
  const visible = Object.entries(detail).filter(
    ([key, value]) =>
      key !== "truncated" &&
      (typeof value === "string"
        ? !!value.trim() && value.trim() !== label
        : typeof value === "number"),
  );
  return visible.length
    ? { ...Object.fromEntries(visible), ...(detail.truncated ? { truncated: true } : {}) }
    : undefined;
}

function collapseCounters(rows: NativeAgentActivity[]): NativeAgentActivity[] {
  const tools = new Set(rows.filter((row) => row.kind === "tool").map((row) => row.label));
  // Only a bare tool name followed by the CLI counter is a cumulative status.
  const counter = /^(?:[\w.:-]+|Task progress) · \d+ tool uses?$/;
  const latest = rows.findLast((row) => row.kind === "progress" && counter.test(row.label));
  return rows.filter((row) => {
    if (row.kind !== "progress" || row.detail) return true;
    if (counter.test(row.label) && row !== latest) return false;
    // Suppress redundant CLI heartbeats only after choosing the newest counter.
    return !tools.has(row.label.replace(/ · \d+(?: tool uses?|s)$/, ""));
  });
}

/** Project the bounded event tail into calls, preserving start order, not finish order. */
export function nativeAgentActivity(
  agent: Pick<OrchestrationV2Subagent, "activitySteps" | "progress">,
  active: boolean,
): NativeAgentActivity[] {
  const steps = agent.activitySteps ?? [];
  if (!steps.length) {
    return collapseCounters(
      (agent.progress ?? "").split("\n").flatMap((line, index) =>
        line.trim()
          ? [
              {
                id: `legacy:${index}`,
                kind: "progress",
                label: line.trim(),
                at: "",
                status: "info",
              },
            ]
          : [],
      ),
    );
  }
  const rows: NativeAgentActivity[] = [];
  const calls = new Map<number, number>();
  const legacy = new Map<string, number[]>();
  for (const { seq, callOrdinal, kind, label, at, status, detail } of steps) {
    const last = rows.at(-1);
    if (kind === "tool" && callOrdinal !== undefined) {
      const index = calls.get(callOrdinal);
      if (index !== undefined) {
        const start = rows[index]!;
        const finished = status === "completed" || status === "failed";
        rows[index] = {
          ...start,
          ...mergeDetail(start.detail, detail),
          ...(finished && start.status === "running" ? { status, endedAt: at } : {}),
        };
        continue;
      }
      calls.set(callOrdinal, rows.length);
    } else if (kind === "tool" && (status === "completed" || status === "failed")) {
      // Never guess which of several parallel calls finished on older servers.
      const pending = legacy.get(label);
      const index = pending?.length === 1 ? pending[0] : undefined;
      if (pending && pending.length > 1) pending.fill(-1);
      pending?.pop();
      const start = index === undefined ? undefined : rows[index];
      if (index !== undefined && start?.status === "running") {
        rows[index] = { ...start, ...mergeDetail(start.detail, detail), status, endedAt: at };
        continue;
      }
    }
    if (kind === "progress" && last?.kind === kind && last.label === label) continue;
    if (kind === "tool" && status === "running" && callOrdinal === undefined) {
      legacy.set(label, [...(legacy.get(label) ?? []), rows.length]);
    }
    rows.push({ id: `step:${seq}`, at, label, kind, status, ...mergeDetail(undefined, detail) });
  }
  // Missing an end event does not imply a successful tool call.
  const visible = collapseCounters(rows);
  return active
    ? visible
    : visible.map((row) => (row.status === "running" ? { ...row, status: "info" } : row));
}
