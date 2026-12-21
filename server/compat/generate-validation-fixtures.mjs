import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { Contracts as C, repo, Schema } from "./runtime.mjs";

const fixtures = [];
const clone = (value) => JSON.parse(JSON.stringify(value));
function expand(payload, expansions) {
  const value = clone(payload);
  for (const expansion of expansions) {
    let target = value;
    for (const key of expansion.path.slice(0, -1)) target = target[key];
    const key = expansion.path.at(-1);
    target[key] = expansion.string === undefined
      ? Array.from({ length: expansion.repeat }, () => clone(expansion.value))
      : expansion.string.repeat(expansion.repeat);
  }
  return value;
}
function add(name, method, payload, expected, expansions = []) {
  let accepted = true;
  try { Schema.decodeSync(Schema.toCodecJson(C.WsRpcGroup.requests.get(method).payloadSchema))(expand(payload, expansions)); }
  catch { accepted = false; }
  assert.equal(accepted, expected, `${name}: fixture must exercise the intended original-contract behavior`);
  fixtures.push({ name, method, payload, ...(expansions.length ? { expansions } : {}), acceptedByOriginalContract: accepted });
}
const threadId = "compat-thread";
const commandId = "compat-command";
const modelSelection = { instanceId: "fixture", model: "fixture-model" };
const message = { type: "message.dispatch", createdBy: "user", creationSource: "web", commandId, threadId,
  messageId: "compat-message", text: "Fixture", attachments: [], dispatchMode: { type: "start_immediately" } };
const recovery = { type: "thread.metadata.update", commandId, threadId,
  limitRecovery: { runId: "compat-run", resetAt: "2026-01-01T00:00:00.000Z" } };
const contextRecord = { version: 1, contextId: "compat-context", label: "Fixture", kind: "custom-kind", payload: { fixture: true } };
const terminalRecord = { version: 1, contextId: "compat-context", label: "Fixture", kind: "terminal", terminalId: "term-1", terminalLabel: "Terminal", lineStart: 2, lineEnd: 1, text: "Fixture" };
const contextMessage = (records) => ({ ...message, context: { version: 1, records } });
add("valid-message", "orchestration.dispatchCommand", message, true);
add("recovery-requires-toggle", "orchestration.dispatchCommand", recovery, false);
add("recovery-explicit-false-is-present", "orchestration.dispatchCommand", { ...recovery, limitRecovery: { ...recovery.limitRecovery, autoResume: false } }, true);
add("recovery-null-is-absent", "orchestration.dispatchCommand", { ...recovery, limitRecovery: { ...recovery.limitRecovery, autoResume: null } }, false);
add("known-notification-cannot-fall-back", "orchestration.dispatchCommand", { ...message, notification: { source: { kind: "delegated_task" }, outcome: "completed", summary: "Fixture" } }, false);
add("known-notification-full-shape", "orchestration.dispatchCommand", { ...message, notification: { source: { kind: "delegated_task", taskIds: [] }, outcome: "completed", summary: "Fixture" } }, true);
add("unknown-notification-falls-back", "orchestration.dispatchCommand", { ...message, notification: { source: { kind: "fixture_future_kind" }, outcome: "unknown", summary: "Fixture" } }, true);
add("context-id-unique-after-trim", "orchestration.dispatchCommand", contextMessage([contextRecord, { ...contextRecord, contextId: " compat-context " }]), false);
add("malformed-known-context-record-is-dropped", "orchestration.dispatchCommand", contextMessage([terminalRecord, contextRecord]), true);
add("blank-required-context-field-is-dropped", "orchestration.dispatchCommand", contextMessage([{ ...terminalRecord, lineEnd: 3, terminalLabel: "   " }, contextRecord]), true);
add("unknown-record-payload-bound-before-duplicate", "orchestration.dispatchCommand", contextMessage([{ ...contextRecord, payload: "" }, contextRecord]), true,
  [{ path: ["context", "records", 0, "payload"], string: "x", repeat: 64_001 }]);
add("raw-context-serialization-bound", "orchestration.dispatchCommand", contextMessage([{ ignored: "" }]), false,
  [{ path: ["context", "records", 0, "ignored"], string: "x", repeat: 16_000_001 }]);
const launch = { commandId, threadId, projectId: "compat-project", title: "Fixture", modelSelection,
  runtimeMode: "full-access", interactionMode: "default", workspaceStrategy: { type: "root" }, initialMessage: { text: "Fixture", attachments: [], context: { version: 1, records: [contextRecord, contextRecord] } } };
add("launch-context-duplicate", "orchestration.launchThread", launch, false);
add("launch-valid-context", "orchestration.launchThread", { ...launch, initialMessage: { ...launch.initialMessage, context: { version: 1, records: [contextRecord] } } }, true);

const node = { role: "button", bounds: null, children: [] };
const accessibility = { format: "element-tree", coordinateSpace: "captured-image", imageSize: { width: 10, height: 10 }, truncated: false, root: node };
const image = { id: "compat-image", type: "image", name: "Fixture.png", mimeType: "image/png", sizeBytes: 1,
  dataUrl: "data:image/png;base64,AA==", source: { kind: "snap-shot", capturedAt: "2026-01-01T00:00:00.000Z", appName: "Fixture", windowTitle: "Fixture", accessibility } };
const persist = { threadId, messageId: "compat-message", attachments: [image] };
add("accessibility-valid-tree", "assets.persistChatAttachments", persist, true);
add("accessibility-global-node-limit", "assets.persistChatAttachments", persist, false,
  [{ path: ["attachments", 0, "source", "accessibility", "root", "children"], value: node, repeat: 10_000 }]);
