import { spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describeSchedule, nextRuns, parseSchedule } from "./cron-expr.mjs";

const MAX_LOG_BYTES = 256 * 1024;
const VALID_RUNTIME_MODES = new Set([
  "approval-required",
  "auto-accept-edits",
  "auto",
  "full-access",
]);

function expandHome(p) {
  if (typeof p !== "string") return "";
  const trimmed = p.trim();
  if (trimmed === "~") return os.homedir();
  if (trimmed.startsWith("~/")) return path.join(os.homedir(), trimmed.slice(2));
  return trimmed;
}

export function loadPluginContext() {
  const ctxPath = process.env.T3LITE_PLUGIN_CONTEXT_CRON || process.env.T3LITE_PLUGIN_CONTEXT_FILE;
  if (!ctxPath) {
    return {
      pluginId: "cron",
      pluginDir: process.cwd(),
      baseDir: "",
      config: {},
      projects: [],
    };
  }
  try {
    const raw = fs.readFileSync(ctxPath, "utf8");
    const parsed = JSON.parse(raw);
    return {
      pluginId: parsed.pluginId || "cron",
      pluginDir: parsed.pluginDir || process.cwd(),
      baseDir: parsed.baseDir || "",
      config: parsed.config && typeof parsed.config === "object" ? parsed.config : {},
      projects: Array.isArray(parsed.projects) ? parsed.projects : [],
    };
  } catch {
    return {
      pluginId: "cron",
      pluginDir: process.cwd(),
      baseDir: "",
      config: {},
      projects: [],
    };
  }
}

export function getSettings(ctx = loadPluginContext()) {
  const cfg = ctx.config || {};
  const dataDir = expandHome(cfg.dataDir) || path.join(os.homedir(), ".local", "share", "t3lite", "cron");
  const defaultShell =
    expandHome(cfg.defaultShell) ||
    process.env.SHELL ||
    (fs.existsSync("/bin/zsh") ? "/bin/zsh" : "/bin/sh");
  const toPosInt = (val, fallback, min, max) => {
    const n = Number.parseInt(String(val ?? ""), 10);
    if (!Number.isFinite(n) || n < min) return fallback;
    return Math.min(max, n);
  };
  return {
    dataDir,
    defaultShell,
    maxConcurrentRuns: toPosInt(cfg.maxConcurrentRuns, 4, 1, 32),
    defaultTimeoutSec: toPosInt(cfg.defaultTimeoutSec, 300, 5, 86400),
    maxRunsPerJob: toPosInt(cfg.maxRunsPerJob, 50, 5, 500),
    projects: ctx.projects || [],
  };
}

function jobsFilePath(settings) {
  return path.join(settings.dataDir, "jobs.json");
}

function runsDirForJob(settings, jobId) {
  return path.join(settings.dataDir, "runs", jobId);
}

function safeId(raw, prefix = "job") {
  const s = typeof raw === "string" ? raw.trim() : "";
  if (/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(s)) return s;
  return `${prefix}-${crypto.randomBytes(6).toString("hex")}`;
}

function atomicWriteJson(filePath, data) {
  const dir = path.dirname(filePath);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmp = path.join(dir, `.${path.basename(filePath)}.${process.pid}.${crypto.randomBytes(4).toString("hex")}.tmp`);
  fs.writeFileSync(tmp, JSON.stringify(data, null, 2) + "\n", { mode: 0o600 });
  fs.renameSync(tmp, filePath);
}

export function getJobsMtimeMs(settings = getSettings()) {
  try {
    return fs.statSync(jobsFilePath(settings)).mtimeMs;
  } catch {
    return 0;
  }
}

function readJobsRaw(settings) {
  const file = jobsFilePath(settings);
  if (!fs.existsSync(file)) return [];
  try {
    const parsed = JSON.parse(fs.readFileSync(file, "utf8"));
    return Array.isArray(parsed.jobs) ? parsed.jobs : [];
  } catch {
    return [];
  }
}

function writeJobsRaw(settings, jobs) {
  atomicWriteJson(jobsFilePath(settings), { version: 1, jobs });
}

