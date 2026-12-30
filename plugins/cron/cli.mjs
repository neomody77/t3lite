#!/usr/bin/env node
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  deleteJob,
  executeJob,
  getJob,
  getSettings,
  listJobs,
  listRuns,
  loadPluginContext,
  readRun,
  setJobEnabled,
  upsertJob,
} from "./cron-core.mjs";
import { describeSchedule, nextRuns } from "./cron-expr.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

function parseArgs(argv) {
  const positionals = [];
  const flags = {};
  for (let i = 0; i < argv.length; i += 1) {
    const token = argv[i];
    if (!token.startsWith("--")) {
      positionals.push(token);
      continue;
    }
    const eq = token.indexOf("=");
    if (eq >= 0) {
      flags[token.slice(2, eq)] = token.slice(eq + 1);
      continue;
    }
    const key = token.slice(2);
    const next = argv[i + 1];
    if (next === undefined || next.startsWith("--")) {
      flags[key] = true;
    } else {
      flags[key] = next;
      i += 1;
    }
  }
  return { positionals, flags };
}

function readStdin() {
  try {
    return fs.readFileSync(0, "utf8").trim();
  } catch {
    return "";
  }
}

function usage() {
  return [
    "Usage:",
    "  cli.mjs list [--data-dir <dir>]",
    "  cli.mjs get <jobId> [--data-dir <dir>]",
    "  cli.mjs upsert (--json '<json>' | --stdin) [--data-dir <dir>]",
    "  cli.mjs delete <jobId> [--delete-runs] [--data-dir <dir>]",
    "  cli.mjs enable <jobId> [--data-dir <dir>]",
    "  cli.mjs disable <jobId> [--data-dir <dir>]",
    "  cli.mjs run-now <jobId> [--data-dir <dir>]",
    "  cli.mjs runs [--job-id <id>] [--limit <n>] [--data-dir <dir>]",
    "  cli.mjs read-run <runId> [--job-id <id>] [--data-dir <dir>]",
    '  cli.mjs preview "<schedule>" [--tz <iana>] [--count <n>]',
  ].join("\n");
}

function out(obj) {
  process.stdout.write(JSON.stringify(obj, null, 2) + "\n");
}

function resolveSettings(flags) {
  const ctx = loadPluginContext();
  if (typeof flags["data-dir"] === "string" && flags["data-dir"].trim()) {
    ctx.config = { ...(ctx.config || {}), dataDir: flags["data-dir"].trim() };
  }
  return getSettings(ctx);
}

async function main() {
  const { positionals, flags } = parseArgs(process.argv.slice(2));
  const cmd = positionals[0];
  if (!cmd || cmd === "help" || flags.help) {
    process.stdout.write(usage() + "\n");
    return;
  }

  const settings = resolveSettings(flags);

  switch (cmd) {
    case "list": {
      out({ jobs: listJobs({}, settings) });
      return;
    }
    case "get": {
      const jobId = positionals[1];
      if (!jobId) throw new Error("jobId is required");
      out({ job: getJob(jobId, settings) });
      return;
    }
    case "upsert": {
      let payload = null;
      if (typeof flags.json === "string") {
        payload = JSON.parse(flags.json);
      } else if (flags.stdin || !process.stdin.isTTY) {
        const raw = readStdin();
        if (raw) payload = JSON.parse(raw);
      }
      if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
        throw new Error("upsert requires --json '<object>' or stdin JSON");
      }
      const job = upsertJob(payload.job || payload, settings);
      out({ job });
      return;
    }
    case "delete": {
      const jobId = positionals[1];
      if (!jobId) throw new Error("jobId is required");
      out(deleteJob(jobId, Boolean(flags["delete-runs"]), settings));
      return;
    }
    case "enable": {
      const jobId = positionals[1];
      if (!jobId) throw new Error("jobId is required");
      out({ job: setJobEnabled(jobId, true, settings) });
      return;
    }
    case "disable": {
      const jobId = positionals[1];
      if (!jobId) throw new Error("jobId is required");
      out({ job: setJobEnabled(jobId, false, settings) });
      return;
    }
    case "run-now": {
      const jobId = positionals[1];
      if (!jobId) throw new Error("jobId is required");
      const job = getJob(jobId, settings);
      if (job.kind === "agent" && !process.env.T3LITE_HOST_TOKEN && process.env.T3LITE_PLUGIN_TOKEN_CRON) {
        process.env.T3LITE_HOST_TOKEN = process.env.T3LITE_PLUGIN_TOKEN_CRON;
      }
      const activeRuns = new Map();
      const { run, wait } = await executeJob(job, { trigger: "manual", settings, activeRuns });
      const finished = job.kind === "script" ? await wait : run;
      out({ run: finished, cliDir: __dirname });
      return;
    }
    case "runs": {
      const filter = {};
      if (typeof flags["job-id"] === "string" && flags["job-id"]) filter.jobId = flags["job-id"];
      if (flags.limit !== undefined) filter.limit = Number(flags.limit) || 20;
      out({ runs: listRuns(filter, settings) });
      return;
    }
    case "read-run": {
      const runId = positionals[1];
      if (!runId) throw new Error("runId is required");
      const jobId = typeof flags["job-id"] === "string" ? flags["job-id"] : "";
      if (jobId) {
        out({ run: readRun(jobId, runId, settings) });
        return;
      }
      const match = listRuns({ limit: 500 }, settings).find((r) => r.runId === runId);
      if (!match) throw new Error(`Run not found: ${runId}`);
      out({ run: readRun(match.jobId, runId, settings) });
      return;
    }
    case "preview": {
      const schedule = positionals[1];
      if (!schedule) throw new Error("schedule expression is required");
      const tz = typeof flags.tz === "string" ? flags.tz : "";
      const count = Math.min(20, Math.max(1, Number(flags.count) || 5));
      out({
        schedule,
        timezone: tz || "local",
        description: describeSchedule(schedule),
        nextRuns: nextRuns(schedule, count, new Date(), tz),
      });
      return;
    }
    default:
      throw new Error(`Unknown command: ${cmd}\n${usage()}`);
  }
}

main().catch((err) => {
  process.stderr.write((err instanceof Error ? err.message : String(err)) + "\n");
  process.exit(1);
});
