import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  deleteBoard,
  deleteCard,
  getBoard,
  listBoards,
  moveCard,
  pushWidgetData,
  upsertBoard,
  upsertCard,
  upsertWidget,
} from "./board-core.mjs";

const PLUGIN_DIR = path.dirname(fileURLToPath(import.meta.url));
const CLI_PATH = path.join(PLUGIN_DIR, "cli.mjs");
const SERVER_PATH = path.join(PLUGIN_DIR, "server.mjs");
const MCP_PATH = path.join(PLUGIN_DIR, "mcp.mjs");

function makeSettings(maxHistoryPoints = 5) {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-board-test-"));
  return {
    dataDir,
    pluginDir: PLUGIN_DIR,
    cliPath: CLI_PATH,
    maxHistoryPoints,
    defaultRefreshSec: 30,
    projects: [],
  };
}

test("board-core CRUD, all widget types, history cap, and kanban card flow", () => {
  const settings = makeSettings(3);
  try {
    const initialBoards = listBoards({}, settings);
    assert.equal(initialBoards.length, 1);
    assert.equal(initialBoards[0].id, "usage");
    assert.equal(initialBoards[0].system, true);
    assert.equal(getBoard("usage", settings).system, true);
    assert.throws(() => deleteBoard("usage", settings), /built-in system board/);
    assert.throws(() => upsertBoard({ id: "usage", name: "Override" }, settings), /built-in system board/);

    const mon = upsertBoard({ id: "ops", name: "Ops Monitor", template: "monitor" }, settings);
    assert.equal(mon.id, "ops");
    assert.equal(mon.widgets.length, 4);
    assert.equal(listBoards({}, settings).length, 2);
    assert.equal(listBoards({}, settings)[0].id, "usage");

    // metric sparkline rolling cap
    for (let i = 1; i <= 5; i += 1) {
      pushWidgetData("ops", "cpu-usage", { value: i * 10, unit: "%", status: "ok", source: "script" }, settings);
    }
    const opsAfter = getBoard("ops", settings);
    const cpu = opsAfter.widgets.find((w) => w.id === "cpu-usage");
    assert.equal(cpu.data.value, 50);
    assert.equal(cpu.data.history.length, 3);
    assert.deepEqual(cpu.data.history.map((p) => p.value), [30, 40, 50]);

    // timeseries append & cap
    for (let i = 1; i <= 4; i += 1) {
      pushWidgetData("ops", "latency-trend", { seriesName: "p99", value: i * 100, unit: "ms" }, settings);
    }
    const lat = getBoard("ops", settings).widgets.find((w) => w.id === "latency-trend");
    const p99 = lat.data.series.find((s) => s.name === "p99");
    assert.equal(p99.points.length, 3);
    assert.deepEqual(p99.points.map((p) => p.value), [200, 300, 400]);

    // table append & replace
    pushWidgetData("ops", "deploys", { type: "table", columns: ["Env", "Ver"], rows: [["prod", "v1"]] }, settings);
    pushWidgetData("ops", "deploys", { mode: "append", rows: [["stage", "v2"]] }, settings);
    assert.equal(getBoard("ops", settings).widgets.find((w) => w.id === "deploys").data.rows.length, 2);

    // status upsert
    pushWidgetData("ops", "services", { mode: "append", items: [{ id: "db", name: "Postgres", status: "warn", detail: "lag 20ms" }] }, settings);
    const svcs = getBoard("ops", settings).widgets.find((w) => w.id === "services").data.items;
    assert.ok(svcs.some((s) => s.id === "db" && s.status === "warn"));
    assert.ok(svcs.some((s) => s.id === "api"));

    // markdown append
    pushWidgetData("ops", "notes", { type: "markdown", content: "# Runbook" }, settings);
    pushWidgetData("ops", "notes", { mode: "append", content: "- checked ok" }, settings);
    assert.match(getBoard("ops", settings).widgets.find((w) => w.id === "notes").data.content, /# Runbook[\s\S]*checked ok/);

    // kanban card lifecycle
    upsertWidget("ops", { id: "tasks", type: "kanban", title: "Tasks", span: 2 }, settings);
    const added = upsertCard("ops", "tasks", { id: "c1", title: "Fix alert", priority: "high", tags: ["oncall"], threadId: "thr-123" }, settings);
    assert.equal(added.card.columnId, "todo");
    const moved = moveCard("ops", "tasks", "c1", "done", 0, settings);
    assert.equal(moved.card.columnId, "done");
    deleteCard("ops", "tasks", "c1", settings);
    assert.equal(getBoard("ops", settings).widgets.find((w) => w.id === "tasks").data.cards.length, 0);

    deleteBoard("ops", settings);
    assert.equal(listBoards({}, settings).length, 1);
    assert.equal(listBoards({}, settings)[0].id, "usage");
  } finally {
    fs.rmSync(settings.dataDir, { recursive: true, force: true });
  }
});

test("cli.mjs supports flags, piped stdin JSON, card-upsert, card-move, list, get", () => {
  const settings = makeSettings(10);
  try {
    upsertBoard({ id: "cli-demo", name: "CLI Demo", template: "kanban" }, settings);
    const env = { ...process.env, T3LITE_BOARD_DATA_DIR: settings.dataDir };

    const pushFlag = spawnSync(
      process.execPath,
      [CLI_PATH, "push", "cli-demo", "temp", "--type", "metric", "--value", "68.5", "--unit", "C", "--status", "warn", "--append-point"],
      { env, encoding: "utf8" },
    );
    assert.equal(pushFlag.status, 0, pushFlag.stderr);
    const pushFlagJson = JSON.parse(pushFlag.stdout);
    assert.equal(pushFlagJson.ok, true);

    const pushStdin = spawnSync(
      process.execPath,
      [CLI_PATH, "push", "cli-demo", "health", "--type", "status"],
      {
        env,
        input: JSON.stringify({ items: [{ id: "node-1", name: "Studio", status: "ok", detail: "up" }] }),
        encoding: "utf8",
      },
    );
    assert.equal(pushStdin.status, 0, pushStdin.stderr);

    const cardUp = spawnSync(
      process.execPath,
      [CLI_PATH, "card-upsert", "cli-demo", "tasks", "--id", "task-a", "--title", "Inspect logs", "--priority", "urgent", "--tags", "ops,ci"],
      { env, encoding: "utf8" },
    );
    assert.equal(cardUp.status, 0, cardUp.stderr);

    const cardMv = spawnSync(
      process.execPath,
      [CLI_PATH, "card-move", "cli-demo", "tasks", "task-a", "in-progress"],
      { env, encoding: "utf8" },
    );
    assert.equal(cardMv.status, 0, cardMv.stderr);

    const listRes = spawnSync(process.execPath, [CLI_PATH, "list"], { env, encoding: "utf8" });
    assert.equal(listRes.status, 0, listRes.stderr);
    const listBoardsOut = JSON.parse(listRes.stdout).boards;
    assert.equal(listBoardsOut.length, 2);
    assert.equal(listBoardsOut[0].id, "usage");
    assert.equal(listBoardsOut[1].id, "cli-demo");

    const getRes = spawnSync(process.execPath, [CLI_PATH, "get", "cli-demo"], { env, encoding: "utf8" });
    assert.equal(getRes.status, 0, getRes.stderr);
    const b = JSON.parse(getRes.stdout).board;
    assert.equal(b.widgets.find((w) => w.id === "temp").data.value, 68.5);
    assert.equal(b.widgets.find((w) => w.id === "health").data.items[0].id, "node-1");
    assert.equal(b.widgets.find((w) => w.id === "tasks").data.cards.find((c) => c.id === "task-a").columnId, "in-progress");
  } finally {
    fs.rmSync(settings.dataDir, { recursive: true, force: true });
  }
});

test("server.mjs stdio RPC integrates with mock core.plugins.call for cron", async () => {
  const settings = makeSettings(10);
  const hostCalls = [];
  const createdJobs = [];
  const mockHost = http.createServer((req, res) => {
    let raw = "";
    req.on("data", (c) => (raw += c));
    req.on("end", () => {
      const body = JSON.parse(raw || "{}");
      hostCalls.push(body);
      res.setHeader("Content-Type", "application/json");
      if (body.method === "core.plugins.call" && body.params?.pluginId === "cron") {
        const cm = body.params.method;
        if (cm === "cron.upsert") {
          const job = { id: "job-1", ...body.params.params.job };
          createdJobs.push(job);
          res.end(JSON.stringify({ job }));
          return;
        }
        if (cm === "cron.list") {
          res.end(JSON.stringify({ jobs: createdJobs, activeRunIds: [] }));
          return;
        }
        if (cm === "cron.runs") {
          res.end(JSON.stringify({ runs: [{ id: "run-1", status: "succeeded", startedAt: new Date().toISOString() }] }));
          return;
        }
        if (cm === "cron.runNow") {
          res.end(JSON.stringify({ run: { id: "run-2", jobId: body.params.params.jobId, status: "succeeded" } }));
          return;
        }
      }
      res.end(JSON.stringify({ projects: [], providers: [], plugins: [{ id: "cron", enabled: true }] }));
    });
  });

  await new Promise((resolve) => mockHost.listen(0, "127.0.0.1", resolve));
  const { port } = mockHost.address();
  const child = spawn(process.execPath, [SERVER_PATH], {
    env: {
      ...process.env,
      T3LITE_BOARD_DATA_DIR: settings.dataDir,
      T3LITE_HOST_ENDPOINT: `http://127.0.0.1:${port}/call`,
      T3LITE_HOST_TOKEN: "test-token",
    },
    stdio: ["pipe", "pipe", "pipe"],
  });

  let nextId = 1;
  const pending = new Map();
  let buf = "";
  child.stdout.on("data", (chunk) => {
    buf += chunk.toString("utf8");
    let nl;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl).trim();
      buf = buf.slice(nl + 1);
      if (!line) continue;
      const msg = JSON.parse(line);
      const p = pending.get(msg.id);
      if (p) {
        pending.delete(msg.id);
        if (msg.error) p.reject(new Error(msg.error.message));
        else p.resolve(msg.result);
      }
    }
  });
  const call = (method, params) =>
    new Promise((resolve, reject) => {
      const id = nextId++;
      pending.set(id, { resolve, reject });
      child.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
    });

  try {
    const up = await call("board.upsert", { name: "Live Ops", id: "live-ops", template: "monitor" });
    assert.equal(up.board.id, "live-ops");
    await call("board.pushData", { boardId: "live-ops", widgetId: "cpu-usage", value: 33 });

    const created = await call("board.cronCreate", {
      boardId: "live-ops",
      widgetId: "cpu-usage",
      kind: "script",
      schedule: "@every 5m",
    });
    assert.equal(created.job.id, "job-1");
    assert.equal(created.board.linkedCronJobs[0].id, "job-1");

    const ran = await call("board.cronRunNow", { boardId: "live-ops", jobId: "job-1" });
    assert.equal(ran.run.status, "succeeded");

    assert.ok(hostCalls.some((c) => c.method === "core.plugins.call" && c.params?.method === "cron.upsert"));
    assert.ok(hostCalls.some((c) => c.method === "core.plugins.call" && c.params?.method === "cron.runNow"));
  } finally {
    child.kill();
    mockHost.close();
    fs.rmSync(settings.dataDir, { recursive: true, force: true });
  }
});

