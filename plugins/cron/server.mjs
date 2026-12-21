import readline from "node:readline";
import {
  deleteJob,
  executeJob,
  getHostMeta,
  getJob,
  getJobsMtimeMs,
  getSettings,
  listJobs,
  listRuns,
  patchJobFields,
  readRun,
  recoverStaleRuns,
  refreshAgentRun,
  setJobEnabled,
  upsertJob,
} from "./cron-core.mjs";
import { describeSchedule, matchesDate, minuteBucketKey, nextRuns, parseSchedule } from "./cron-expr.mjs";

const activeRuns = new Map();
let cachedSettings = getSettings();
let lastMtimeMs = -1;
let cachedJobs = [];
let lastAgentPollMs = 0;

function reloadJobsIfChanged(force = false) {
  cachedSettings = getSettings();
  const mtime = getJobsMtimeMs(cachedSettings);
  if (force || mtime !== lastMtimeMs) {
    lastMtimeMs = mtime;
    cachedJobs = listJobs({}, cachedSettings);
  }
  return cachedJobs;
}

function isJobRunning(jobId) {
  for (const entry of activeRuns.values()) {
    if (entry.jobId === jobId) return true;
  }
  return false;
}

async function runSchedulerTick() {
  const jobs = reloadJobsIfChanged(false);
  const now = new Date();
  const nowMs = now.getTime();

  for (const job of jobs) {
    if (!job.enabled || job.scheduleError) continue;
    let parsed;
    try {
      parsed = parseSchedule(job.schedule, job.timezone || "");
    } catch {
      continue;
    }

    let due = false;
    let nextBucket = null;
    if (parsed.kind === "every") {
      const lastMs = Number(job.lastFireMs) || 0;
      if (lastMs === 0) {
        // Record initial baseline so newly created @every jobs wait one interval before firing
        patchJobFields(job.id, { lastFireMs: nowMs }, cachedSettings);
        job.lastFireMs = nowMs;
        continue;
      }
      if (nowMs - lastMs >= parsed.intervalMs) {
        due = true;
      }
    } else {
      const bucket = minuteBucketKey(now, job.timezone || "");
      if (bucket !== job.lastMinuteBucket && matchesDate(parsed, now, job.timezone || "")) {
        due = true;
        nextBucket = bucket;
      }
    }

    if (!due) continue;
    if (job.concurrency === "skip" && isJobRunning(job.id)) {
      if (nextBucket) {
        patchJobFields(job.id, { lastMinuteBucket: nextBucket }, cachedSettings);
        job.lastMinuteBucket = nextBucket;
      } else {
        patchJobFields(job.id, { lastFireMs: nowMs }, cachedSettings);
        job.lastFireMs = nowMs;
      }
      continue;
    }
    if (activeRuns.size >= cachedSettings.maxConcurrentRuns) {
      continue;
    }

    if (nextBucket) {
      patchJobFields(job.id, { lastMinuteBucket: nextBucket, lastFireMs: nowMs }, cachedSettings);
      job.lastMinuteBucket = nextBucket;
      job.lastFireMs = nowMs;
    } else {
      patchJobFields(job.id, { lastFireMs: nowMs }, cachedSettings);
      job.lastFireMs = nowMs;
    }
    lastMtimeMs = getJobsMtimeMs(cachedSettings);

    void executeJob(job, {
      trigger: "schedule",
      settings: cachedSettings,
      activeRuns,
    }).catch(() => {});
  }

  // Refresh running agent jobs periodically so UI sees completion status and excerpt.
  if (nowMs - lastAgentPollMs >= 5000) {
    lastAgentPollMs = nowMs;
    const recent = listRuns({ limit: 50 }, cachedSettings);
    for (const run of recent) {
      if (run.kind === "agent" && run.status === "running") {
        void refreshAgentRun(run, cachedSettings).catch(() => {});
      }
    }
  }
}

recoverStaleRuns(cachedSettings);
reloadJobsIfChanged(true);
const schedulerTimer = setInterval(() => {
  void runSchedulerTick();
}, 1000);
schedulerTimer.unref?.();