function enrichJob(job) {
  let next = null;
  let scheduleError = "";
  let description = "";
  try {
    const parsed = parseSchedule(job.schedule, job.timezone || "");
    description = describeSchedule(job.schedule);
    if (job.enabled) {
      next = nextRuns(parsed, 1, new Date(), job.timezone || "")[0] || null;
    }
  } catch (err) {
    scheduleError = err instanceof Error ? err.message : String(err);
  }
  return {
    ...job,
    scheduleDescription: description,
    scheduleError,
    nextRunAt: next,
  };
}

export function listJobs(opts = {}, settings = getSettings()) {
  let jobs = readJobsRaw(settings);
  if (opts.kind === "script" || opts.kind === "agent") {
    jobs = jobs.filter((j) => j.kind === opts.kind);
  }
  if (typeof opts.enabled === "boolean") {
    jobs = jobs.filter((j) => Boolean(j.enabled) === opts.enabled);
  }
  const q = typeof opts.query === "string" ? opts.query.trim().toLowerCase() : "";
  if (q) {
    jobs = jobs.filter((j) => {
      const hay = [
        j.name,
        j.description,
        j.schedule,
        j.kind,
        j.script?.command,
        j.agent?.prompt,
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();
      return hay.includes(q);
    });
  }
  return jobs
    .map(enrichJob)
    .sort((a, b) => String(a.name || "").localeCompare(String(b.name || "")));
}

export function getJob(jobId, settings = getSettings()) {
  const id = String(jobId || "").trim();
  if (!id) throw new Error("jobId is required");
  const found = readJobsRaw(settings).find((j) => j.id === id);
  if (!found) throw new Error(`Job not found: ${id}`);
  return enrichJob(found);
}

export function upsertJob(input, settings = getSettings()) {
  if (!input || typeof input !== "object") throw new Error("Job object is required");
  const name = typeof input.name === "string" ? input.name.trim() : "";
  if (!name) throw new Error("Job name is required");
  const schedule = typeof input.schedule === "string" ? input.schedule.trim() : "";
  const timezone = typeof input.timezone === "string" ? input.timezone.trim() : "";
  parseSchedule(schedule, timezone);

  const kind = input.kind === "agent" ? "agent" : input.kind === "script" ? "script" : "";
  if (!kind) throw new Error("Job kind must be 'script' or 'agent'");

  const jobs = readJobsRaw(settings);
  const existingIdx = input.id ? jobs.findIndex((j) => j.id === input.id) : -1;
  const existing = existingIdx >= 0 ? jobs[existingIdx] : null;
  const now = new Date().toISOString();

  const concurrency = input.concurrency === "allow" ? "allow" : "skip";
  const job = {
    id: existing ? existing.id : safeId(input.id, "job"),
    name,
    description: typeof input.description === "string" ? input.description.trim() : (existing?.description || ""),
    kind,
    schedule,
    timezone,
    enabled: typeof input.enabled === "boolean" ? input.enabled : (existing ? Boolean(existing.enabled) : true),
    concurrency,
    createdAt: existing?.createdAt || now,
    updatedAt: now,
    lastRunAt: existing?.lastRunAt || null,
    lastRunId: existing?.lastRunId || null,
    lastRunStatus: existing?.lastRunStatus || null,
    lastMinuteBucket: existing && existing.schedule === schedule && existing.timezone === timezone
      ? existing.lastMinuteBucket || null
      : null,
    lastFireMs: existing && existing.schedule === schedule ? existing.lastFireMs || 0 : 0,
  };

  if (kind === "script") {
    const s = input.script && typeof input.script === "object" ? input.script : {};
    const command = typeof s.command === "string" ? s.command : (existing?.script?.command || "");
    if (!command.trim()) throw new Error("script.command is required");
    const env = {};
    if (s.env && typeof s.env === "object" && !Array.isArray(s.env)) {
      for (const [k, v] of Object.entries(s.env)) {
        if (k && typeof v === "string") env[k] = v;
      }
    }
    const timeoutSec = Number.parseInt(String(s.timeoutSec ?? existing?.script?.timeoutSec ?? settings.defaultTimeoutSec), 10);
    job.script = {
      command,
      cwd: typeof s.cwd === "string" ? s.cwd.trim() : "",
      projectId: typeof s.projectId === "string" ? s.projectId.trim() : "",
      shell: typeof s.shell === "string" ? s.shell.trim() : "",
      timeoutSec: Number.isFinite(timeoutSec) && timeoutSec >= 5 ? Math.min(timeoutSec, 86400) : settings.defaultTimeoutSec,
      env,
    };
  } else {
    const a = input.agent && typeof input.agent === "object" ? input.agent : {};
    const prompt = typeof a.prompt === "string" ? a.prompt : (existing?.agent?.prompt || "");
    if (!prompt.trim()) throw new Error("agent.prompt is required");
    const runtimeMode = VALID_RUNTIME_MODES.has(a.runtimeMode) ? a.runtimeMode : "full-access";
    const threadMode = a.threadMode === "reuse" ? "reuse" : "new";
    job.agent = {
      prompt,
      projectId: typeof a.projectId === "string" ? a.projectId.trim() : "",
      cwd: typeof a.cwd === "string" ? a.cwd.trim() : "",
      providerInstanceId: typeof a.providerInstanceId === "string" ? a.providerInstanceId.trim() : "",
      model: typeof a.model === "string" ? a.model.trim() : "",
      runtimeMode,
      interactionMode: a.interactionMode === "plan" ? "plan" : "default",
      threadMode,
      threadId: threadMode === "reuse" && typeof a.threadId === "string" ? a.threadId.trim() : (threadMode === "reuse" ? existing?.agent?.threadId || "" : ""),
    };
  }

  if (existingIdx >= 0) {
    jobs[existingIdx] = job;
  } else {
    jobs.push(job);
  }
  writeJobsRaw(settings, jobs);
  return enrichJob(job);
}

export function patchJobFields(jobId, patch, settings = getSettings()) {
  const jobs = readJobsRaw(settings);
  const idx = jobs.findIndex((j) => j.id === jobId);
  if (idx < 0) return null;
  const current = jobs[idx];
  const next = { ...current, ...patch };
  if (patch.agent && current.agent) {
    next.agent = { ...current.agent, ...patch.agent };
  }
  jobs[idx] = next;
  writeJobsRaw(settings, jobs);
  return next;
}

export function setJobEnabled(jobId, enabled, settings = getSettings()) {
  const id = String(jobId || "").trim();
  const updated = patchJobFields(
    id,
    { enabled: Boolean(enabled), updatedAt: new Date().toISOString() },
    settings,
  );
  if (!updated) throw new Error(`Job not found: ${id}`);
  return enrichJob(updated);
}

export function deleteJob(jobId, deleteRuns = false, settings = getSettings()) {
  const id = String(jobId || "").trim();
  if (!id) throw new Error("jobId is required");
  const jobs = readJobsRaw(settings);
  const next = jobs.filter((j) => j.id !== id);
  if (next.length === jobs.length) throw new Error(`Job not found: ${id}`);
  writeJobsRaw(settings, next);
  if (deleteRuns) {
    fs.rmSync(runsDirForJob(settings, id), { recursive: true, force: true });
  }
  return { deleted: true, jobId: id };
}

function capOutput(str) {
  if (typeof str !== "string") return "";
  const buf = Buffer.from(str, "utf8");
  if (buf.length <= MAX_LOG_BYTES) return str;
  return buf.subarray(buf.length - MAX_LOG_BYTES).toString("utf8") + "\n...[truncated]";
}

function appendBounded(buf, chunk) {
  const next = Buffer.concat([buf, chunk]);
  if (next.length <= MAX_LOG_BYTES) return { buf: next, truncated: false };
  return { buf: next.subarray(next.length - MAX_LOG_BYTES), truncated: true };
}

function saveRun(settings, run) {
  const file = path.join(runsDirForJob(settings, run.jobId), `${run.runId}.json`);
  atomicWriteJson(file, run);
  pruneRuns(settings, run.jobId);
}

function pruneRuns(settings, jobId) {
  const dir = runsDirForJob(settings, jobId);
  if (!fs.existsSync(dir)) return;
  const entries = fs
    .readdirSync(dir)
    .filter((f) => f.endsWith(".json"))
    .map((f) => {
      const full = path.join(dir, f);
      let mtime = 0;
      try {
        mtime = fs.statSync(full).mtimeMs;
      } catch {
        // ignore
      }
      return { full, mtime };
    })
    .sort((a, b) => b.mtime - a.mtime);
  for (let i = settings.maxRunsPerJob; i < entries.length; i++) {
    try {
      fs.unlinkSync(entries[i].full);
    } catch {
      // ignore
    }
  }
}

export function listRuns(opts = {}, settings = getSettings()) {
  const limit = Math.max(1, Math.min(200, Number(opts.limit) || 40));
  const root = path.join(settings.dataDir, "runs");
  if (!fs.existsSync(root)) return [];
  const jobIds = opts.jobId
    ? [safeId(opts.jobId, "invalid")]
    : fs
        .readdirSync(root, { withFileTypes: true })
        .filter((d) => d.isDirectory())
        .map((d) => d.name);

  const runs = [];
  for (const jid of jobIds) {
    const dir = path.join(root, jid);
    if (!fs.existsSync(dir)) continue;
    for (const file of fs.readdirSync(dir)) {
      if (!file.endsWith(".json")) continue;
      try {
        const parsed = JSON.parse(fs.readFileSync(path.join(dir, file), "utf8"));
        // Return lightweight summary without full stdout/stderr blobs.
        runs.push({
          runId: parsed.runId,
          jobId: parsed.jobId,
          jobName: parsed.jobName,
          kind: parsed.kind,
          trigger: parsed.trigger,
          status: parsed.status,
          startedAt: parsed.startedAt,
          completedAt: parsed.completedAt || null,
          durationMs: parsed.durationMs ?? null,
          exitCode: parsed.exitCode ?? null,
          signal: parsed.signal || null,
          error: parsed.error || "",
          threadId: parsed.threadId || "",
          providerInstanceId: parsed.providerInstanceId || "",
          model: parsed.model || "",
          assistantExcerpt: parsed.assistantExcerpt || "",
        });
      } catch {
        // ignore corrupt log
      }
    }
  }
  return runs
    .sort((a, b) => String(b.startedAt || "").localeCompare(String(a.startedAt || "")))
    .slice(0, limit);
}

export function readRun(jobId, runId, settings = getSettings()) {
  const jid = safeId(jobId, "invalid");
  const rid = safeId(runId, "invalid");
  const file = path.join(runsDirForJob(settings, jid), `${rid}.json`);
  if (!fs.existsSync(file)) throw new Error(`Run not found: ${rid}`);
  return JSON.parse(fs.readFileSync(file, "utf8"));
}

export async function callHost(method, params = {}) {
  const endpoint = process.env.T3LITE_HOST_ENDPOINT;
  const token = process.env.T3LITE_HOST_TOKEN;
  if (!endpoint || !token) {
    throw new Error("T3Lite host bridge is unavailable in this environment");
  }
  const resp = await fetch(endpoint, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${token}`,
    },
    body: JSON.stringify({ method, params }),
  });
  const text = await resp.text();
  let json;
  try {
    json = JSON.parse(text);
  } catch {
    throw new Error(`Host bridge returned non-JSON response (HTTP ${resp.status})`);
  }
  if (!resp.ok) {
    throw new Error(json?.error || `Host bridge request failed (HTTP ${resp.status})`);
  }
  return json;
}

function reportAudit(record) {
  const endpoint = process.env.T3LITE_HOST_ENDPOINT;
  const token = process.env.T3LITE_HOST_TOKEN;
  if (!endpoint || !token || !endpoint.endsWith("/call")) return;
  const auditUrl = `${endpoint.slice(0, -"/call".length)}/audit`;
  fetch(auditUrl, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${token}`,
    },
    body: JSON.stringify({ pluginId: "cron", ...record }),
    signal: typeof AbortSignal !== "undefined" && AbortSignal.timeout ? AbortSignal.timeout(2000) : undefined,
  }).catch(() => {});
}

