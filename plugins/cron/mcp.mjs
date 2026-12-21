import {
  deleteJob,
  executeJob,
  getJob,
  getSettings,
  listJobs,
  listRuns,
  readRun,
  refreshAgentRun,
  setJobEnabled,
  upsertJob,
} from "./cron-core.mjs";
import { describeSchedule, nextRuns, parseSchedule } from "./cron-expr.mjs";

const TOOLS = [
  {
    name: "cron_list",
    description:
      "List local crontab jobs (both shell script jobs and T3Lite agent jobs). Call before creating a job to avoid duplicates.",
    inputSchema: {
      type: "object",
      properties: {
        kind: { type: "string", enum: ["script", "agent"], description: "Optional filter by job kind." },
        enabled: { type: "boolean", description: "Optional filter by enabled state." },
        query: { type: "string", description: "Optional keyword search." },
      },
    },
  },
  {
    name: "cron_get",
    description: "Get full details for a scheduled job by id.",
    inputSchema: {
      type: "object",
      properties: {
        jobId: { type: "string", description: "Job id." },
      },
      required: ["jobId"],
    },
  },
  {
    name: "cron_upsert",
    description:
      "Create or update a local crontab job. Supports 5-field cron expressions (e.g. '0 9 * * 1-5'), macros (@hourly, @daily, @weekly, @monthly), and @every intervals (e.g. '@every 30m', minimum 10s). Set kind='script' with script.command, or kind='agent' with agent.prompt.",
    inputSchema: {
      type: "object",
      properties: {
        id: { type: "string", description: "Existing job id to update (optional)." },
        name: { type: "string", description: "Human-readable job name." },
        description: { type: "string", description: "Optional notes about the job." },
        kind: { type: "string", enum: ["script", "agent"], description: "Execution type." },
        schedule: { type: "string", description: "Cron expression or @every/@daily/@hourly macro." },
        timezone: { type: "string", description: "Optional IANA timezone (e.g. 'Asia/Shanghai')." },
        enabled: { type: "boolean", description: "Whether the job is enabled (default true)." },
        concurrency: { type: "string", enum: ["skip", "allow"], description: "Behavior when previous run is still running." },
        script: {
          type: "object",
          properties: {
            command: { type: "string", description: "Shell command to execute." },
            cwd: { type: "string", description: "Optional working directory." },
            projectId: { type: "string", description: "Optional project id to use as cwd." },
            shell: { type: "string", description: "Optional shell executable." },
            timeoutSec: { type: "number", description: "Timeout in seconds (default 300)." },
            env: { type: "object", description: "Optional environment variable map." },
          },
        },
        agent: {
          type: "object",
          properties: {
            prompt: { type: "string", description: "Prompt to send to the agent." },
            projectId: { type: "string", description: "Optional target project id." },
            cwd: { type: "string", description: "Optional workspace path to match project." },
            providerInstanceId: { type: "string", description: "Optional provider instance id." },
            model: { type: "string", description: "Optional model slug." },
            runtimeMode: {
              type: "string",
              enum: ["approval-required", "auto-accept-edits", "auto", "full-access"],
              description: "Agent permission mode (default full-access).",
            },
            interactionMode: { type: "string", enum: ["default", "plan"] },
            threadMode: { type: "string", enum: ["new", "reuse"], description: "Create a new thread each run or reuse one." },
            threadId: { type: "string", description: "Existing thread id when threadMode='reuse'." },
          },
        },
      },
      required: ["name", "kind", "schedule"],
    },
  },
  {
    name: "cron_delete",
    description: "Delete a crontab job by id.",
    inputSchema: {
      type: "object",
      properties: {
        jobId: { type: "string", description: "Job id." },
        deleteRuns: { type: "boolean", description: "Also remove saved run logs (default false)." },
      },
      required: ["jobId"],
    },
  },
  {
    name: "cron_set_enabled",
    description: "Enable or disable a crontab job.",
    inputSchema: {
      type: "object",
      properties: {
        jobId: { type: "string", description: "Job id." },
        enabled: { type: "boolean", description: "Target enabled state." },
      },
      required: ["jobId", "enabled"],
    },
  },
  {
    name: "cron_run_now",
    description: "Trigger a crontab job immediately and return the run record.",
    inputSchema: {
      type: "object",
      properties: {
        jobId: { type: "string", description: "Job id." },
      },
      required: ["jobId"],
    },
  },
  {
    name: "cron_runs",
    description: "List recent execution records across all jobs or for a specific job.",
    inputSchema: {
      type: "object",
      properties: {
        jobId: { type: "string", description: "Optional job id filter." },
        limit: { type: "number", description: "Maximum number of runs (default 40)." },
      },
    },
  },
  {
    name: "cron_read_run",
    description: "Read the full execution log (stdout/stderr or agent excerpt/threadId) for a run.",
    inputSchema: {
      type: "object",
      properties: {
        jobId: { type: "string", description: "Job id." },
        runId: { type: "string", description: "Run id." },
      },
      required: ["jobId", "runId"],
    },
  },
  {
    name: "cron_preview_schedule",
    description: "Validate a cron expression or @every macro and preview upcoming run times.",
    inputSchema: {
      type: "object",
      properties: {
        schedule: { type: "string", description: "Schedule expression." },
        timezone: { type: "string", description: "Optional IANA timezone." },
        count: { type: "number", description: "Number of upcoming runs (default 5)." },
      },
      required: ["schedule"],
    },
  },
];