const HANDLERS = {
  "cron.status": () => ({
    running: true,
    activeRuns: activeRuns.size,
    jobsCount: reloadJobsIfChanged(false).length,
    dataDir: cachedSettings.dataDir,
  }),
  "cron.list": (params) => ({
    jobs: listJobs(params || {}, getSettings()),
    activeRunIds: [...activeRuns.keys()],
  }),
  "cron.get": (params) => ({ job: getJob(params?.jobId, getSettings()) }),
  "cron.upsert": (params) => {
    const job = upsertJob(params?.job || params || {}, getSettings());
    reloadJobsIfChanged(true);
    return { job };
  },
  "cron.delete": (params) => {
    const res = deleteJob(params?.jobId, Boolean(params?.deleteRuns), getSettings());
    reloadJobsIfChanged(true);
    return res;
  },
  "cron.setEnabled": (params) => {
    const job = setJobEnabled(params?.jobId, Boolean(params?.enabled), getSettings());
    reloadJobsIfChanged(true);
    return { job };
  },
  "cron.runNow": async (params) => {
    const settings = getSettings();
    const job = getJob(params?.jobId, settings);
    const { run } = await executeJob(job, {
      trigger: "manual",
      settings,
      activeRuns,
    });
    reloadJobsIfChanged(true);
    return { run };
  },
  "cron.cancelRun": (params) => {
    const runId = String(params?.runId || "").trim();
    const entry = activeRuns.get(runId);
    if (!entry) {
      throw new Error(`No active script run found for ${runId}`);
    }
    entry.cancel();
    return { cancelled: true, runId };
  },
  "cron.runs": async (params) => {
    const settings = getSettings();
    const runs = listRuns(params || {}, settings);
    // opportunistically refresh running agent runs returned in this page
    const updated = await Promise.all(
      runs.map(async (r) => {
        if (r.kind === "agent" && r.status === "running") {
          try {
            return await refreshAgentRun(r, settings);
          } catch {
            return r;
          }
        }
        return r;
      }),
    );
    return { runs: updated };
  },
  "cron.readRun": async (params) => {
    const settings = getSettings();
    let run = readRun(params?.jobId, params?.runId, settings);
    if (run.kind === "agent" && run.status === "running") {
      try {
        run = await refreshAgentRun(run, settings);
      } catch {
        // keep last snapshot
      }
    }
    return { run };
  },
  "cron.preview": (params) => {
    const expr = String(params?.schedule || "").trim();
    const tz = String(params?.timezone || "").trim();
    const count = Number(params?.count) || 5;
    const parsed = parseSchedule(expr, tz);
    return {
      valid: true,
      description: describeSchedule(expr),
      nextRuns: nextRuns(parsed, count, new Date(), tz),
    };
  },
  "cron.hostMeta": async () => getHostMeta(getSettings()),
};

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });

rl.on("line", (line) => {
  const trimmed = line.trim();
  if (!trimmed) return;
  let req;
  try {
    req = JSON.parse(trimmed);
  } catch {
    return;
  }
  const hasId = req && Object.prototype.hasOwnProperty.call(req, "id");
  const handler = req && typeof req.method === "string" ? HANDLERS[req.method] : null;
  if (!handler) {
    if (hasId) {
      process.stdout.write(
        JSON.stringify({
          jsonrpc: "2.0",
          id: req.id,
          error: { code: -32601, message: `Unknown method: ${req?.method}` },
        }) + "\n",
      );
    }
    return;
  }
  Promise.resolve()
    .then(() => handler(req.params))
    .then((result) => {
      if (hasId) {
        process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result }) + "\n");
      }
    })
    .catch((err) => {
      if (hasId) {
        process.stdout.write(
          JSON.stringify({
            jsonrpc: "2.0",
            id: req.id,
            error: { code: -32000, message: err instanceof Error ? err.message : String(err) },
          }) + "\n",
        );
      }
    });
});

rl.on("close", () => {
  clearInterval(schedulerTimer);
  for (const entry of activeRuns.values()) {
    entry.cancel();
  }
});