test("mcp.mjs stdio MCP round-trip (NDJSON)", async () => {
  const settings = makeSettings(10);
  const child = spawn(process.execPath, [MCP_PATH], {
    env: { ...process.env, T3LITE_BOARD_DATA_DIR: settings.dataDir },
    stdio: ["pipe", "pipe", "pipe"],
  });

  let nextId = 1;
  const pending = new Map();
  let buf = "";
  child.stdout.on("data", (chunk) => {
    buf += chunk.toString("utf8");
    let nl;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl).trim();
      buf = buf.slice(nl + 1);
      if (!line) continue;
      const msg = JSON.parse(line);
      const p = pending.get(msg.id);
      if (p) {
        pending.delete(msg.id);
        p.resolve(msg.result);
      }
    }
  });
  const send = (method, params) =>
    new Promise((resolve) => {
      const id = nextId++;
      pending.set(id, { resolve });
      child.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
    });

  try {
    const init = await send("initialize", { protocolVersion: "2024-11-05" });
    assert.equal(init.serverInfo.name, "t3lite_board");

    const list = await send("tools/list", {});
    assert.ok(list.tools.some((t) => t.name === "board_push_data"));

    const callTool = async (name, args) => {
      const res = await send("tools/call", { name, arguments: args });
      assert.ok(!res.isError, res.content?.[0]?.text);
      return JSON.parse(res.content[0].text);
    };

    const up = await callTool("board_upsert", { id: "mcp-board", name: "MCP Board", template: "kanban" });
    assert.equal(up.board.id, "mcp-board");
    await callTool("board_push_data", { boardId: "mcp-board", widgetId: "qps", type: "metric", value: 120, unit: "req/s" });
    const card = await callTool("board_upsert_card", { boardId: "mcp-board", widgetId: "tasks", id: "m1", title: "Ship Board" });
    assert.equal(card.card.id, "m1");
    await callTool("board_move_card", { boardId: "mcp-board", widgetId: "tasks", cardId: "m1", columnId: "done" });
    const got = await callTool("board_get", { boardId: "mcp-board" });
    assert.equal(got.board.widgets.find((w) => w.id === "qps").data.value, 120);
    assert.equal(got.board.widgets.find((w) => w.id === "tasks").data.cards.find((c) => c.id === "m1").columnId, "done");
  } finally {
    child.kill();
    fs.rmSync(settings.dataDir, { recursive: true, force: true });
  }
});

