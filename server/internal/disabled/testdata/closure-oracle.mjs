// Pure contracts/source oracle; run from apps/server. No service is started.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
const require = createRequire(resolve(process.cwd(), "package.json"));
const Schema = await import(require.resolve("effect/Schema"));
const Rpc = await import(require.resolve("effect/rpc/Rpc"));
const RpcSchema = await import(require.resolve("effect/rpc/RpcSchema"));
const C = await import(pathToFileURL(resolve("../../packages/contracts/src/index.ts")));
const fixtures = JSON.parse(readFileSync(process.argv[2], "utf8"));
const roundtrip = (schema, wire) => {
  const codec = Schema.toCodecJson(schema);
  return Schema.encodeSync(codec)(Schema.decodeUnknownSync(codec)(wire));
};
const encode = (schema, value) => Schema.encodeSync(Schema.toCodecJson(schema))(value);
const methods = [
  "cloud.getRelayClientStatus", "cloud.installRelayClient",
  "sourceControl.cloneRepository", "sourceControl.publishRepository",
  "projectClone.start", "projectClone.cancel", "projectClone.retry", "subscribeProjectClones",
  "mcpApps.callTool", "mcpApps.toolInfo", "mcpApps.readResource", "mcpApps.updateModelContext",
  "orchestration.getWorkflowScript", "orchestration.stopWorkflow",
  "preview.open", "preview.resize", "preview.adjust", "preview.close", "preview.list", "preview.reportStatus",
  "preview.stopLocalServer", "subscribePreviewEvents", "subscribeDiscoveredLocalServers",
];
assert.deepEqual([...new Set(fixtures.map((f) => f.method))].sort(), methods.sort());
const repositoryDetail = "Source control repository operations are not supported by this server.";
const relayDetail = "T3 Connect relay installation is disabled by this server.";
const browserDetail = "Browser automation and remote browser sessions are not supported by this server.";
const relaySource = readFileSync(resolve("../../packages/shared/src/relayClient.ts"), "utf8");
const relayVersion = relaySource.match(/export const CLOUDFLARED_VERSION = "([^"]+)"/)[1];
let epoch;
let failures = 0;
let successes = 0;
let chunks = 0;
let defects = 0;
const expectedError = (f) => {
  const p = f.payload;
  switch (f.method) {
    case "sourceControl.cloneRepository":
    case "sourceControl.publishRepository":
    case "projectClone.start":
      return new C.SourceControlRepositoryError({ provider: p.provider ?? "unknown", operation: f.method === "sourceControl.publishRepository" ? "publishRepository" : "cloneRepository", detail: repositoryDetail });
    case "mcpApps.callTool":
    case "mcpApps.toolInfo":
    case "mcpApps.readResource":
    case "mcpApps.updateModelContext":
      return new C.McpAppRequestError({ threadId: p.threadId, reason: "provider-unsupported" });
    case "orchestration.getWorkflowScript":
      return new C.OrchestrationGetWorkflowScriptError({ scriptPath: p.scriptPath, reason: "root-unavailable" });
    case "orchestration.stopWorkflow":
      return new C.OrchestrationV2StopWorkflowError({ threadId: p.threadId, subagentId: p.subagentId, reason: "unavailable" });
    case "preview.resize":
    case "preview.adjust":
    case "preview.reportStatus":
      return new C.PreviewSessionLookupError({ threadId: p.threadId, tabId: p.tabId });
    case "preview.stopLocalServer":
      return new C.PreviewStopLocalServerError({ reason: "unsupported" });
    case "cloud.installRelayClient":
      return new C.RelayClientInstallFailedError({ reason: "managed_by_policy", message: relayDetail });
    default: throw Error(`Missing expected error: ${f.method}`);
  }
};
const expectedSuccess = (f) => {
  switch (f.method) {
    case "cloud.getRelayClientStatus": return { status: "unsupported", platform: process.platform, arch: process.arch, version: relayVersion };
    case "projectClone.cancel":
    case "projectClone.retry": return { applied: false };
    case "preview.close": return undefined;
    case "preview.list":
      assert.equal(typeof f.value.serverEpoch, "string");
      assert.ok(f.value.serverEpoch.length > 0);
      epoch ??= f.value.serverEpoch;
      assert.equal(f.value.serverEpoch, epoch, "Empty preview manager changed its process epoch");
      return { sessions: [], serverEpoch: epoch, revision: 0 };
    default: throw Error(`Missing expected success: ${f.method}`);
  }
};
const problems = [];
for (const f of fixtures) {
  try {
    const rpc = C.WsRpcGroup.requests.get(f.method);
    assert.ok(rpc, "Method absent from real WsRpcGroup");
    const stream = RpcSchema.isStreamSchema(rpc.successSchema);
    assert.equal(stream, f.mode === "stream");
    roundtrip(rpc.payloadSchema, f.payload);
    if (f.defect !== null) {
      assert.equal(f.method, "preview.open");
      assert.equal(f.error, null);
      assert.equal(f.value, null);
      assert.deepEqual(f.defect, { name: "FeatureUnavailable", message: browserDetail });
      // This is the same per-RPC Exit codec used by Effect's JSON RPC transport.
      const exit = { _tag: "Failure", cause: [{ _tag: "Die", defect: f.defect }] };
      assert.deepEqual(roundtrip(Rpc.exitSchema(rpc), exit), exit);
      // None of the declared business errors honestly represents feature unavailability.
      assert.throws(() => roundtrip(rpc.errorSchema, f.defect));
      defects++;
    } else if (f.error !== null) {
      const errorSchema = stream ? Schema.Union([rpc.errorSchema, rpc.successSchema.error]) : rpc.errorSchema;
      assert.deepEqual(roundtrip(errorSchema, f.error), f.error);
      assert.deepEqual(f.error, encode(errorSchema, expectedError(f)));
      const exit = { _tag: "Failure", cause: [{ _tag: "Fail", error: f.error }] };
      assert.deepEqual(roundtrip(Rpc.exitSchema(rpc), exit), exit);
      assert.notEqual(f.error._tag, "EnvironmentAuthorizationError");
      failures++;
    } else if (!stream) {
      assert.deepEqual(roundtrip(rpc.successSchema, f.value), f.value);
      assert.deepEqual(f.value, encode(rpc.successSchema, expectedSuccess(f)));
      successes++;
    }
    if (stream) {
      assert.equal(f.never, f.error === null);
      switch (f.method) {
        case "cloud.installRelayClient":
        case "subscribePreviewEvents": assert.deepEqual(f.initial, []); break;
        case "subscribeProjectClones": assert.deepEqual(f.initial, [[]]); break;
        case "subscribeDiscoveredLocalServers":
          assert.equal(f.initial.length, 1);
          assert.deepEqual(Object.keys(f.initial[0]).sort(), ["scannedAt", "servers"]);
          assert.deepEqual(f.initial[0].servers, []);
          assert.ok(Number.isFinite(Date.parse(f.initial[0].scannedAt)));
          break;
        default: throw Error("Missing stream expectation");
      }
      for (const value of f.initial) {
        assert.deepEqual(roundtrip(rpc.successSchema.success, value), value);
        chunks++;
      }
    }
  } catch (error) {
    problems.push(`${f.method}: ${error.message}`);
  }
}
if (problems.length) throw Error(problems.join("\n"));
console.log(`TS disabled closure oracle: ${methods.length} added methods, ${fixtures.length} fixtures, ${failures} typed failures, ${successes} unary successes, ${chunks} initial chunks, ${defects} request-local Die exits passed.`);
