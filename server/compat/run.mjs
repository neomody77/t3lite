import assert from "node:assert/strict";
import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { resolve, join } from "node:path";
import { randomUUID } from "node:crypto";
import { parseArgs } from "node:util";
import { Contracts as C, Effect, decodeJson, encodeJson, load, makeHttp, repo, scrub, withSession } from "./runtime.mjs";

const { values: options } = parseArgs({ options: {
  url: { type: "string" }, isolated: { type: "boolean", default: false },
  "allow-existing": { type: "boolean", default: false }, deadline: { type: "string", default: "60 seconds" },
  evidence: { type: "string" }, "auth-file": { type: "string" }, catalog: { type: "boolean", default: false },
  "self-test": { type: "boolean", default: false }, provider: { type: "string", default: "mock" },
  model: { type: "string", default: "compat-model" }, through: { type: "string", default: "reconnect" },
} });
const phases = ["auth", "connect", "provider", "project", "thread", "settings", "model", "files", "pty", "message", "reconnect"];
assert.ok(phases.includes(options.through), `--through must be one of ${phases.join(", ")}`);
const evidenceRoot = resolve(options.evidence ?? process.env.T3_COMPAT_EVIDENCE ??
  join(tmpdir(), "t3lite-compat"));
assert.ok(!evidenceRoot.startsWith(resolve(repo) + "/"), "Keep compatibility evidence outside the source repository");
await mkdir(evidenceRoot, { recursive: true });
const runDir = await mkdtemp(join(evidenceRoot, "run-"));
const report = {
  schemaVersion: 1,
  scope: "Go HTTP and Effect RPC protocol compatibility using existing TypeScript contracts",
  uiReview: { result: "NOT_APPLICABLE", inspectedScope: "HTTP/RPC protocol layer", reason: "No UI inspected; actual App/Web rendering acceptance remains UNVERIFIED" },
  rpcDeadline: options.deadline,
  cases: phases.map((name) => ({ name, result: "UNVERIFIED" })), observations: [], frames: [],
};
let active;
const pass = (name, evidence = {}) => {
  const entry = report.cases.find((item) => item.name === name);
  Object.assign(entry, { result: "PASS", ...evidence });
  console.log(`PASS ${name}`);
};
const step = (name, effect) => Effect.gen(function* () {
  active = name;
  const result = yield* effect;
  pass(name);
  return result;
});
const enabled = (name) => phases.indexOf(name) <= phases.indexOf(options.through);
const id = (kind) => `compat-${kind}-${randomUUID()}`;
const modelSelection = { instanceId: options.provider, model: options.model };
const projectId = id("project");
const threadId = id("thread");
const workspaceRoot = join(runDir, "workspace");
const fixtureText = "Compatibility fixture: Unicode 中文 🐦\nsecond line\n";
const prompt = "compat-fixture-complete";
const createProject = { type: "project.create", commandId: id("command"), projectId,
  title: "Compatibility fixture", workspaceRoot, defaultModelSelection: modelSelection, scripts: [] };
const createThread = { type: "thread.create", createdBy: "user", creationSource: "web", commandId: id("command"), threadId, projectId,
  title: "Compatibility thread", modelSelection, runtimeMode: "full-access", interactionMode: "default",
  branch: null, worktreePath: null };
const sendMessage = { type: "message.dispatch", createdBy: "user", creationSource: "web", commandId: id("command"), threadId,
  messageId: id("message"), text: prompt, attachments: [], dispatchMode: { type: "start_immediately" } };

async function catalog() {
  const defaults = encodeJson(C.ServerSettings, decodeJson(C.ServerSettings, {}));
  const { isOptional } = await load("effect/SchemaAST");
  const schemas = ["ServerConfig", "OrchestrationProjectShell", "OrchestrationV2AppThread", "OrchestrationV2ThreadProjection",
    "OrchestrationV2Run", "OrchestrationV2ConversationMessage", "TerminalSessionSnapshot"];
  const mandatory = Object.fromEntries(schemas.map((name) => [name,
    Object.entries(C[name].fields).filter(([, field]) => !isOptional(field.ast)).map(([key]) => key),
  ]));
  const rpcInventory = [...C.WsRpcGroup.requests].map(([tag, rpc]) => ({ tag,
    payloadFields: Object.keys(rpc.payloadSchema.fields ?? {}), successAst: rpc.successSchema.ast._tag,
  }));
  await writeFile(join(runDir, "settings-defaults.json"), JSON.stringify(defaults, null, 2) + "\n");
  await writeFile(join(runDir, "mandatory-decoded-fields.json"), JSON.stringify(mandatory, null, 2) + "\n");
  await writeFile(join(runDir, "rpc-inventory.json"), JSON.stringify(rpcInventory, null, 2) + "\n");
  const fixtures = { createProject, createThread, sendMessage };
  decodeJson(C.ProjectMutation, createProject);
  decodeJson(C.OrchestrationV2Command, createThread);
  decodeJson(C.OrchestrationV2Command, sendMessage);
  await writeFile(join(runDir, "request-fixtures.json"), JSON.stringify(fixtures, null, 2) + "\n");
  console.log(`CATALOG ${rpcInventory.length} RPC methods; ${Object.keys(defaults).length} settings defaults`);
}

