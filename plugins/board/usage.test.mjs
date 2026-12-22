import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import readline from "node:readline";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  applyOverridesAndAggregate,
  computeWindow,
  deleteOverride,
  getOverrides,
  getUsageSettings,
  setOverride,
} from "./usage-core.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test("computeWindow handles 24h hourly, multi-day presets, and explicit dates", () => {
  const fixedNow = new Date("2026-12-22T06:00:00Z");
  const h24 = computeWindow({ period: "24h", timeZone: "Asia/Shanghai", now: fixedNow });
  assert.equal(h24.resolution, "hour");
  assert.equal(h24.sinceTime, "2026-12-21T06:00:00.000Z");
  assert.equal(h24.untilTime, "2026-12-22T06:00:00.000Z");
  assert.equal(h24.untilDay, "2026-12-22");

  const d7 = computeWindow({ period: "7d", timeZone: "UTC", now: fixedNow });
  assert.equal(d7.resolution, "day");
  assert.equal(d7.sinceDay, "2026-12-16");
  assert.equal(d7.untilDay, "2026-12-22");

  const custom = computeWindow({ sinceDay: "2026-12-01", untilDay: "2026-12-10", timeZone: "UTC" });
  assert.equal(custom.period, "custom");
  assert.equal(custom.sinceDay, "2026-12-01");
  assert.equal(custom.untilDay, "2026-12-10");
});

test("applyOverridesAndAggregate computes totals, cache savings, and custom price overrides", () => {
  const summary = {
    timeZone: "UTC",
    buckets: [
      {
        day: "2026-12-21",
        provider: "claude",
        model: "claude-sonnet",
        totals: {
          uncachedInputTokens: 100_000,
          cachedInputTokens: 200_000,
          cacheCreationTokens: 0,
          outputTokens: 50_000,
          reasoningTokens: 0,
        },
        costUsd: 1.5,
        cacheSavingsUsd: 0.4,
        costSource: "modelPriced",
        records: 3,
        unpricedTokens: 0,
        sessions: 2,
      },
      {
        day: "2026-12-22",
        provider: "pi",
        model: "local-qwen",
        totals: {
          uncachedInputTokens: 1_000_000,
          cachedInputTokens: 500_000,
          cacheCreationTokens: 0,
          outputTokens: 500_000,
          reasoningTokens: 0,
        },
        costUsd: 0,
        cacheSavingsUsd: 0,
        costSource: "unpriced",
        records: 4,
        unpricedTokens: 2_000_000,
        sessions: 1,
      },
    ],
  };

  const agg = applyOverridesAndAggregate(summary, {
    "pi/local-qwen": {
      inputPer1M: 1.0,
      outputPer1M: 2.0,
      cacheReadPer1M: 0.2,
      cacheWritePer1M: 1.0,
    },
  });

  assert.ok(Math.abs(agg.totals.costUsd - 3.6) < 1e-9);
  assert.ok(Math.abs(agg.totals.cacheSavingsUsd - 0.8) < 1e-9);
  assert.equal(agg.totals.unpricedTokens, 0);
  assert.equal(agg.providers.length, 2);
  assert.equal(agg.models[0].provider, "pi");
  assert.equal(agg.models[0].costSource, "override");
  assert.equal(agg.models[0].hasOverride, true);
  assert.equal(agg.series.length, 2);

  const filtered = applyOverridesAndAggregate(summary, {}, "claude");
  assert.equal(filtered.providers.length, 1);
  assert.deepEqual(filtered.availableProviders, ["claude", "pi"]);
});