test("ui uses side drawer, list-first initial view, string actionId, and --t3-* CSS custom properties", () => {
  const appJs = fs.readFileSync(path.join(PLUGIN_DIR, "ui", "app.js"), "utf8");
  const stylesCss = fs.readFileSync(path.join(PLUGIN_DIR, "ui", "styles.css"), "utf8");
  const indexHtml = fs.readFileSync(path.join(PLUGIN_DIR, "ui", "index.html"), "utf8");

  assert.match(
    appJs,
    /plugin\.onHeaderAction\(\(action\)\s*=>\s*\{\s*const actionId = typeof action === "string" \? action : action\?\.id;/,
    "onHeaderAction must accept string actionId emitted by host bridge",
  );
  assert.match(appJs, /if \(actionId === "boards"\) toggleSidebar\(\);/, "boards header action must toggle side drawer");
  assert.match(appJs, /document\.body\.classList\.toggle\("is-list-view", !state\.boardId\)/, "must toggle is-list-view for list-first landing");
  assert.match(indexHtml, /id="sidebar-backdrop"/, "must include side drawer backdrop");
  assert.doesNotMatch(indexHtml, /id="picker-modal"/, "picker modal must be replaced by side drawer");
  assert.match(appJs, /ctx\?\.nativeHeader/, "must detect ctx.nativeHeader from mobile host");

  const customProps = [...stylesCss.matchAll(/--([a-zA-Z0-9-]+)\s*:/g)].map((m) => `--${m[1]}`);
  assert.ok(customProps.length > 0, "expected custom properties in styles.css");
  const nonPrefixed = customProps.filter((name) => !name.startsWith("--t3-"));
  assert.deepEqual(nonPrefixed, [], `expected only --t3-* custom properties, found: ${nonPrefixed.join(", ")}`);
});
