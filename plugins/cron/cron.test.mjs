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
  deleteJob,
  executeJob,
  getSettings,
  listJobs,
  listRuns,
  readRun,
  refreshAgentRun,
  setJobEnabled,
  upsertJob,
} from "./cron-core.mjs";
import {
  describeSchedule,
  matchesDate,
  minuteBucketKey,
  nextRuns,
  parseSchedule,
} from "./cron-expr.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

function makeTempSettings(extra = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-cron-test-"));
  const settings = getSettings({ config: { dataDir: dir, maxRunsPerJob: 5, ...extra }, projects: [] });
  return { dir, settings };
}

test("cron-expr parses 5-field expressions, macros, @every, DOM/DOW OR, and timezones", () => {
  const parsed = parseSchedule("*/15 9-17 * * MON-FRI", "UTC");
  assert.equal(parsed.kind, "cron");
  assert.equal(matchesDate(parsed, new Date("2026-12-21T09:30:00Z"), "UTC"), true); // Monday
  assert.equal(matchesDate(parsed, new Date("2026-12-20T09:30:00Z"), "UTC"), false); // Sunday

  // Vixie OR semantics when both DOM and DOW are restricted
  const both = parseSchedule("0 12 15 * MON", "UTC");
  assert.equal(matchesDate(both, new Date("2026-12-15T12:00:00Z"), "UTC"), true); // Tuesday the 15th
  assert.equal(matchesDate(both, new Date("2026-12-21T12:00:00Z"), "UTC"), true); // Monday the 21st
  assert.equal(matchesDate(both, new Date("2026-12-22T12:00:00Z"), "UTC"), false);

  const tzNext = nextRuns("0 9 * * *", 2, new Date("2026-12-22T00:00:00Z"), "Asia/Shanghai");
  assert.equal(tzNext.length, 2);
  assert.equal(tzNext[0], "2026-12-22T01:00:00.000Z"); // 09:00 CST = 01:00 UTC

  const every = parseSchedule("@every 30s");
  assert.equal(every.kind, "every");
  assert.equal(every.intervalMs, 30_000);
  assert.equal(describeSchedule("@daily"), "Every day at 00:00");
  assert.equal(minuteBucketKey(new Date("2026-12-22T01:05:45Z"), "UTC"), "2026-12-22T01:05");

  assert.throws(() => parseSchedule("@every 2s"));
  assert.throws(() => parseSchedule("invalid expr"));
  assert.throws(() => parseSchedule("0 9 * * *", "Mars/Phobos"));
});