export async function getHostMeta(settings = getSettings()) {
  let projects = settings.projects || [];
  let providers = [];
  let defaultModelSelection = null;
  let hostAvailable = Boolean(process.env.T3LITE_HOST_ENDPOINT && process.env.T3LITE_HOST_TOKEN);
  if (hostAvailable) {
    try {
      const [projRes, provRes] = await Promise.all([
        callHost("core.workspace.listProjects", {}),
        callHost("core.workspace.listProviders", {}),
      ]);
      if (Array.isArray(projRes?.projects)) projects = projRes.projects;
      if (Array.isArray(provRes?.providers)) providers = provRes.providers;
      defaultModelSelection = provRes?.defaultModelSelection || null;
    } catch {
      hostAvailable = false;
    }
  }
  return {
    hostAvailable,
    projects,
    providers,
    defaultModelSelection,
    defaultShell: settings.defaultShell,
    dataDir: settings.dataDir,
    maxConcurrentRuns: settings.maxConcurrentRuns,
    defaultTimeoutSec: settings.defaultTimeoutSec,
  };
}

export function recoverStaleRuns(settings = getSettings()) {
  const root = path.join(settings.dataDir, "runs");
  if (!fs.existsSync(root)) return 0;
  let recovered = 0;
  for (const dirEntry of fs.readdirSync(root, { withFileTypes: true })) {
    if (!dirEntry.isDirectory()) continue;
    const jobDir = path.join(root, dirEntry.name);
    for (const file of fs.readdirSync(jobDir)) {
      if (!file.endsWith(".json")) continue;
      const full = path.join(jobDir, file);
      try {
        const run = JSON.parse(fs.readFileSync(full, "utf8"));
        if (run.kind === "script" && run.status === "running") {
          run.status = "interrupted";
          run.completedAt = new Date().toISOString();
          run.error = run.error || "Interrupted by scheduler restart";
          atomicWriteJson(full, run);
          recovered++;
        }
      } catch {
        // ignore
      }
    }
  }
  return recovered;
}

