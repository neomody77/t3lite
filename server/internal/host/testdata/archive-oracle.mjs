import assert from "node:assert/strict";
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const require = createRequire(resolve(process.cwd(), "package.json"));
const Schema = await import(require.resolve("effect/Schema"));
const C = await import(pathToFileURL(resolve("../../packages/contracts/src/index.ts")));
const fixture = JSON.parse(readFileSync(process.argv[2], "utf8"));
const schema = fixture.error ? C.OrchestrationV2GetShellSnapshotError : C.OrchestrationV2ArchivedShellSnapshot;
const codec = Schema.toCodecJson(schema);
const decode = Schema.decodeUnknownSync(codec);
const encode = Schema.encodeSync(codec);
const decoded = decode(fixture.error ?? fixture.snapshot);
const encoded = encode(decoded);
assert.deepEqual(encode(decode(encoded)), encoded);
if (fixture.snapshot) {
  assert.deepEqual(decoded.projects.map((p) => p.id), fixture.projectIds);
  assert.deepEqual(decoded.threads.map((t) => t.id), fixture.threadIds);
  assert.equal(decoded.schemaVersion, 2);
  assert.equal(decoded.snapshotSequence, fixture.snapshot.snapshotSequence);
  assert.ok(decoded.threads.every((t) => t.archivedAt !== null && t.deletedAt === null));
  for (const [threadId, projectId] of Object.entries(fixture.associations ?? {})) {
    assert.equal(decoded.threads.find((t) => t.id === threadId)?.projectId, projectId);
    assert.ok(decoded.projects.some((p) => p.id === projectId));
  }
  for (const key of ["projects", "threads", "schemaVersion", "snapshotSequence"]) {
    const missing = { ...fixture.snapshot };
    delete missing[key];
    assert.throws(() => decode(missing), `missing required ${key} accepted`);
  }
} else {
  assert.equal(decoded._tag, "OrchestrationV2GetShellSnapshotError");
  assert.ok(decoded.message.length > 0);
}
writeFileSync(process.argv[2] + ".oracle.json", JSON.stringify({ result: "PASS", schema: fixture.error ? "OrchestrationV2GetShellSnapshotError" : "OrchestrationV2ArchivedShellSnapshot", encoded }, null, 2));
console.log("Original archive codec decode / encode / stable roundtrip passed");