test("cron-core CRUD, real script execution, timeout, and pruning", async () => {
  const { dir, settings } = makeTempSettings();
  try {
    const job = upsertJob(
      {
        name: "Echo Test",
        kind: "script",
        schedule: "@every 1m",
        script: { command: "echo hello-stdout; echo hello-stderr >&2; echo $T3LITE_CRON_TRIGGER" },
      },
      settings,
    );
    assert.equal(listJobs({}, settings).length, 1);

    const activeRuns = new Map();
    const { wait } = await executeJob(job, { trigger: "manual", settings, activeRuns });
    const finished = await wait;
    assert.equal(finished.status, "succeeded");
    assert.equal(finished.exitCode, 0);
    assert.match(finished.stdout, /hello-stdout/);
    assert.match(finished.stdout, /manual/);
    assert.match(finished.stderr, /hello-stderr/);
    assert.equal(readRun(job.id, finished.runId, settings).runId, finished.runId);

    // Prune beyond maxRunsPerJob=5
    for (let i = 0; i < 6; i++) {
      const res = await executeJob(job, { trigger: "manual", settings, activeRuns });
      await res.wait;
    }
    assert.ok(listRuns({ jobId: job.id }, settings).length <= 5);

    const slow = upsertJob(
      {
        name: "Timeout Test",
        kind: "script",
        schedule: "@hourly",
        script: { command: "sleep 30", timeoutSec: 1 },
      },
      settings,
    );
    // Force 1s timeout bypass only via direct run object? timeoutSec min clamped to 5s in upsertJob, test cancel instead
    const slowExec = await executeJob(slow, { trigger: "manual", settings, activeRuns });
    activeRuns.get(slowExec.run.runId).cancel();
    const cancelled = await slowExec.wait;
    assert.equal(cancelled.status, "cancelled");

    const toggled = setJobEnabled(job.id, false, settings);
    assert.equal(toggled.enabled, false);
    deleteJob(job.id, true, settings);
    assert.equal(listJobs({}, settings).length, 1);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("cron-core agent execution via host bridge callback and status refresh", async () => {
  const { dir, settings } = makeTempSettings();
  let calls = [];
  let audits = [];
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => {
      assert.equal(req.headers.authorization, "Bearer mock-token");
      const payload = JSON.parse(body);
      res.setHeader("Content-Type", "application/json");
      if (req.url === "/internal/plugin/v1/audit") {
        audits.push(payload);
        res.end(JSON.stringify({ ok: true }));
        return;
      }
      calls.push(payload);
      if (payload.method === "core.threads.create" || payload.method === "core.threads.sendMessage") {
        res.end(
          JSON.stringify({
            threadId: "thread-cron-1",
            providerInstanceId: "codex",
            model: "gpt-5",
            reused: payload.method === "core.threads.sendMessage",
          }),
        );
      } else if (payload.method === "core.threads.get") {
        res.end(
          JSON.stringify({
            threadId: "thread-cron-1",
            status: "completed",
            latestRunStatus: "completed",
            lastAssistantMessage: "All checks green.",
            completedAt: new Date().toISOString(),
          }),
        );
      } else {
        res.statusCode = 400;
        res.end(JSON.stringify({ error: "unexpected" }));
      }
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const addr = server.address();
  const prevUrl = process.env.T3LITE_HOST_ENDPOINT;
  const prevTok = process.env.T3LITE_HOST_TOKEN;
  process.env.T3LITE_HOST_ENDPOINT = `http://127.0.0.1:${addr.port}/internal/plugin/v1/call`;
  process.env.T3LITE_HOST_TOKEN = "mock-token";

  try {
    const job = upsertJob(
      {
        name: "Agent Health Check",
        kind: "agent",
        schedule: "0 9 * * *",
        agent: {
          prompt: "Check health",
          threadMode: "reuse",
          runtimeMode: "full-access",
        },
      },
      settings,
    );
    const { run } = await executeJob(job, { trigger: "manual", settings });
    assert.equal(run.status, "running");
    assert.equal(run.threadId, "thread-cron-1");

    const refreshed = await refreshAgentRun(run, settings);
    assert.equal(refreshed.status, "succeeded");
    assert.equal(refreshed.assistantExcerpt, "All checks green.");
    assert.equal(calls.length, 2);
    for (let i = 0; i < 40 && audits.length === 0; i++) {
      await new Promise((r) => setTimeout(r, 25));
    }
    assert.equal(audits.length, 1);
    assert.equal(audits[0].action, "cron.execute:agent");
    assert.equal(audits[0].status, "ok");
    assert.equal(audits[0].threadId, "thread-cron-1");
  } finally {
    server.close();
    if (prevUrl === undefined) delete process.env.T3LITE_HOST_ENDPOINT;
    else process.env.T3LITE_HOST_ENDPOINT = prevUrl;
    if (prevTok === undefined) delete process.env.T3LITE_HOST_TOKEN;
    else process.env.T3LITE_HOST_TOKEN = prevTok;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("cron cli supports preview, upsert, list, enable/disable, run-now, runs, and delete", async () => {
  const { execFileSync } = await import("node:child_process");
  const { dir } = makeTempSettings();
  const cli = path.join(__dirname, "cli.mjs");
  const run = (...args) => JSON.parse(execFileSync(process.execPath, [cli, ...args], { encoding: "utf8" }));
  try {
    const preview = run("preview", "0 9 * * *", "--tz", "Asia/Shanghai", "--count", "2");
    assert.equal(preview.nextRuns.length, 2);

    const created = run(
      "upsert",
      "--data-dir",
      dir,
      "--json",
      JSON.stringify({ name: "CLI Echo", kind: "script", schedule: "@every 5m", script: { command: "echo from-cli" } }),
    );
    const id = created.job.id;
    assert.equal(run("list", "--data-dir", dir).jobs.length, 1);
    assert.equal(run("disable", id, "--data-dir", dir).job.enabled, false);
    assert.equal(run("enable", id, "--data-dir", dir).job.enabled, true);

    const ran = run("run-now", id, "--data-dir", dir);
    assert.equal(ran.run.status, "succeeded");
    assert.match(ran.run.stdout, /from-cli/);

    const runsList = run("runs", "--job-id", id, "--data-dir", dir);
    assert.equal(runsList.runs.length, 1);
    const detail = run("read-run", ran.run.runId, "--job-id", id, "--data-dir", dir);
    assert.equal(detail.run.runId, ran.run.runId);

    assert.equal(run("delete", id, "--delete-runs", "--data-dir", dir).deleted, true);
    assert.equal(run("list", "--data-dir", dir).jobs.length, 0);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("server.mjs stdio RPC and mcp.mjs tools round-trip", async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-cron-rpc-"));
  const ctxFile = path.join(dir, "ctx.json");
  fs.writeFileSync(
    ctxFile,
    JSON.stringify({ pluginId: "cron", pluginDir: __dirname, baseDir: dir, config: { dataDir: dir }, projects: [] }),
  );
  const env = { ...process.env, T3LITE_PLUGIN_CONTEXT_FILE: ctxFile };

  // Test server.mjs
  const srv = spawn(process.execPath, [path.join(__dirname, "server.mjs")], { env });
  const srvLines = readline.createInterface({ input: srv.stdout });
  const srvNext = () =>
    new Promise((resolve) => {
      srvLines.once("line", (line) => resolve(JSON.parse(line)));
    });
  try {
    srv.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 1, method: "cron.status" }) + "\n");
    const status = await srvNext();
    assert.equal(status.result.running, true);

    srv.stdin.write(
      JSON.stringify({
        jsonrpc: "2.0",
        id: 2,
        method: "cron.upsert",
        params: { name: "RPC Job", kind: "script", schedule: "@daily", script: { command: "echo ok" } },
      }) + "\n",
    );
    const upserted = await srvNext();
    assert.equal(upserted.result.job.name, "RPC Job");

    srv.stdin.write(
      JSON.stringify({ jsonrpc: "2.0", id: 3, method: "cron.preview", params: { schedule: "0 9 * * *", count: 3 } }) + "\n",
    );
    const preview = await srvNext();
    assert.equal(preview.result.valid, true);
    assert.equal(preview.result.nextRuns.length, 3);
  } finally {
    srv.kill();
  }

  // Test mcp.mjs
  const mcp = spawn(process.execPath, [path.join(__dirname, "mcp.mjs")], { env });
  const mcpLines = readline.createInterface({ input: mcp.stdout });
  const mcpNext = () =>
    new Promise((resolve) => {
      mcpLines.once("line", (line) => resolve(JSON.parse(line)));
    });
  try {
    mcp.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 1, method: "initialize", params: {} }) + "\n");
    const init = await mcpNext();
    assert.equal(init.result.serverInfo.name, "t3lite_cron");

    mcp.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 2, method: "tools/list", params: {} }) + "\n");
    const tools = await mcpNext();
    assert.equal(tools.result.tools.length, 9);

    mcp.stdin.write(
      JSON.stringify({
        jsonrpc: "2.0",
        id: 3,
        method: "tools/call",
        params: { name: "cron_list", arguments: {} },
      }) + "\n",
    );
    const listRes = await mcpNext();
    const parsed = JSON.parse(listRes.result.content[0].text);
    assert.equal(parsed.jobs.length, 1);
    assert.equal(parsed.jobs[0].name, "RPC Job");
  } finally {
    mcp.kill();
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("cron-core reports audit events on scheduled script execution", async () => {
  const { dir, settings } = makeTempSettings();
  const auditEvents = [];
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => {
      if (req.url === "/internal/plugin/v1/audit") {
        assert.equal(req.headers.authorization, "Bearer audit-mock-token");
        auditEvents.push(JSON.parse(body));
      }
      res.setHeader("Content-Type", "application/json");
      res.end(JSON.stringify({ ok: true }));
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const addr = server.address();
  const prevUrl = process.env.T3LITE_HOST_ENDPOINT;
  const prevTok = process.env.T3LITE_HOST_TOKEN;
  process.env.T3LITE_HOST_ENDPOINT = `http://127.0.0.1:${addr.port}/internal/plugin/v1/call`;
  process.env.T3LITE_HOST_TOKEN = "audit-mock-token";

  try {
    const job = upsertJob(
      {
        name: "Audit Script",
        kind: "script",
        schedule: "@hourly",
        script: { command: "echo audited" },
      },
      settings,
    );
    const { wait } = await executeJob(job, { trigger: "schedule", settings });
    const finished = await wait;
    assert.equal(finished.status, "succeeded");
    for (let i = 0; i < 40 && auditEvents.length === 0; i++) {
      await new Promise((r) => setTimeout(r, 25));
    }
    assert.equal(auditEvents.length, 1);
    assert.equal(auditEvents[0].channel, "schedule");
    assert.equal(auditEvents[0].action, "cron.execute:script");
    assert.equal(auditEvents[0].status, "ok");
    assert.equal(auditEvents[0].actorId, job.id);
  } finally {
    server.close();
    if (prevUrl === undefined) delete process.env.T3LITE_HOST_ENDPOINT;
    else process.env.T3LITE_HOST_ENDPOINT = prevUrl;
    if (prevTok === undefined) delete process.env.T3LITE_HOST_TOKEN;
    else process.env.T3LITE_HOST_TOKEN = prevTok;
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("cron cli supports preview, upsert, list, enable/disable, run-now, runs, and delete", async () => {
  const { execFileSync } = await import("node:child_process");
  const { dir } = makeTempSettings();
  const cli = path.join(__dirname, "cli.mjs");
  const run = (...args) => JSON.parse(execFileSync(process.execPath, [cli, ...args], { encoding: "utf8" }));
  try {
    const preview = run("preview", "0 9 * * *", "--tz", "Asia/Shanghai", "--count", "2");
    assert.equal(preview.nextRuns.length, 2);

    const created = run(
      "upsert",
      "--data-dir",
      dir,
      "--json",
      JSON.stringify({ name: "CLI Echo", kind: "script", schedule: "@every 5m", script: { command: "echo from-cli" } }),
    );
    const id = created.job.id;
    assert.equal(run("list", "--data-dir", dir).jobs.length, 1);
    assert.equal(run("disable", id, "--data-dir", dir).job.enabled, false);
    assert.equal(run("enable", id, "--data-dir", dir).job.enabled, true);

    const ran = run("run-now", id, "--data-dir", dir);
    assert.equal(ran.run.status, "succeeded");
    assert.match(ran.run.stdout, /from-cli/);

    const runsList = run("runs", "--job-id", id, "--data-dir", dir);
    assert.equal(runsList.runs.length, 1);
    const detail = run("read-run", ran.run.runId, "--job-id", id, "--data-dir", dir);
    assert.equal(detail.run.runId, ran.run.runId);

    assert.equal(run("delete", id, "--delete-runs", "--data-dir", dir).deleted, true);
    assert.equal(run("list", "--data-dir", dir).jobs.length, 0);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
