import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { Contracts as C, load, repo, Schema } from "./runtime.mjs";
import { buildPayloadArtifacts } from "./generate-rpc-payloads.mjs";

const Representation = await load("effect/SchemaRepresentation");
const target = resolve(repo, "server/internal/compat");
const schemas = JSON.parse(await readFile(resolve(target, "rpc-payload-schemas.json"), "utf8"));
const audit = JSON.parse(await readFile(resolve(target, "rpc-payload-audit.json"), "utf8"));
assert.deepEqual(Object.keys(schemas).sort(), [...C.WsRpcGroup.requests.keys()].sort());
assert.equal(audit.methodCount, C.WsRpcGroup.requests.size);
assert.ok(Object.values(audit.methods).every((method) => method.unsupportedDeclarations.length === 0));

// A newly introduced opaque nested declaration must fail by method name. Canonical
// JSON lowering must not silently erase that declaration into an unrestricted value.
assert.throws(() => buildPayloadArtifacts(new Map([["compat.unsupported-declaration", {
  payloadSchema: Schema.Struct({ nested: Schema.declare(() => true) }),
}]])), /compat\.unsupported-declaration[\s\S]*original opaque declarations lack a structural codec/);

const decoderCache = new Map();
function decoders(method) {
  if (decoderCache.has(method)) return decoderCache.get(method);
  const { $schema: ignoredDialect, $defs = {}, ...schema } = schemas[method];
  const pair = {
    original: Schema.decodeSync(Schema.toCodecJson(C.WsRpcGroup.requests.get(method).payloadSchema)),
    exported: Schema.decodeSync(Representation.fromJsonSchemaDocument({
      dialect: "draft-2020-12", schema, definitions: $defs,
    }, { patterns: "apply" })),
  };
  decoderCache.set(method, pair);
  return pair;
}
const results = [];
function accepts(label, method, value) {
  const pair = decoders(method);
  assert.doesNotThrow(() => pair.original(value), `${label}: original contract`);
  assert.doesNotThrow(() => pair.exported(value), `${label}: generated artifact`);
  results.push({ label, method, result: "PASS" });
}
function rejects(label, method, value) {
  const pair = decoders(method);
  assert.throws(() => pair.original(value), `${label}: original contract`);
  assert.throws(() => pair.exported(value), `${label}: generated artifact`);
  results.push({ label, method, result: "PASS" });
}
function semanticGap(label, method, value) {
  const pair = decoders(method);
  assert.throws(() => pair.original(value), `${label}: source must actually reject this input`);
  assert.doesNotThrow(() => pair.exported(value), `${label}: JSON Schema alone does not enforce this behavior`);
  results.push({ label, method, result: "CONFIRMED_SEMANTIC_GAP" });
}
const terminal = { threadId: "compat-thread", terminalId: "term-1", data: "fixture" };
accepts("terminal write required fields", "terminal.write", terminal);
rejects("missing terminal identifier", "terminal.write", { threadId: terminal.threadId, data: "fixture" });
rejects("empty terminal write", "terminal.write", { ...terminal, data: "" });
const project = { type: "project.create", commandId: "compat-command", projectId: "compat-project", title: "Fixture", workspaceRoot: "/tmp/compat-fixture" };
accepts("project create discriminant", "projects.mutate", project);
rejects("project title wrong type", "projects.mutate", { ...project, title: 17 });
accepts("orchestration stop command", "orchestration.dispatchCommand", { type: "thread.stop", commandId: "compat-command", threadId: "compat-thread" });
rejects("unknown orchestration command", "orchestration.dispatchCommand", { type: "compat.unknown", commandId: "compat-command" });
accepts("workspace asset resource", "assets.createUrl", { resource: { _tag: "workspace-file", threadId: "compat-thread", path: "fixture.txt" } });
rejects("workspace asset missing path", "assets.createUrl", { resource: { _tag: "workspace-file", threadId: "compat-thread" } });
semanticGap("cross-field turn range order", "orchestration.getTurnDiff", { threadId: "compat-thread", fromTurnCount: 2, toTurnCount: 1 });
semanticGap("model decoder rejects invalid source values", "projects.mutate", { ...project, defaultModelSelection: { instanceId: 17, model: null } });
semanticGap("speech spelling normalization and uniqueness", "server.updateSettings", { patch: { speechProjectCustomWords: [{ term: "Example", aliases: [" example "] }] } });
semanticGap("device host identity uniqueness", "server.updateSettings", { patch: { deviceHosts: [
  { kind: "ssh", id: "duplicate", label: "Fixture A", target: "fixture-a" },
  { kind: "ssh", id: "duplicate", label: "Fixture B", target: "fixture-b" },
] } });
semanticGap("viewport area constraint", "preview.resize", { threadId: "compat-thread", tabId: "compat-tab", viewport: { _tag: "freeform", width: 3840, height: 3840 } });
semanticGap("UTF-16 versus code-point maximum length", "terminal.write", { ...terminal, data: "🐦".repeat(32_769) });