function selfTest() {
  const initial = decodeJson(C.ServerSettings, {});
  assert.equal(initial.responseStreamingMode, "paragraph");
  assert.equal(initial.defaultModelSelection, null);
  assert.equal(initial.defaultRuntimeMode, "full-access");
  assert.equal(initial.enableDeviceSupport, false);
  assert.throws(() => decodeJson(C.TerminalSessionSnapshot, { threadId, terminalId: "term-1" }));
  assert.throws(() => decodeJson(C.OrchestrationV2ShellSnapshot, { schemaVersion: 2, snapshotSequence: 0, projects: [], threads: [] }));
  assert.throws(() => decodeJson(C.OrchestrationV2ThreadProjection, { messages: [], runs: [] }));
  assert.throws(() => decodeJson(C.OrchestrationV2Command, { ...sendMessage, attachments: undefined }));
  decodeJson(C.ProjectMutation, createProject);
  decodeJson(C.OrchestrationV2Command, createThread);
  decodeJson(C.OrchestrationV2Command, sendMessage);
  report.decoderSelfTest = "PASS";
  console.log("PASS decoder-self-test (mandatory omissions rejected, genuine contract defaults decoded)");
}

async function run() {
  assert.ok(options.isolated, "Real requests require --isolated, pointing at a fresh test-only Go server/data directory");
  const url = new URL(options.url);
  assert.ok(["localhost", "127.0.0.1", "[::1]"].includes(url.hostname), "Harness only accepts a loopback test server");
  assert.ok(!url.username && !url.password && !url.search && !url.hash, "Pass test credentials only through environment variables");
  report.target = url.origin;
  await mkdir(workspaceRoot);
  const auth = options["auth-file"] ? JSON.parse(await readFile(options["auth-file"], "utf8")) : {};
  const bootstrapField = Object.keys(C.AuthBrowserSessionRequest.fields)[0];
  const http = makeHttp(url, report, {
    bootstrapToken: process.env.COMPAT_BOOTSTRAP_TOKEN || auth[bootstrapField],
    bearerToken: process.env.COMPAT_BEARER_TOKEN || auth.token || auth.access_token,
  });
  active = "auth";
  const descriptor = await http.authenticate();
  pass("auth");
  if (!enabled("connect")) return;
  let resumeSequence = 0;
  let completedRunId;
  await withSession(await http.socketUrl(), report, ({ rpc, subscribe }) => Effect.gen(function* () {
    active = "connect";
    const configStream = yield* subscribe(C.WS_METHODS.subscribeServerConfig, {});
    const configEvent = yield* configStream.wait((item) => item.type === "snapshot");
    const config = configEvent.config;
    assert.equal(config.environment.environmentId, descriptor.environmentId);
    yield* rpc(C.WS_METHODS.serverProbe);
    const settings = yield* rpc(C.WS_METHODS.serverGetSettings);
    assert.deepEqual(encodeJson(C.ServerSettings, settings), encodeJson(C.ServerSettings, config.settings));
    const shell = yield* subscribe(C.ORCHESTRATION_V2_WS_METHODS.subscribeShell, {});
    const initialShell = yield* shell.wait((item) => item.kind === "snapshot");
    if (!options["allow-existing"]) {
      assert.equal(initialShell.snapshot.threads.length, 0, "Use a fresh isolated database for the first-user fixture");
      assert.equal(initialShell.snapshot.archivedThreads.length, 0);
    }
    const httpShell = yield* Effect.promise(() => http.request("HTTP initial shell snapshot", "/api/orchestration/shell", C.OrchestrationV2ShellHttpSnapshot));
    assert.equal(httpShell.snapshotSequence, initialShell.snapshot.snapshotSequence);
    pass("connect", { initialThreadCount: initialShell.snapshot.threads.length, freshUserEmptyStateChecked: !options["allow-existing"], configEnvironmentIdMatches: true });
    if (!enabled("provider")) return;
    yield* step("provider", Effect.gen(function* () {
      const updated = yield* rpc(C.WS_METHODS.serverUpdateSettings, {
        patch: {},
        providerInstanceMutation: { operation: "upsert", instanceId: options.provider, instance: {
          driver: "codex", displayName: "Compatibility subprocess fixture", enabled: true,
          config: { binaryPath: resolve(repo, "server/compat/mock-codex.mjs"), customModels: [options.model] },
        } },
      });
      assert.equal(updated.providerInstances[options.provider].driver, "codex");
    }));
    if (!enabled("project")) return;
    yield* step("project", Effect.gen(function* () {
      const project = yield* rpc(C.WS_METHODS.projectsMutate, createProject);
      assert.equal(project.id, projectId);
      assert.equal(project.workspaceRoot, workspaceRoot);
      const changed = yield* shell.wait((item) => item.kind === "project.updated" && item.project.id === projectId);
      assert.deepEqual(changed.project.scripts, []);
      const projects = yield* Effect.promise(() => http.request("HTTP project snapshot after create", "/api/projects", C.ProjectSnapshot));
      assert.ok(projects.projects.some((item) => item.id === projectId));
    }));
    if (!enabled("thread")) return;
    active = "thread";
    const created = yield* rpc(C.ORCHESTRATION_V2_WS_METHODS.dispatchCommand, createThread);
    resumeSequence = created.sequence;
    const thread = yield* subscribe(C.ORCHESTRATION_V2_WS_METHODS.subscribeThread, { threadId });
    const first = yield* thread.wait((item) => item.kind === "snapshot");
    assert.equal(first.projection.thread.id, threadId);
    assert.equal(first.projection.thread.projectId, projectId);
    assert.deepEqual(first.projection.messages, []);
    assert.deepEqual(first.projection.runs, []);
    assert.equal(first.projection.thread.modelSelection.model, options.model);
    const detail = yield* Effect.promise(() => http.request("HTTP thread snapshot", `/api/orchestration/threads/${threadId}`, C.OrchestrationV2ThreadDetailSnapshot));
    assert.equal(detail.projection.thread.id, threadId);
    pass("thread");
    if (!enabled("settings")) return;
    yield* step("settings", Effect.gen(function* () {
      const marker = id("setting");
      const selection = { ...modelSelection, options: [{ id: "compat-setting", value: marker }] };
      const updated = yield* rpc(C.WS_METHODS.serverUpdateSettings, { patch: { defaultModelSelection: selection } });
      assert.equal(updated.defaultModelSelection.instanceId, options.provider);
      assert.equal(updated.defaultModelSelection.model, options.model);
      const event = yield* configStream.wait((item) => {
        const settings = item.type === "snapshot" ? item.config.settings : item.type === "settingsUpdated" ? item.payload.settings : undefined;
        return settings?.defaultModelSelection?.options?.some((option) => option.id === "compat-setting" && option.value === marker);
      });
      const settings = event.type === "snapshot" ? event.config.settings : event.payload.settings;
      assert.equal(settings.defaultModelSelection.model, options.model);
      const persisted = yield* rpc(C.WS_METHODS.serverGetSettings);
      assert.deepEqual(persisted.defaultModelSelection, selection);
    }));
    if (!enabled("model")) return;
    yield* step("model", Effect.gen(function* () {
      const selection = { ...modelSelection, options: [{ id: "compat-option", value: "fixture" }] };
      const changed = yield* rpc(C.ORCHESTRATION_V2_WS_METHODS.dispatchCommand, {
        type: "thread.model-selection.set", commandId: id("command"), threadId, modelSelection: selection,
      });
      const event = yield* thread.wait((item) => item.kind === "event" && item.event.type === "thread.model-selection-updated");
      assert.ok(event.sequence >= changed.sequence);
      assert.equal(event.event.payload.modelSelection.options[0].value, "fixture");
      resumeSequence = event.sequence;
    }));
    if (!enabled("files")) return;
    yield* step("files", Effect.gen(function* () {
      yield* rpc(C.WS_METHODS.projectsWriteFile, { cwd: workspaceRoot, relativePath: "fixture.txt", contents: fixtureText });
      const file = yield* rpc(C.WS_METHODS.projectsReadFile, { cwd: workspaceRoot, relativePath: "fixture.txt" });
      assert.equal(file.contents, fixtureText);
      assert.equal(file.byteLength, Buffer.byteLength(fixtureText));
      assert.equal(file.truncated, false);
      const metadata = yield* rpc(C.WS_METHODS.filesystemGetMetadata, { paths: [workspaceRoot, join(workspaceRoot, "fixture.txt"), join(workspaceRoot, "missing.txt")] });
      assert.deepEqual(metadata.entries.map((entry) => entry?.kind ?? null), ["directory", "file", null]);
    }));
    if (!enabled("pty")) return;
    yield* step("pty", Effect.gen(function* () {
      const session = { threadId, terminalId: "compat-term" };
      const terminal = yield* subscribe(C.WS_METHODS.terminalAttach, { ...session, cwd: workspaceRoot, cols: 80, rows: 24 });
      const snapshot = yield* terminal.wait((item) => item.type === "snapshot");
      assert.equal(snapshot.snapshot.cwd, workspaceRoot);
      assert.ok(snapshot.snapshot.pid > 0);
      let output = "";
      // Deliberately split the marker so an echo of the input is insufficient evidence of execution.
      yield* rpc(C.WS_METHODS.terminalWrite, { ...session, data: "printf 'COMPAT_%s\\n' PTY_DONE\n" });
      yield* terminal.wait((item) => {
        if (item.type === "output") output += item.data;
        return output.includes("COMPAT_PTY_DONE");
      });
      yield* rpc(C.WS_METHODS.terminalResize, { ...session, cols: 91, rows: 31 });
      const observed = yield* subscribe(C.WS_METHODS.terminalObserve, session);
      const resized = yield* observed.wait((item) => item.type === "snapshot");
      assert.equal(resized.snapshot.cols, 91);
      assert.equal(resized.snapshot.rows, 31);
      yield* rpc(C.WS_METHODS.terminalClose, { ...session, deleteHistory: true });
    }));
    if (!enabled("message")) return;
    yield* step("message", Effect.gen(function* () {
      yield* rpc(C.ORCHESTRATION_V2_WS_METHODS.dispatchCommand, sendMessage);
      const event = yield* thread.wait((item) => item.kind === "event" && item.event.type === "run.updated" &&
        item.event.payload.userMessageId === sendMessage.messageId && ["completed", "failed", "cancelled", "interrupted"].includes(item.event.payload.status));
      assert.equal(event.event.payload.status, "completed", "Deterministic fixture provider must finish successfully");
      completedRunId = event.event.payload.id;
      resumeSequence = event.sequence;
      const projection = yield* rpc(C.ORCHESTRATION_V2_WS_METHODS.getThreadProjection, { threadId });
      assert.ok(projection.messages.some((item) => item.id === sendMessage.messageId && item.text === prompt && item.role === "user"));
      assert.ok(projection.messages.some((item) => item.role === "assistant" && item.runId === completedRunId && item.text.includes(prompt) && !item.streaming), "Mock completion must persist the known assistant marker");
    }));
  }));
  if (!enabled("reconnect")) return;
  active = "reconnect";
  // The client is disconnected while a second client commits an event.
  const title = "Changed while disconnected";
  await withSession(await http.socketUrl(), report, ({ rpc }) => rpc(C.ORCHESTRATION_V2_WS_METHODS.dispatchCommand, {
    type: "thread.metadata.update", commandId: id("command"), threadId, title,
  }));
  await withSession(await http.socketUrl(), report, ({ rpc, subscribe }) => Effect.gen(function* () {
    const resumed = yield* subscribe(C.ORCHESTRATION_V2_WS_METHODS.subscribeThread, { threadId, afterSequence: resumeSequence });
    const replay = yield* resumed.wait((item) => item.kind === "event" && item.event.type === "thread.metadata-updated");
    assert.ok(replay.sequence > resumeSequence);
    assert.equal(replay.event.payload.title, title);
    const projection = yield* rpc(C.ORCHESTRATION_V2_WS_METHODS.getThreadProjection, { threadId });
    assert.equal(projection.thread.title, title);
    assert.ok(projection.runs.some((item) => item.id === completedRunId && item.status === "completed"));
    const settings = yield* rpc(C.WS_METHODS.serverGetSettings);
    assert.equal(settings.defaultModelSelection.model, options.model);
  }));
  pass("reconnect", { resumedAfterSequence: resumeSequence, offlineMutationReplayed: true });
}

try {
  if (options.catalog) await catalog();
  if (options["self-test"]) selfTest();
  if (options.url) await run();
  else assert.ok(options.catalog || options["self-test"], "Use --catalog --self-test, or --url http://127.0.0.1:PORT --isolated");
  report.result = options.url ? (options.through === "reconnect" ? "PASS" : "PARTIAL") : "HARNESS_CHECK_ONLY";
} catch (error) {
  report.result = "FAIL";
  report.error = scrub(String(error?.stack ?? error));
  const entry = report.cases.find((item) => item.name === active);
  if (entry) Object.assign(entry, { result: "FAIL", error: report.error });
  console.error(`FAIL ${active ?? "harness"}: ${scrub(String(error))}`);
  process.exitCode = 1;
} finally {
  const reportPath = join(runDir, "report.json");
  await writeFile(reportPath, JSON.stringify(report, null, 2) + "\n");
  console.log(`Evidence: ${reportPath}`);
}
