// Executed from apps/server; resolve exactly its installed Effect and contracts.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

process.setUncaughtExceptionCaptureCallback((error) => {
  console.error(error.message);
  process.exit(1);
});
const require = createRequire(resolve(process.cwd(), "package.json"));
const Schema = await import(require.resolve("effect/Schema"));
const C = await import(pathToFileURL(resolve("../../packages/contracts/src/index.ts")));
const { createOrchestrationV2TurnItemVisibility } = await import(
  pathToFileURL(resolve("../../packages/shared/src/orchestrationV2Timeline.ts"))
);
const input = JSON.parse(readFileSync(process.argv[2], "utf8"));
for (const project of input.projects) {
  Schema.decodeUnknownSync(Schema.toCodecJson(C.OrchestrationProjectShell))(project);
}
for (const projection of input.threads) {
  const decoded = Schema.decodeUnknownSync(Schema.toCodecJson(C.OrchestrationV2ThreadProjection))(
    projection,
  );
  const visible = createOrchestrationV2TurnItemVisibility({
    runs: decoded.runs,
    attempts: decoded.attempts,
    items: decoded.turnItems,
  });
  const local = decoded.turnItems.filter(visible).map((item) => item.id);
  assert.deepEqual(
    decoded.visibleTurnItems.filter((row) => row.visibility === "local").map((row) => row.item.id),
    local,
    "Go local visibility must match the actual shared TS visibility algorithm",
  );
  assert.ok(decoded.runs.every((run) => !["running", "starting", "preparing", "waiting", "queued"].includes(run.status)));
  assert.ok(decoded.providerSessions.every((session) => ["stopped", "error"].includes(session.status)));
}
console.log(`Decoded ${input.projects.length} projects and ${input.threads.length} full projections with current TS contracts.`);
