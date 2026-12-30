import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  deleteBoard,
  deleteCard,
  getBoard,
  getSettings,
  getWidget,
  listAssets,
  listBoards,
  moveCard,
  pushWidgetData,
  readAsset,
  readAssetMeta,
  saveAsset,
  upsertCard,
} from "./workspace-db.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

function makeTmpEnv() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-ws-test-"));
  const dbPath = path.join(root, "workspace.sqlite");
  const wikiRoot = path.join(root, "wiki");
  const legacyBoardsFile = path.join(root, "board", "boards.json");
  fs.mkdirSync(path.dirname(legacyBoardsFile), { recursive: true });
  fs.mkdirSync(wikiRoot, { recursive: true });
  return { root, dbPath, wikiRoot, legacyBoardsFile };
}

test("workspace-db migrates legacy boards.json losslessly into SQLite and generates markdown page", () => {
  const { root, dbPath, wikiRoot, legacyBoardsFile } = makeTmpEnv();
  try {
    fs.writeFileSync(
      legacyBoardsFile,
      JSON.stringify({
        version: 1,
        boards: [
          {
            id: "system-temperature",
            name: "本机温度监控",
            description: "Sensors",
            refreshSec: 30,
            cronJobIds: ["job-1"],
            widgets: [
              {
                id: "die-avg",
                type: "metric",
                title: "本机温度",
                span: 1,
                order: 0,
                data: {
                  value: 45.2,
                  unit: "°C",
                  status: "ok",
                  history: [
                    { ts: "2026-12-23T01:00:00Z", value: 44.1 },
                    { ts: "2026-12-23T01:01:00Z", value: 45.2 },
                  ],
                },
              },
              {
                id: "tower-temps",
                type: "timeseries",
                title: "Tower 各位置温度",
                span: 2,
                order: 1,
                data: {
                  chartType: "line",
                  unit: "°C",
                  series: [
                    { name: "CPU", points: [{ ts: "2026-12-23T01:00:00Z", value: 51.0 }] },
                    { name: "GPU", points: [{ ts: "2026-12-23T01:00:00Z", value: 41.5 }] },
                  ],
                },
              },
            ],
          },
        ],
      }),
    );

    const settings = getSettings({ config: { maxHistoryPoints: 10 }, projects: [] }, { dbPath, wikiRoot, legacyBoardsFile });
    const boards = listBoards({}, settings);
    assert.equal(boards.length, 1);
    assert.equal(boards[0].id, "system-temperature");
    assert.equal(boards[0].widgetCount, 2);

    const die = getWidget("system-temperature", "die-avg", settings);
    assert.equal(die.data.value, 45.2);
    assert.equal(die.data.history.length, 2);

    const tower = getWidget("system-temperature", "tower-temps", settings);
    assert.equal(tower.data.series.length, 2);
    assert.equal(tower.data.series[0].name, "CPU");

    const mdPath = path.join(wikiRoot, "boards", "system-temperature.md");
    assert.equal(fs.existsSync(mdPath), true);
    const md = fs.readFileSync(mdPath, "utf8");
    assert.match(md, /```t3-widget/);
    assert.match(md, /"widgetId":"die-avg"/);
    assert.match(md, /"widgetId":"tower-temps"/);
    // Legacy file must remain intact as backup.
    assert.equal(fs.existsSync(legacyBoardsFile), true);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("workspace-db prunes widget_points, manages Kanban cards, and deduplicates SQLite image assets", () => {
  const { root, dbPath, wikiRoot, legacyBoardsFile } = makeTmpEnv();
  try {
    const settings = getSettings({ config: { maxHistoryPoints: 10 }, projects: [] }, { dbPath, wikiRoot, legacyBoardsFile, skipLegacyMigration: true });

    for (let i = 1; i <= 15; i += 1) {
      pushWidgetData("ops", "cpu", { type: "metric", title: "CPU", value: i, unit: "%" }, settings);
    }
    const cpu = getWidget("ops", "cpu", settings);
    assert.equal(cpu.data.history.length, 10);
    assert.equal(cpu.data.history[0].value, 6);
    assert.equal(cpu.data.history[9].value, 15);

    const created = upsertCard("ops", "roadmap", { id: "c1", title: "Ship Workspace", columnId: "todo", priority: "high", tags: ["v1"] }, settings);
    assert.equal(created.card.columnId, "todo");
    const moved = moveCard("ops", "roadmap", "c1", "in-progress", 0, settings);
    assert.equal(moved.card.columnId, "in-progress");
    const del = deleteCard("ops", "roadmap", "c1", settings);
    assert.equal(del.deleted, true);
    assert.equal(getBoard("ops", settings).widgets.find((w) => w.id === "roadmap").data.cards.length, 0);

    const png = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 1]);
    const a1 = saveAsset({ bytes: png, mimeType: "image/png", filename: "shot.png" }, settings);
    const a2 = saveAsset({ bytes: png, mimeType: "image/png", filename: "dup.png" }, settings);
    assert.equal(a1.url, a2.url);
    assert.equal(a1.kind, "image");
    assert.match(a1.url, /^t3-asset:\/\/img-/);
    assert.equal(a2.deduplicated, true);
    const loaded = readAsset(a1.url, settings);
    assert.equal(loaded.mimeType, "image/png");
    assert.equal(loaded.kind, "image");
    assert.ok(loaded.dataUrl.startsWith("data:image/png;base64,"));

    const pdfBytes = Buffer.from("%PDF-1.4\nhello attachment\n");
    const f1 = saveAsset({ bytes: pdfBytes, mimeType: "application/octet-stream", filename: "report.pdf" }, settings);
    assert.match(f1.url, /^t3-asset:\/\/file-/);
    assert.equal(f1.kind, "file");
    assert.equal(f1.mimeType, "application/pdf");
    const f2 = saveAsset({ bytes: pdfBytes, mimeType: "application/pdf", filename: "copy.pdf" }, settings);
    assert.equal(f1.url, f2.url);
    assert.equal(f2.deduplicated, true);

    const htmlDoc = saveAsset({ bytes: Buffer.from("<h1>Hi</h1>"), mimeType: "text/html", filename: "page.html" }, settings);
    assert.match(htmlDoc.url, /^t3-asset:\/\/file-/);
    assert.equal(htmlDoc.kind, "file");

    const unknownBin = saveAsset({ bytes: Buffer.from([1, 2, 3, 4]), filename: "blob.unknownext" }, settings);
    assert.match(unknownBin.url, /^t3-asset:\/\/file-/);
    assert.equal(unknownBin.mimeType, "application/octet-stream");

    const meta = readAssetMeta(f1.url, settings);
    assert.equal(meta.id, f1.id);
    assert.equal(meta.sizeBytes, pdfBytes.length);
    assert.equal("base64" in meta, false);
    assert.equal("dataUrl" in meta, false);
    const listed = listAssets(settings);
    assert.equal(listed.length, 4);
    assert.ok(listed.some((item) => item.id === f1.id));

    assert.throws(() => saveAsset({ bytes: Buffer.alloc(0), filename: "empty.txt" }, settings));
    assert.throws(() => saveAsset({ bytes: Buffer.alloc(10 * 1024 * 1024 + 1), filename: "huge.bin" }, settings));

    assert.equal(deleteBoard("ops", settings).deleted, true);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("wiki cli.mjs and board/cli.mjs shim push structured data into SQLite", () => {
  const { root, dbPath, wikiRoot } = makeTmpEnv();
  const wikiCli = path.join(__dirname, "cli.mjs");
  const boardShim = path.resolve(__dirname, "../board/cli.mjs");
  const env = {
    ...process.env,
    T3LITE_PLUGIN_CONTEXT_WIKI: "",
    T3LITE_PLUGIN_CONTEXT_FILE: "",
    T3LITE_WORKSPACE_DB: dbPath,
    T3LITE_WIKI_ROOT: wikiRoot,
    T3LITE_BOARD_DATA_DIR: path.join(root, "no-legacy-board"),
  };
  try {
    const pushOut = JSON.parse(
      execFileSync(
        process.execPath,
        [boardShim, "push", "temp-demo", "local", "--type", "metric", "--title", "Local", "--value", "49.5", "--unit", "°C"],
        { env, encoding: "utf8" },
      ),
    );
    assert.equal(pushOut.ok, true);
    const got = JSON.parse(execFileSync(process.execPath, [wikiCli, "widget-get", "temp-demo", "local"], { env, encoding: "utf8" }));
    assert.equal(got.widget.data.value, 49.5);
    assert.equal(got.widget.data.history.length, 1);

    const imgFile = path.join(root, "test.png");
    fs.writeFileSync(imgFile, Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]));
    const assetOut = JSON.parse(execFileSync(process.execPath, [wikiCli, "asset", "add", imgFile], { env, encoding: "utf8" }));
    assert.match(assetOut.asset.url, /^t3-asset:\/\/img-/);
    assert.equal(assetOut.markdown, `![test.png](${assetOut.asset.url})`);

    const pdfFile = path.join(root, "notes.pdf");
    const pdfContent = Buffer.from("%PDF-1.4\nround-trip\n");
    fs.writeFileSync(pdfFile, pdfContent);
    const fileOut = JSON.parse(execFileSync(process.execPath, [wikiCli, "asset", "add", pdfFile], { env, encoding: "utf8" }));
    assert.match(fileOut.asset.url, /^t3-asset:\/\/file-/);
    assert.equal(fileOut.markdown, `[notes.pdf](${fileOut.asset.url})`);

    const listOut = JSON.parse(execFileSync(process.execPath, [wikiCli, "asset", "list"], { env, encoding: "utf8" }));
    assert.equal(listOut.assets.length, 2);

    const exportedPath = path.join(root, "out", "notes-exported.pdf");
    const exportOut = JSON.parse(
      execFileSync(process.execPath, [wikiCli, "asset", "export", fileOut.asset.url, exportedPath], { env, encoding: "utf8" }),
    );
    assert.equal(exportOut.ok, true);
    assert.deepEqual(fs.readFileSync(exportedPath), pdfContent);

    const pageOut = JSON.parse(
      execFileSync(
        process.execPath,
        [wikiCli, "page", "write", "notes/hello.md", "--title", "Hello", "--content", `![img](${assetOut.asset.url})\n\n${fileOut.markdown}`],
        { env, encoding: "utf8" },
      ),
    );
    assert.equal(pageOut.title, "Hello");

    // Dashboard starts as an empty placeholder slot until explicitly set, then switches and clears.
    const dashDefault = JSON.parse(execFileSync(process.execPath, [wikiCli, "dashboard", "get"], { env, encoding: "utf8" }));
    assert.equal(dashDefault.active, false);
    assert.equal(dashDefault.pageRef, "");
    assert.equal(dashDefault.space, "global");
    assert.equal(dashDefault.path, "");
    assert.equal(fs.existsSync(path.join(wikiRoot, "boards/dashboard.md")), false);

    const dashSwitched = JSON.parse(execFileSync(process.execPath, [wikiCli, "dashboard", "set", "notes/hello.md"], { env, encoding: "utf8" }));
    assert.equal(dashSwitched.active, true);
    assert.equal(dashSwitched.pageRef, "global:notes/hello.md");
    assert.equal(fs.existsSync(path.join(wikiRoot, "boards/dashboard.md")), false);

    const dashCleared = JSON.parse(execFileSync(process.execPath, [wikiCli, "dashboard", "clear"], { env, encoding: "utf8" }));
    assert.equal(dashCleared.active, false);
    assert.equal(dashCleared.pageRef, "");
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