test("price override CRUD persists atomically in usageDataDir", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-board-usage-ov-"));
  try {
    const settings = getUsageSettings({ config: { usageDataDir: dir } });
    const saved = setOverride(
      { modelKey: "pi/local-qwen", inputPer1M: 0.5, outputPer1M: 1.5, cacheReadPer1M: 0.1 },
      settings,
    );
    assert.equal(saved.modelKey, "pi/local-qwen");
    assert.equal(getOverrides(settings)["pi/local-qwen"].outputPer1M, 1.5);
    const del = deleteOverride({ modelKey: "pi/local-qwen" }, settings);
    assert.equal(del.deleted, true);
    assert.deepEqual(getOverrides(settings), {});
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("board server.mjs and mcp.mjs serve merged usage.* RPCs and usage_* MCP tools", async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-board-usage-rpc-"));
  const ctxFile = path.join(dir, "ctx.json");
  fs.writeFileSync(
    ctxFile,
    JSON.stringify({
      pluginId: "board",
      pluginDir: __dirname,
      baseDir: dir,
      config: { dataDir: dir, usageDataDir: dir },
      projects: [],
    }),
  );
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => {
      assert.equal(req.headers.authorization, "Bearer mock-board-tok");
      assert.equal(req.headers["x-t3lite-plugin-id"], "board");
      const payload = JSON.parse(body);
      res.setHeader("Content-Type", "application/json");
      if (payload.method === "core.telemetry.queryUsageRecords") {
        res.end(
          JSON.stringify({
            readAt: "2026-12-22T06:00:00Z",
            hostId: "test-host",
            dataDir: dir,
            malformedRecords: 0,
            total: 1,
            hasMore: false,
            records: [
              {
                timestampMs: Date.now() - 60_000,
                provider: "codex",
                model: "gpt-5",
                sessionId: "sess-1",
                totals: {
                  uncachedInputTokens: 1000,
                  cachedInputTokens: 500,
                  cacheCreationTokens: 0,
                  outputTokens: 200,
                  reasoningTokens: 0,
                },
              },
            ],
          }),
        );
      } else if (payload.method === "core.telemetry.getPricingCatalog") {
        res.end(
          JSON.stringify({
            pricing: { status: payload.params.refresh ? "fresh" : "cached", knownModels: 42 },
            rates: {
              "gpt-5": {
                input_cost_per_token: 0.00002,
                cache_read_input_token_cost: 0.00001,
                output_cost_per_token: 0.000125,
              },
            },
          }),
        );
      } else if (payload.method === "core.workspace.listProviders") {
        res.end(
          JSON.stringify({
            checkedAt: "2026-12-22T06:00:00Z",
            providers: [
              {
                instanceId: "codex",
                driver: "codex",
                displayName: "Codex",
                status: "ready",
                usageLimits: {
                  windows: [{ id: "w1", kind: "session", label: "5h", usedPercent: 25 }],
                },
              },
            ],
          }),
        );
      } else {
        res.statusCode = 400;
        res.end(JSON.stringify({ error: "unexpected method" }));
      }
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const addr = server.address();
  const env = {
    ...process.env,
    T3LITE_PLUGIN_CONTEXT_FILE: ctxFile,
    T3LITE_BOARD_DATA_DIR: dir,
    T3LITE_USAGE_DATA_DIR: dir,
    T3LITE_HOST_ENDPOINT: `http://127.0.0.1:${addr.port}/internal/plugin/v1/call`,
    T3LITE_HOST_TOKEN: "mock-board-tok",
  };

  const srv = spawn(process.execPath, [path.join(__dirname, "server.mjs")], { env });
  const srvLines = readline.createInterface({ input: srv.stdout });
  const srvNext = () =>
    new Promise((resolve) => srvLines.once("line", (line) => resolve(JSON.parse(line))));
  const mcp = spawn(process.execPath, [path.join(__dirname, "mcp.mjs")], { env });
  const mcpLines = readline.createInterface({ input: mcp.stdout });
  const mcpNext = () =>
    new Promise((resolve) => mcpLines.once("line", (line) => resolve(JSON.parse(line))));

  try {
    srv.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 1, method: "usage.overview", params: { period: "7d" } }) + "\n");
    const ov = await srvNext();
    assert.equal(ov.result.totals.costUsd, 0.05);
    assert.equal(ov.result.models[0].model, "gpt-5");

    srv.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 2, method: "usage.limits", params: {} }) + "\n");
    const lim = await srvNext();
    assert.equal(lim.result.providers[0].instanceId, "codex");

    mcp.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 1, method: "initialize", params: {} }) + "\n");
    const init = await mcpNext();
    assert.equal(init.result.serverInfo.name, "t3lite_board");

    mcp.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 2, method: "tools/list", params: {} }) + "\n");
    const tools = await mcpNext();
    assert.equal(tools.result.tools.length, 14);
    assert.ok(tools.result.tools.some((t) => t.name === "usage_summary"));
    assert.ok(tools.result.tools.some((t) => t.name === "usage_set_price_override"));

    mcp.stdin.write(
      JSON.stringify({ jsonrpc: "2.0", id: 3, method: "tools/call", params: { name: "usage_summary", arguments: { period: "7d" } } }) + "\n",
    );
    const sumRes = await mcpNext();
    const parsed = JSON.parse(sumRes.result.content[0].text);
    assert.equal(parsed.totals.totalTokens, 1700);
  } finally {
    srv.kill();
    mcp.kill();
    server.close();
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
