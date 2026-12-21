// Run from apps/server so imports use the same installed Effect as the server.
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
const liveExceptions = new Set(["issues.linkedThreads", "pullRequests.linkedThreads"]);
const individualMethods = new Set([
  "subscribeDeviceState", "sourceControl.signInStart", "sourceControl.signInWait", "sourceControl.signInCancel",
  "sourceControl.appAccess", "sourceControl.star", "sourceControl.starred", "preview.clearProfile", "preview.reportProfiles",
]);
const disabledGroups = ["pullRequests.", "issues.", "issueTrackers.", "workflows.", "scheduledTasks.", "device."];
const expectedMethods = [...C.WsRpcGroup.requests.keys()].filter((method) =>
  !liveExceptions.has(method) && (individualMethods.has(method) || disabledGroups.some((prefix) => method.startsWith(prefix)))
);
assert.deepEqual([...new Set(fixtures.map((f) => f.method))].sort(), expectedMethods.sort(), "Disabled method coverage differs from current WsRpcGroup");
const decode = (schema, wire) => {
  const codec = Schema.toCodecJson(schema);
  const decoded = Schema.decodeUnknownSync(codec)(wire);
  Schema.encodeSync(codec)(decoded);
  return decoded;
};
const encode = (schema, value) => Schema.encodeSync(Schema.toCodecJson(schema))(value);
const source = (path) => readFileSync(resolve("src", path), "utf8");
const workflowOff = source("workflows/Workflows.ts").match(/export const OFF =\s*'([^']*)';/)[1];
const deviceDetail = "Device control is not supported by this server.";
const workflowDetail = "Workflows are not supported by this server.";
const scheduledDetail = "Scheduled tasks are not supported by this server.";
const pullRequestDetail = "Pull request integration is not supported by this server.";
const issueDetail = "Issue integration is not supported by this server.";
const trackerDetail = "Issue tracker integration is not supported by this server.";
const signInDetail = "Source control sign-in is not supported by this server.";
for (const [path, message] of [
  ["device/DeviceService.ts", deviceDetail],
  ["workflows/WorkflowRuntime.ts", workflowDetail],
  ["scheduledTasks/ScheduledTaskService.ts", scheduledDetail],
  ["pullRequest/PullRequestService.ts", pullRequestDetail],
  ["issue/IssueService.ts", issueDetail],
  ["issue/IssueTrackerConnections.ts", trackerDetail],
  ["sourceControl/SourceControlSignIn.ts", signInDetail],
]) {
  assert.ok(source(path).includes(message), `${path}: TS stub message changed`);
}
const state = {
  hosts: [], hostStatus: "disabled", hostStatusDetail: deviceDetail,
  hostStatuses: {}, devices: [], sessions: [], onboardingCompleted: false,
  agentAccessEnabled: false, hubBasePath: "/api/devices", revision: 0,
};
const workflowProblems = [{ message: workflowDetail }];
const expectedError = (fixture) => {
  const method = fixture.method;
  if (method.startsWith("pullRequests.")) return new C.PullRequestOperationError({ operation: "unsupported", detail: pullRequestDetail });
  if (method.startsWith("issues.")) return new C.IssueOperationError({ operation: "unsupported", detail: issueDetail });
  if (method.startsWith("issueTrackers.")) return new C.IssueTrackerConnectionError({ tracker: "none", reason: "unknown-tracker", detail: trackerDetail });
  if (method.startsWith("sourceControl.signIn")) return new C.SourceControlSignInError({ provider: fixture.payload.provider, host: fixture.payload.host, reason: "unsupported", detail: signInDetail });
  if (method === "device.easAccount") return new C.DeviceEasAccountError({ reason: deviceDetail });
  if (method === "device.simlockIdentity") return new C.DeviceSimlockIdentityError({ reason: deviceDetail });
  if (method.startsWith("device.")) return new C.DeviceOperationError({ operation: "unsupported", reason: "hub_rejected", cause: deviceDetail });
  if (method.startsWith("workflows.")) return new C.WorkflowRequestError({ message: workflowOff });
  if (method.startsWith("scheduledTasks.")) return new C.ScheduledTaskError({ message: scheduledDetail });
  throw Error(`Missing expected error for ${method}`);
};
const voidMethods = new Set(["pullRequests.invalidate", "preview.clearProfile", "preview.reportProfiles"]);
const expectedSuccess = (fixture) => {
  if (voidMethods.has(fixture.method)) return undefined;
  switch (fixture.method) {
    case "sourceControl.star":
    case "sourceControl.starred": return false;
    case "sourceControl.appAccess": return { status: "signed-out" };
    case "device.list": return state;
    case "workflows.getDefinition": return { directory: "", single: false, files: [], problems: workflowProblems, revision: 0, problem: null };
    case "workflows.saveDefinition":
    case "workflows.deleteDefinition": return { changed: false, problems: workflowProblems };
    default: throw Error(`Missing expected success for ${fixture.method}`);
  }
};
const expectedInitial = (method) => {
  switch (method) {
    case "pullRequests.subscribeRefreshes":
    case "pullRequests.subscribeLinkedThreadRefreshes":
    case "scheduledTasks.subscribe": return [];
    case "subscribeDeviceState": return [state];
    case "workflows.subscribe": return [{ workflows: [], runs: [], questions: [] }];
    case "workflows.counts": return [{ needsYou: 0, active: 0, total: 0 }];
    default: throw Error(`Missing expected initial for ${method}`);
  }
};
let failures = 0;
let successes = 0;
let chunks = 0;
const problems = [];
for (const fixture of fixtures) {
  try {
    const rpc = C.WsRpcGroup.requests.get(fixture.method);
    assert.ok(rpc, "Method missing from actual WsRpcGroup");
    const stream = RpcSchema.isStreamSchema(rpc.successSchema);
    assert.equal(stream, fixture.mode === "stream", "RPC stream/unary mode mismatch");
    if (fixture.error !== null) {
      // RPC errors and the stream's error channel both contribute to Exit.Fail;
      // scheduledTasks declares its failure on the RPC, with stream.error=Never.
      const errorSchema = stream ? Schema.Union([rpc.errorSchema, rpc.successSchema.error]) : rpc.errorSchema;
      decode(errorSchema, fixture.error);
      assert.deepEqual(fixture.error, encode(errorSchema, expectedError(fixture)), "Failure differs from canonical TS tagged error");
      failures++;
    } else if (!stream) {
      decode(rpc.successSchema, fixture.value);
      assert.deepEqual(fixture.value, encode(rpc.successSchema, expectedSuccess(fixture)), "Success differs from canonical TS stub encoding");
      successes++;
    }
    if (stream) {
      assert.deepEqual(fixture.initial, expectedInitial(fixture.method).map((value) => encode(rpc.successSchema.success, value)));
      assert.equal(fixture.never, fixture.error === null, "Successful disabled stream must stay open");
      for (const initial of fixture.initial) {
        decode(rpc.successSchema.success, initial);
        chunks++;
      }
    }
  } catch (error) {
    problems.push(`${fixture.method}: ${error.message}`);
  }
}
if (problems.length) throw Error(problems.join("\n"));
console.log(`TS WsRpcGroup oracle: ${new Set(fixtures.map((f) => f.method)).size} methods, ${fixtures.length} fixtures, ${failures} typed failures, ${successes} unary successes, ${chunks} initial chunks passed.`);
