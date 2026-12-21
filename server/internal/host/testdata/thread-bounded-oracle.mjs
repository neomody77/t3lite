import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const require = createRequire(resolve(process.cwd(), 'package.json'));
const Schema = await import(require.resolve('effect/Schema'));
const C = await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const boundedShared = await import(
  pathToFileURL(resolve('../../packages/shared/src/orchestrationV2BoundedSnapshot.ts'))
);
const historyMerge = await import(
  pathToFileURL(resolve('../../packages/client-runtime/src/state/threadHistoryMerge.ts'))
);

const fixture = JSON.parse(readFileSync(process.argv[2], 'utf8'));
const decode = (schema) => Schema.decodeUnknownSync(Schema.toCodecJson(schema));
const decodeBounded = decode(C.OrchestrationV2ThreadBoundedSnapshot);
const decodeHistoryPage = decode(C.OrchestrationV2ThreadHistoryPage);
const decodeStreamItem = decode(C.OrchestrationV2ThreadStreamItem);

const bounded = decodeBounded(fixture.bounded);
assert.equal(bounded.hasMoreHistory, true, 'bounded snapshot should report hasMoreHistory');
assert.ok(bounded.historyCursor, 'bounded snapshot should include historyCursor');

let projection = boundedShared.boundedSnapshotProjection(bounded);
const pageSnapshots = [];
for (const rawPage of fixture.pages) {
  const page = decodeHistoryPage(rawPage);
  pageSnapshots.push(page);
  projection = historyMerge.mergeOlderHistoryIntoProjection(projection, page.items);
  if (page.subagents) {
    projection = historyMerge.mergeOlderSubagentsIntoProjection(projection, page.subagents);
  }
}
assert.equal(pageSnapshots.at(-1).hasMoreHistory, false, 'final history page must exhaust history');

if (fixture.conversationPage) {
  const conversationPage = decodeHistoryPage(fixture.conversationPage);
  assert.ok(conversationPage.items.length > 0, 'conversation history view should return items');
}

if (fixture.workPage && fixture.workAnchorId) {
  const workPage = decodeHistoryPage(fixture.workPage);
  const expanded = historyMerge.mergeOlderHistoryIntoProjection(projection, workPage.items, {
    anchorId: fixture.workAnchorId,
    nextCursor: workPage.nextCursor,
  });
  assert.ok(
    expanded.visibleTurnItems.some(
      (row) => row.item.type === 'dynamic_tool' && row.sourceItemId !== fixture.workAnchorId,
    ),
    'work page should expand deferred work items into projection',
  );
}

const strictUserTurns = projection.visibleTurnItems.filter(
  (row) =>
    row.item.type === 'user_message' &&
    row.item.inputIntent !== 'steer' &&
    row.item.inputIntent !== 'promoted_queued_to_steer',
);
assert.equal(
  strictUserTurns.length,
  fixture.expectedUserTurnCount,
  `expected ${fixture.expectedUserTurnCount} strict user turns after full history merge, got ${strictUserTurns.length}`,
);

const seenKeys = new Set();
let prevOrdinal = -1;
for (const row of projection.visibleTurnItems) {
  const key = `${row.sourceThreadId}:${row.sourceItemId}`;
  assert.ok(!seenKeys.has(key), `duplicate visibleTurnItem key ${key}`);
  seenKeys.add(key);
  assert.ok(row.item.ordinal >= prevOrdinal, 'merged visibleTurnItems must remain ordered by ordinal');
  prevOrdinal = row.item.ordinal;
}

assert.equal(fixture.wsColdItems.length, 2, 'cold WS chunk should batch snapshot + synchronized');
const wsColdSnapshot = decodeStreamItem(fixture.wsColdItems[0]);
const wsColdSync = decodeStreamItem(fixture.wsColdItems[1]);
assert.equal(wsColdSnapshot.kind, 'snapshot');
assert.equal(wsColdSync.kind, 'synchronized');
const wsColdProjection = boundedShared.boundedSnapshotProjection(wsColdSnapshot);
assert.equal(wsColdProjection.messages.length, boundedShared.boundedSnapshotProjection(bounded).messages.length);

assert.equal(fixture.wsOverflowItems.length, 2, 'overflow WS chunk should fall back to snapshot + synchronized');
assert.equal(decodeStreamItem(fixture.wsOverflowItems[0]).kind, 'snapshot');
assert.equal(decodeStreamItem(fixture.wsOverflowItems[1]).kind, 'synchronized');

assert.ok(fixture.wsResumeItems.length >= 2, 'resume WS chunk should include coalesced events + synchronized');
for (const rawItem of fixture.wsResumeItems) {
  decodeStreamItem(rawItem);
}
assert.equal(decodeStreamItem(fixture.wsResumeItems.at(-1)).kind, 'synchronized');

console.log('PASS strict @t3tools/contracts codecs, boundedSnapshotProjection, and mergeOlderHistoryIntoProjection');
