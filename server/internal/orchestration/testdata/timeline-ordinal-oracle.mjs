import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
const require = createRequire(resolve(process.cwd(), "package.json"));
const Schema = await import(require.resolve("effect/Schema"));
const C = await import(pathToFileURL(resolve("../../packages/contracts/src/index.ts")));
const { applyOrchestrationV2ProjectionEvent } = await import(pathToFileURL(resolve("../../packages/client-runtime/src/state/orchestrationV2Projection.ts")));
const raw = JSON.parse(readFileSync(process.argv[2], "utf8"));
const decode = (schema, value) => Schema.decodeUnknownSync(Schema.toCodecJson(schema))(value);
const before = decode(C.OrchestrationV2ThreadProjection, raw.before);
const after = decode(C.OrchestrationV2ThreadProjection, raw.after);
const ids = (p) => p.visibleTurnItems.map((row) => row.sourceItemId);
let cached = before;
for (const value of raw.originalEvents) {
  const entry = decode(C.OrchestrationV2ThreadStreamItem, value);
  cached = applyOrchestrationV2ProjectionEvent(cached, entry.event);
}
assert.notDeepEqual(ids(cached), ids(after), "old Go events must reproduce the actual ordering defect");
for (const value of raw.repairEvents) {
  const entry = decode(C.OrchestrationV2ThreadStreamItem, value);
  cached = applyOrchestrationV2ProjectionEvent(cached, entry.event);
}
assert.deepEqual(ids(cached), ids(after), "repair must reposition the same already-cached item IDs");
const future = decode(C.OrchestrationV2ThreadStreamItem, raw.futureEvent);
cached = applyOrchestrationV2ProjectionEvent(cached, future.event);
assert.deepEqual(ids(cached), [...ids(after), future.event.payload.id]);
assert.deepEqual(cached.runs, before.runs);
assert.deepEqual(cached.providerThreads, before.providerThreads);
console.log(`Original codec/reducer: ${raw.repairEvents.length} repaired items; cached replay and fresh snapshot agree; future item stays last.`);
