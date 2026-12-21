import * as NodeAssert from "node:assert/strict";
import * as NodeFS from "node:fs";
import * as NodeModule from "node:module";
import * as NodePath from "node:path";
import * as C from "../../../../packages/contracts/src/index.ts";
import {
  applyThreadStreamItem,
  applyThreadHistoryPage,
} from "../../../../packages/client-runtime/src/state/threadStream.ts";

const require = NodeModule.createRequire(NodePath.resolve("package.json"));
const S = await import(require.resolve("effect/Schema"));
const input = JSON.parse(NodeFS.readFileSync(0, "utf8"));
const decode = (schema) => S.decodeUnknownSync(S.toCodecJson(schema));
const stream = decode(C.OrchestrationV2ThreadStreamItem);
const projection = S.toCodecJson(C.OrchestrationV2ThreadProjection);
const empty = { projection: null, sequence: 0, partial: null, historyCursor: null };
const start = (value) => applyThreadStreamItem(empty, stream(value));
function check(state, done) {
  const p = S.encodeSync(projection)(state.projection);
  NodeAssert.deepEqual(
    p.nodes.map((n) => [n.kind, n.id]),
    [["subagent", "native"]],
  );
  NodeAssert.equal(p.subagents.length, 1);
  const cards = p.turnItems.filter((row) => row.type === "subagent");
  NodeAssert.equal(cards.length, 1);
  NodeAssert.deepEqual(
    p.visibleTurnItems.map((r) => r.item).filter((row) => row.type === "subagent"),
    cards,
  );
  NodeAssert.equal(cards[0].subagentId, p.subagents[0].id);
  NodeAssert.equal(p.subagents[0].nativeTaskRef, null);
  for (const row of [p.subagents[0], cards[0]]) {
    NodeAssert.equal(row.origin, "provider_native");
    NodeAssert.equal(row.childThreadId, null);
    NodeAssert.equal(row.providerThreadId, null);
    NodeAssert.equal(row.canStop, done ? undefined : true);
    NodeAssert.equal(row.background, true);
    NodeAssert.equal(row.title, "Inspect");
    NodeAssert.equal(row.prompt, "Read the sample");
    NodeAssert.equal(row.progress, "Reading");
    NodeAssert.equal(row.activitySteps?.length, done ? 2 : 1);
    for (const [index, step] of row.activitySteps.entries()) {
      NodeAssert.ok(Number.isFinite(Date.parse(step.at)));
      NodeAssert.deepEqual(step, {
        seq: index + 1,
        callOrdinal: 1,
        detail: index
          ? { output: "sample preview", truncated: true }
          : { filePath: "sample.txt", offset: 0, limit: 5 },
        at: step.at,
        kind: "tool",
        label: "Read",
        status: index ? "completed" : "running",
      });
    }
    NodeAssert.equal(row.result, done ? "Sample valid" : null);
    NodeAssert.equal(row.status, done ? "completed" : "running");
    const source = done ? input.full.projection.subagents[0] : input.stream[1].event.payload;
    for (const key of ["startedAt", "completedAt", "updatedAt"]) {
      NodeAssert.equal(row[key], source[key] === null ? null : new Date(source[key]).toISOString());
    }
  }
}
const events = input.stream.map(stream);
NodeAssert.deepEqual(
  events.map((e) => e.event?.type),
  Array.from({ length: 2 }, () => ["node.updated", "subagent.updated", "turn-item.updated"]).flat(),
);
check(start(input.full), true);
check(start(input.bounded), true);
const running = start(input.running);
check(running, false);
check(events.slice(0, 3).reduce(applyThreadStreamItem, start(input.initial)), false);
check(events.reduce(applyThreadStreamItem, running), true);
const page = decode(C.OrchestrationV2ThreadHistoryPage)(input.page);
NodeAssert.equal(page.subagents.length, 1);
const beforePage = start(input.window);
NodeAssert.ok(beforePage.historyCursor);
NodeAssert.equal(beforePage.projection.subagents.length, 0);
check(applyThreadHistoryPage(beforePage, beforePage.historyCursor, page), true);

// Before canStop, both client codecs ignored unknown keys on the same structures.
const legacy = (schema) =>
  decode(
    schema.mapFields(
      ({ canStop: _stop, background: _background, activitySteps: _steps, ...fields }) => fields,
    ),
  );
const legacyCard = C.OrchestrationV2TurnItem.members.find((member) => member.fields?.subagentId);
for (const [schema, index] of [
  [C.OrchestrationV2Subagent, 1],
  [legacyCard, 2],
]) {
  const decoded = legacy(schema)(input.stream[index].event.payload);
  NodeAssert.equal(decoded.canStop, undefined);
  NodeAssert.equal(decoded.background, undefined);
  NodeAssert.equal(decoded.activitySteps, undefined);
  NodeAssert.equal(decoded.childThreadId, null);
  NodeAssert.equal(decoded.progress, "Reading");
  NodeAssert.equal(decoded.prompt, "Read the sample");
}

// A resumed stream can omit bodies already received, not progress or the null task link.
const delta = structuredClone(input.stream.slice(3));
for (const { event } of delta.slice(1)) {
  delete event.payload.progress;
  event.payload.prompt = "";
  event.payload.promptOmitted = true;
}
delta[2].event.payload.result = null;
delta[2].event.payload.resultOmitted = true;
check(delta.map(stream).reduce(applyThreadStreamItem, running), true);
const json = decode(C.OrchestrationV2ThreadProjectionJson)(input.full.projection);
NodeAssert.equal(json.subagents[0].canStop, undefined);
NodeAssert.equal(json.turnItems[0].canStop, undefined);
NodeAssert.equal(json.turnItems[0].background, true);
NodeAssert.equal(json.subagents[0].background, true);
for (const row of input.stream) {
  const event = decode(C.OrchestrationV2DomainEventJson)(row.event);
  if (event.type !== "node.updated")
    NodeAssert.equal(event.payload.canStop, row.event.payload.canStop);
}

// A task can finish after an older page was requested but before its card is inserted.
const stale = structuredClone(input.full.projection.visibleTurnItems[0]);
stale.item = { ...input.stream[2].event.payload, updatedAt: "2025-01-01T00:00:00.000Z" };
const oldPage = decode(C.OrchestrationV2ThreadHistoryPage)({
  snapshotSequence: 1,
  items: [stale],
  subagents: [input.stream[1].event.payload],
  nextCursor: null,
  hasMoreHistory: false,
});
const complete = start(input.full);
const held = {
  ...beforePage,
  projection: { ...beforePage.projection, subagents: complete.projection.subagents },
};
check(applyThreadHistoryPage(held, held.historyCursor, oldPage), true);

// A marked card with a reused provider id must not recover an unrelated run's text.
const unrelated = structuredClone(delta[2]);
unrelated.event.payload.runId = "other-run";
const other = applyThreadStreamItem(running, stream(unrelated)).projection.turnItems[0];
NodeAssert.equal(other.prompt, "");
NodeAssert.equal(other.result, null);
NodeAssert.equal(other.progress, undefined);