export async function refreshAgentRun(run, settings = getSettings()) {
  if (!run || run.kind !== "agent" || !run.threadId || run.status !== "running") {
    return run;
  }
  const statusRes = await callHost("core.threads.get", { threadId: run.threadId });
  const rawStatus = String(statusRes?.latestRunStatus || statusRes?.status || "").toLowerCase();
  const excerpt = capOutput(String(statusRes?.lastAssistantMessage || ""));
  let nextStatus = run.status;
  if (rawStatus === "completed" || rawStatus === "succeeded") {
    nextStatus = "succeeded";
  } else if (rawStatus === "failed" || rawStatus === "error" || rawStatus === "limited") {
    nextStatus = "failed";
  } else if (rawStatus === "cancelled" || rawStatus === "interrupted") {
    nextStatus = "cancelled";
  }
  if (nextStatus !== run.status || excerpt !== (run.assistantExcerpt || "")) {
    const full = (() => {
      try {
        return readRun(run.jobId, run.runId, settings);
      } catch {
        return { ...run };
      }
    })();
    full.status = nextStatus;
    full.assistantExcerpt = excerpt;
    if (statusRes?.lastError) full.error = String(statusRes.lastError);
    if (nextStatus !== "running") {
      full.completedAt = statusRes?.completedAt || new Date().toISOString();
      full.durationMs = Math.max(
        0,
        new Date(full.completedAt).getTime() - new Date(full.startedAt).getTime(),
      );
      patchJobFields(run.jobId, { lastRunStatus: nextStatus }, settings);
    }
    saveRun(settings, full);
    return full;
  }
  return run;
}