// Values below are compile-time fixtures, not a configured secret provider or a secret.
const projectScripts = [];
const guardCases = [
  ["empty settings patch", {}, ["settings:write"]],
  ["provider-only patch", { providerInstances: {} }, ["providers:manage"]],
  ["access-only patch", { enablePreviewTunnel: false }, ["access:write"]],
  ["saved scripts even when empty", { defaultProjectScripts: projectScripts }, ["settings:write", "orchestration:operate"]],
  ["script override removal", { projectScriptOverrides: { "compat-project": null } }, ["settings:write"]],
  ["nested saved scripts", { projectSettingsOverrides: { "compat-project": { defaultProjectScripts: projectScripts } } }, ["settings:write", "orchestration:operate"]],
  ["secret provider removal clears settings", { secretProviders: { fixture: null } }, ["settings:write", "providers:manage"]],
  ["secret reference adds provider authority", { easDeviceHosts: [{ kind: "eas", id: "fixture", label: "Fixture", accessToken: { provider: "fixture", reference: "fixture/path" } }] }, ["settings:write", "providers:manage"]],
];
for (const [label, patch, expected] of guardCases) {
  assert.deepEqual(C.requiredScopesForServerSettingsPatch(patch), expected, label);
  results.push({ label, source: "requiredScopesForServerSettingsPatch", result: "PASS" });
}
assert.deepEqual(C.requiredScopesForProjectMutation(project), ["orchestration:operate"]);
assert.deepEqual(C.requiredScopesForProjectMutation({ ...project, scripts: [] }), ["orchestration:operate", "settings:write"]);

const output = resolve(process.env.T3_COMPAT_EVIDENCE ??
  join(tmpdir(), "t3lite-compat"), "rpc-payload-generation");
assert.ok(!output.startsWith(resolve(repo) + "/"), "Keep check evidence outside the repository");
await mkdir(output, { recursive: true });
await writeFile(resolve(output, "check-report.json"), JSON.stringify({
  result: "PASS", methodCount: audit.methodCount, unsupportedMethodCount: 0,
  scope: "Static export and representative validation only; no server or network accessed",
  validator: "Effect JSON Schema importer for the selected cases; not an independent Draft 2020-12 meta-schema validator",
  uiReview: { result: "NOT_APPLICABLE", inspectedScope: "RPC payload schema generation and authorization rules", reason: "Protocol-only changes; no rendered UI inspected" },
  results,
}, null, 2) + "\n");
console.log(`PASS ${audit.methodCount} method inventory, opaque-declaration hard failure, ${results.filter((result) => result.result === "PASS").length} shape/guard assertions`);
console.log(`Confirmed ${results.filter((result) => result.result === "CONFIRMED_SEMANTIC_GAP").length} inputs accepted by exported JSON Schema but rejected by the original Effect decoder`);
console.log(`Evidence: ${resolve(output, "check-report.json")}`);