let useContentLength = false;

function writeMessage(msg) {
  const json = JSON.stringify(msg);
  if (useContentLength) {
    const body = Buffer.from(json, "utf8");
    process.stdout.write(`Content-Length: ${body.length}\r\n\r\n`);
    process.stdout.write(body);
  } else {
    process.stdout.write(json + "\n");
  }
}

async function handleTool(name, args) {
  const settings = getSettings();
  switch (name) {
    case "cron_list":
      return { jobs: listJobs(args, settings) };
    case "cron_get":
      return { job: getJob(args.jobId, settings) };
    case "cron_upsert":
      return { job: upsertJob(args, settings) };
    case "cron_delete":
      return deleteJob(args.jobId, Boolean(args.deleteRuns), settings);
    case "cron_set_enabled":
      return { job: setJobEnabled(args.jobId, Boolean(args.enabled), settings) };
    case "cron_run_now": {
      const job = getJob(args.jobId, settings);
      const { run } = await executeJob(job, { trigger: "mcp", settings });
      return { run };
    }
    case "cron_runs":
      return { runs: listRuns(args, settings) };
    case "cron_read_run": {
      let run = readRun(args.jobId, args.runId, settings);
      if (run.kind === "agent" && run.status === "running") {
        try {
          run = await refreshAgentRun(run, settings);
        } catch {
          // keep current snapshot
        }
      }
      return { run };
    }
    case "cron_preview_schedule": {
      const parsed = parseSchedule(args.schedule, args.timezone || "");
      return {
        valid: true,
        description: describeSchedule(args.schedule),
        nextRuns: nextRuns(parsed, args.count || 5, new Date(), args.timezone || ""),
      };
    }
    default:
      throw new Error(`Unknown tool: ${name}`);
  }
}

function handleRequest(msg) {
  if (!msg || typeof msg !== "object") return;
  const hasId = Object.prototype.hasOwnProperty.call(msg, "id") && msg.id !== null;
  const method = msg.method;
  const params = msg.params || {};

  if (method === "notifications/initialized" || method === "notifications/cancelled") {
    return;
  }
  if (method === "initialize") {
    if (hasId) {
      writeMessage({
        jsonrpc: "2.0",
        id: msg.id,
        result: {
          protocolVersion: params.protocolVersion || "2024-11-05",
          capabilities: { tools: {} },
          serverInfo: { name: "t3lite_cron", version: "0.1.0" },
          instructions:
            "Local crontab scheduler for this T3Lite host. Call cron_list before creating jobs, cron_preview_schedule to validate expressions, cron_upsert for both kind='script' and kind='agent' tasks, and cron_run_now / cron_runs / cron_read_run to trigger and inspect runs.",
        },
      });
    }
    return;
  }
  if (method === "ping") {
    if (hasId) writeMessage({ jsonrpc: "2.0", id: msg.id, result: {} });
    return;
  }
  if (method === "tools/list") {
    if (hasId) writeMessage({ jsonrpc: "2.0", id: msg.id, result: { tools: TOOLS } });
    return;
  }
  if (method === "tools/call") {
    const name = params.name;
    const args = params.arguments || {};
    handleTool(name, args)
      .then((result) => {
        if (hasId) {
          writeMessage({
            jsonrpc: "2.0",
            id: msg.id,
            result: {
              content: [{ type: "text", text: JSON.stringify(result, null, 2) }],
            },
          });
        }
      })
      .catch((err) => {
        if (hasId) {
          writeMessage({
            jsonrpc: "2.0",
            id: msg.id,
            result: {
              isError: true,
              content: [{ type: "text", text: err instanceof Error ? err.message : String(err) }],
            },
          });
        }
      });
    return;
  }
  if (hasId) {
    writeMessage({
      jsonrpc: "2.0",
      id: msg.id,
      error: { code: -32601, message: `Method not found: ${method}` },
    });
  }
}

let buffer = Buffer.alloc(0);
process.stdin.on("data", (chunk) => {
  buffer = Buffer.concat([buffer, chunk]);
  while (buffer.length > 0) {
    const headerStart = buffer.subarray(0, 15).toString("utf8");
    if (/^Content-Length:/i.test(headerStart)) {
      useContentLength = true;
      const sep = buffer.indexOf("\r\n\r\n");
      if (sep < 0) return;
      const header = buffer.subarray(0, sep).toString("utf8");
      const m = header.match(/Content-Length:\s*(\d+)/i);
      if (!m) {
        buffer = buffer.subarray(sep + 4);
        continue;
      }
      const len = Number.parseInt(m[1], 10);
      const total = sep + 4 + len;
      if (buffer.length < total) return;
      const body = buffer.subarray(sep + 4, total).toString("utf8");
      buffer = buffer.subarray(total);
      try {
        handleRequest(JSON.parse(body));
      } catch (err) {
        process.stderr.write(`t3lite_cron parse error: ${err}\n`);
      }
    } else {
      const nl = buffer.indexOf("\n");
      if (nl < 0) return;
      const line = buffer.subarray(0, nl).toString("utf8").trim();
      buffer = buffer.subarray(nl + 1);
      if (!line) continue;
      try {
        handleRequest(JSON.parse(line));
      } catch (err) {
        process.stderr.write(`t3lite_cron parse error: ${err}\n`);
      }
    }
  }
});