const largeTree = { ...accessibility, root: { ...node, value: "" , children: Array.from({ length: 4 }, () => ({ ...node, value: "x".repeat(8000) })) } };
// The root value must be absent, rather than the invalid empty optional string.
delete largeTree.root.value;
add("accessibility-serialized-tree-limit", "assets.persistChatAttachments", { ...persist, attachments: [{ ...image, source: { ...image.source, accessibility: largeTree } }] }, false);
add("accessibility-unknown-fields-stripped-before-count", "assets.persistChatAttachments", { ...persist, attachments: [{ ...image, source: { ...image.source, accessibility: { ...accessibility, ignored: "" } } }] }, true,
  [{ path: ["attachments", 0, "source", "accessibility", "ignored"], string: "x", repeat: 40_000 }]);
add("message-accessibility-limit", "orchestration.dispatchCommand", { ...message, attachments: [{ ...image, source: { ...image.source, accessibility: largeTree } }] }, false);
add("runtime-response-accessibility-limit", "orchestration.dispatchCommand", { type: "runtime-request.respond", commandId, threadId, requestId: "compat-request", attachmentsByQuestionId: { question: [{ ...image, source: { ...image.source, accessibility: largeTree } }] } }, false);

for (const method of ["preview.open", "preview.resize"]) {
  const input = { threadId, ...(method === "preview.resize" ? { tabId: "compat-tab" } : {}), viewport: { _tag: "freeform", width: 3840, height: 3840 } };
  add(`${method}-area-bound`, method, input, false);
  add(`${method}-valid-area`, method, { ...input, viewport: { _tag: "freeform", width: 3840, height: 2160 } }, true);
}
add("turn-diff-order", "orchestration.getTurnDiff", { threadId, fromTurnCount: 2, toTurnCount: 1 }, false);
add("turn-diff-equal-is-valid", "orchestration.getTurnDiff", { threadId, fromTurnCount: 2, toTurnCount: 2 }, true);
for (const [name, words, expected] of [
  ["dictionary-unique", [{ term: "Fixture", aliases: ["Sample"] }], true],
  ["dictionary-case-and-whitespace", [{ term: "Fixture", aliases: [" fixture "] }], false],
  ["dictionary-nfc", [{ term: "é", aliases: ["é"] }], false],
  ["dictionary-empty-after-trim", [{ term: " ", aliases: [] }], false],
]) {
  add(name, "server.updateSettings", { patch: { speechProjectCustomWords: words } }, expected);
}
add("nested-project-dictionary-check", "server.updateSettings", { patch: { projectSettingsOverrides: { "compat-project": { speechProjectCustomWords: [{ term: "One", aliases: ["one"] }] } } } }, false);
for (const [key, kind] of [["deviceHosts", "ssh"], ["easDeviceHosts", "eas"], ["simlockDeviceHosts", "simlock"]]) {
  const host = { kind, id: "fixture-host", label: "Fixture", ...(kind === "ssh" ? { target: "fixture-host" } : kind === "simlock" ? { gatewayUrl: "http://fixture.invalid" } : {}) };
  add(`${key}-duplicate`, "server.updateSettings", { patch: { [key]: [host, host] } }, false);
  add(`${key}-reserved-local`, "server.updateSettings", { patch: { [key]: [{ ...host, id: "local" }] } }, false);
  add(`${key}-valid`, "server.updateSettings", { patch: { [key]: [host] } }, true);
}
add("eas-idle-needs-smaller-value", "server.updateSettings", { patch: { easDeviceHosts: [{ kind: "eas", id: "fixture", label: "Fixture", idleMinutes: 30, maxSessionMinutes: 30 }] } }, false);
add("eas-idle-uses-decoding-default", "server.updateSettings", { patch: { easDeviceHosts: [{ kind: "eas", id: "fixture", label: "Fixture", maxSessionMinutes: 5 }] } }, false);
const task = { title: "Fixture", prompt: "Fixture", enabled: true, schedule: { type: "webhook" }, projectId: "compat-project", workspaceStrategy: { type: "root" }, modelSelection, runtimeMode: "full-access", interactionMode: "default" };
for (const [name, template, expected] of [
  ["webhook-template-valid", "{{body.id}}-{{ request }}", true],
  ["webhook-template-unicode-whitespace", "{{ body.id }}", true],
  ["webhook-template-requires-placeholder", "static", false],
  ["webhook-template-invalid-source", "{{session.id}}", false],
  ["webhook-template-unclosed-placeholder", "{{body.id", false],
]) {
  add(name, "scheduledTasks.upsert", { ...task, schedule: { ...task.schedule, dedupe: { replayKey: template } } }, expected);
}
add("webhook-coalesce-check", "scheduledTasks.upsert", { ...task, schedule: { ...task.schedule, dedupe: { coalesceKey: "static" } } }, false);

const target = resolve(repo, "server/internal/validation/testdata/original-contract-fixtures.json");
const content = JSON.stringify(fixtures, null, 2) + "\n";
if (process.argv.includes("--check")) assert.equal(await readFile(target, "utf8"), content, "Original-contract fixtures drifted; regenerate");
else { await mkdir(resolve(target, ".."), { recursive: true }); await writeFile(target, content); }
console.log(`${process.argv.includes("--check") ? "PASS" : "Generated"} ${fixtures.length} fixtures with acceptance evaluated by original Effect contracts across ${new Set(fixtures.map((f) => f.method)).size} RPC methods`);