function resolveProjectRoot(projectId, settings) {
  if (!projectId) return "";
  const match = (settings.projects || []).find((p) => p.id === projectId);
  return match?.workspaceRoot || "";
}

function killProcessGroup(pid, signal) {
  if (!pid) return;
  try {
    process.kill(-pid, signal);
  } catch {
    try {
      process.kill(pid, signal);
    } catch {
      // process already gone
    }
  }
}

export async function executeJob(job, opts = {}) {
  const settings = opts.settings || getSettings();
  const activeRuns = opts.activeRuns || new Map();
  const trigger = opts.trigger || "schedule";
  const startedMs = Date.now();
  const startedAt = new Date(startedMs).toISOString();
  const runId = `run-${startedMs}-${crypto.randomBytes(3).toString("hex")}`;

  const run = {
    runId,
    jobId: job.id,
    jobName: job.name,
    kind: job.kind,
    trigger,
    status: "running",
    startedAt,
    completedAt: null,
    durationMs: null,
    exitCode: null,
    signal: null,
    error: "",
    stdout: "",
    stderr: "",
    threadId: "",
    providerInstanceId: "",
    model: "",
    assistantExcerpt: "",
  };
  saveRun(settings, run);
  patchJobFields(
    job.id,
    { lastRunAt: startedAt, lastRunId: runId, lastRunStatus: "running" },
    settings,
  );

  if (job.kind === "agent") {
    try {
      const a = job.agent || {};
      const createPayload = {
        projectId: a.projectId || "",
        cwd: a.cwd || "",
        title: `[Cron] ${job.name}`,
        prompt: a.prompt || "",
        providerInstanceId: a.providerInstanceId || "",
        model: a.model || "",
        runtimeMode: a.runtimeMode || "full-access",
        interactionMode: a.interactionMode || "default",
        runKey: runId,
      };
      let launchRes;
      if (a.threadMode === "reuse" && a.threadId) {
        try {
          launchRes = await callHost("core.threads.sendMessage", {
            threadId: a.threadId,
            prompt: a.prompt || "",
            providerInstanceId: a.providerInstanceId || "",
            model: a.model || "",
            runtimeMode: a.runtimeMode || "full-access",
            interactionMode: a.interactionMode || "default",
            runKey: runId,
          });
        } catch {
          launchRes = await callHost("core.threads.create", createPayload);
        }
      } else {
        launchRes = await callHost("core.threads.create", createPayload);
      }
      run.threadId = String(launchRes?.threadId || "");
      run.providerInstanceId = String(launchRes?.providerInstanceId || "");
      run.model = String(launchRes?.model || "");
      saveRun(settings, run);
      if (a.threadMode === "reuse" && run.threadId && run.threadId !== a.threadId) {
        patchJobFields(job.id, { agent: { threadId: run.threadId } }, settings);
      }
      reportAudit({
        channel: trigger === "schedule" ? "schedule" : "plugin",
        action: "cron.execute:agent",
        status: "ok",
        durationMs: Math.max(0, Date.now() - startedMs),
        actorType: trigger === "schedule" ? "system" : "plugin",
        actorId: job.id,
        actorLabel: job.name,
        threadId: run.threadId,
        providerInstanceId: run.providerInstanceId,
        model: run.model,
        paramsSummary: {
          jobId: job.id,
          jobName: job.name,
          trigger,
          threadMode: a.threadMode || "new",
        },
        resultSummary: {
          runId,
          threadId: run.threadId,
          status: run.status,
        },
      });
      return { run, wait: Promise.resolve(run) };
    } catch (err) {
      const completedAt = new Date().toISOString();
      run.status = "failed";
      run.completedAt = completedAt;
      run.durationMs = Math.max(0, new Date(completedAt).getTime() - startedMs);
      run.error = err instanceof Error ? err.message : String(err);
      saveRun(settings, run);
      patchJobFields(job.id, { lastRunStatus: "failed" }, settings);
      reportAudit({
        channel: trigger === "schedule" ? "schedule" : "plugin",
        action: "cron.execute:agent",
        status: "error",
        durationMs: run.durationMs,
        actorType: trigger === "schedule" ? "system" : "plugin",
        actorId: job.id,
        actorLabel: job.name,
        paramsSummary: {
          jobId: job.id,
          jobName: job.name,
          trigger,
          threadMode: (job.agent || {}).threadMode || "new",
        },
        error: run.error,
      });
      return { run, wait: Promise.resolve(run) };
    }
  }

  // Script job execution.
  const s = job.script || {};
  const shell = expandHome(s.shell) || settings.defaultShell;
  let cwd = expandHome(s.cwd);
  if (!cwd && s.projectId) {
    cwd = resolveProjectRoot(s.projectId, settings);
  }
  if (!cwd) {
    cwd = os.homedir();
  }
  const timeoutSec = Math.max(5, Number(s.timeoutSec) || settings.defaultTimeoutSec);
  const env = {
    ...process.env,
    T3LITE_CRON_JOB_ID: job.id,
    T3LITE_CRON_JOB_NAME: job.name,
    T3LITE_CRON_RUN_ID: runId,
    T3LITE_CRON_TRIGGER: trigger,
    ...(s.env || {}),
  };

  let child;
  try {
    child = spawn(shell, ["-lc", s.command || ""], {
      cwd,
      env,
      detached: true,
      stdio: ["ignore", "pipe", "pipe"],
    });
  } catch (err) {
    const completedAt = new Date().toISOString();
    run.status = "failed";
    run.completedAt = completedAt;
    run.durationMs = Math.max(0, new Date(completedAt).getTime() - startedMs);
    run.error = err instanceof Error ? err.message : String(err);
    saveRun(settings, run);
    patchJobFields(job.id, { lastRunStatus: "failed" }, settings);
    reportAudit({
      channel: trigger === "schedule" ? "schedule" : "plugin",
      action: "cron.execute:script",
      status: "error",
      durationMs: run.durationMs,
      actorType: trigger === "schedule" ? "system" : "plugin",
      actorId: job.id,
      actorLabel: job.name,
      paramsSummary: { jobId: job.id, jobName: job.name, trigger, cwd, command: s.command || "" },
      resultSummary: { runId, status: "failed" },
      error: run.error,
    });
    return { run, wait: Promise.resolve(run) };
  }

  let stdoutBuf = Buffer.alloc(0);
  let stderrBuf = Buffer.alloc(0);
  let stdoutTrunc = false;
  let stderrTrunc = false;
  let timedOut = false;
  let cancelled = false;
  let killTimer = null;

  const entry = {
    runId,
    jobId: job.id,
    pid: child.pid,
    cancel: () => {
      cancelled = true;
      killProcessGroup(child.pid, "SIGTERM");
      if (!killTimer) {
        killTimer = setTimeout(() => killProcessGroup(child.pid, "SIGKILL"), 3000);
        killTimer.unref?.();
      }
    },
  };
  activeRuns.set(runId, entry);

  const timeoutHandle = setTimeout(() => {
    timedOut = true;
    killProcessGroup(child.pid, "SIGTERM");
    killTimer = setTimeout(() => killProcessGroup(child.pid, "SIGKILL"), 3000);
    killTimer.unref?.();
  }, timeoutSec * 1000);
  timeoutHandle.unref?.();

  child.stdout?.on("data", (chunk) => {
    const res = appendBounded(stdoutBuf, chunk);
    stdoutBuf = res.buf;
    if (res.truncated) stdoutTrunc = true;
  });
  child.stderr?.on("data", (chunk) => {
    const res = appendBounded(stderrBuf, chunk);
    stderrBuf = res.buf;
    if (res.truncated) stderrTrunc = true;
  });

  const wait = new Promise((resolve) => {
    const finish = (code, signal, spawnErr) => {
      clearTimeout(timeoutHandle);
      if (killTimer) clearTimeout(killTimer);
      activeRuns.delete(runId);

      const completedAt = new Date().toISOString();
      run.completedAt = completedAt;
      run.durationMs = Math.max(0, new Date(completedAt).getTime() - startedMs);
      run.exitCode = code ?? null;
      run.signal = signal || null;
      run.stdout = stdoutBuf.toString("utf8") + (stdoutTrunc ? "\n...[truncated]" : "");
      run.stderr = stderrBuf.toString("utf8") + (stderrTrunc ? "\n...[truncated]" : "");
      if (spawnErr) {
        run.status = "failed";
        run.error = spawnErr instanceof Error ? spawnErr.message : String(spawnErr);
      } else if (cancelled) {
        run.status = "cancelled";
        run.error = "Cancelled by user";
      } else if (timedOut) {
        run.status = "timed_out";
        run.error = `Timed out after ${timeoutSec}s`;
      } else if (code === 0) {
        run.status = "succeeded";
      } else {
        run.status = "failed";
        run.error = signal ? `Terminated by signal ${signal}` : `Exited with code ${code}`;
      }
      saveRun(settings, run);
      patchJobFields(job.id, { lastRunStatus: run.status }, settings);
      reportAudit({
        channel: trigger === "schedule" ? "schedule" : "plugin",
        action: "cron.execute:script",
        status: run.status === "succeeded" ? "ok" : run.status === "timed_out" ? "timeout" : "error",
        durationMs: run.durationMs,
        actorType: trigger === "schedule" ? "system" : "plugin",
        actorId: job.id,
        actorLabel: job.name,
        paramsSummary: { jobId: job.id, jobName: job.name, trigger, cwd, command: s.command || "" },
        resultSummary: { runId, exitCode: run.exitCode, signal: run.signal, status: run.status },
        error: run.error,
      });
      resolve(run);
    };

    child.once("error", (err) => finish(null, null, err));
    child.once("close", (code, signal) => finish(code, signal, null));
  });

  return { run, wait };
}
