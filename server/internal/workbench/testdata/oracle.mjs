import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
const require = createRequire(resolve(process.cwd(), "package.json"));
const Schema = await import(require.resolve("effect/Schema"));
const RpcSchema = await import(require.resolve("effect/rpc/RpcSchema"));
const C = await import(pathToFileURL(resolve("../../packages/contracts/src/index.ts")));
const fixtures = JSON.parse(readFileSync(process.argv[2], "utf8"));
const decode = (schema, wire) => {
  const codec = Schema.toCodecJson(schema);
  const value = Schema.decodeUnknownSync(codec)(wire);
  Schema.encodeSync(codec)(value);
  return value;
};
const methods = new Set();
const failures = [];
let successCount = 0;
let errorCount = 0;
for (const fixture of fixtures) {
  try {
    const rpc = C.WsRpcGroup.requests.get(fixture.method);
    assert.ok(rpc, "Method absent from real WsRpcGroup");
    const stream = RpcSchema.isStreamSchema(rpc.successSchema);
    assert.equal(stream, fixture.stream);
    decode(rpc.payloadSchema, fixture.payload);
    if (fixture.error !== null) {
      decode(stream ? Schema.Union([rpc.errorSchema, rpc.successSchema.error]) : rpc.errorSchema, fixture.error);
      errorCount++;
    } else {
      decode(stream ? rpc.successSchema.success : rpc.successSchema, fixture.value);
      successCount++;
    }
    methods.add(fixture.method);
  } catch (error) {
    failures.push(`${fixture.method}: ${error.message}`);
  }
}
const expected = [
  "projects.ensureScratch", "projects.createNew", "projects.createFromThread",
  "workspace.listFolders", "workspace.scanFolders", "workspace.taskFolder", "workspace.addTaskFolderRepository",
  "sourceControl.lookupRepository", "issues.linkedThreads", "pullRequests.linkedThreads", "worktreeSetup.cancel", "shell.openInEditor",
  "subscribeVcsStatus", "subscribeVcsBranch", "subscribeWorktreeSetup",
];
assert.ok(expected.every(method => methods.has(method)), "Missing workbench contract fixture coverage");
if (failures.length) throw Error(failures.join("\n"));
console.log(`TS WsRpcGroup workbench oracle: ${methods.size} methods, ${fixtures.length} fixtures, ${successCount} successes/chunks, ${errorCount} typed failures passed.`);
