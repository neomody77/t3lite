import { execFile } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";

const DEFAULT_TIMEOUT_MS = 25_000;
const CLONE_TIMEOUT_MS = 180_000;
const GIT_TIMEOUT_MS = 3_000;
const MAX_BUFFER_BYTES = 8 * 1024 * 1024;
const DEFAULT_DIFF_MAX_BYTES = 400_000;
const HARD_DIFF_MAX_BYTES = 2_000_000;
const DEFAULT_LIST_LIMIT = 30;
const DEFAULT_CACHE_TTL_SEC = 30;
const EXTRA_PATH_DIRS = ["/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"];
const FALLBACK_GH_PATHS = [
  "/opt/homebrew/bin/gh",
  "/usr/local/bin/gh",
  "/usr/bin/gh",
  path.join(os.homedir(), ".local/bin/gh"),
];

const PR_STATES = new Set(["open", "closed", "merged", "all"]);
const ISSUE_STATES = new Set(["open", "closed", "all"]);
const REVIEW_EVENTS = new Set(["comment", "approve", "request-changes"]);
const MERGE_METHODS = new Set(["squash", "merge", "rebase"]);
const CLOSE_REASONS = new Set(["completed", "not planned"]);

const PR_LIST_FIELDS = [
  "number",
  "title",
  "state",
  "isDraft",
  "author",
  "headRefName",
  "baseRefName",
  "labels",
  "reviewDecision",
  "updatedAt",
  "createdAt",
  "url",
  "additions",
  "deletions",
  "changedFiles",
  "comments",
  "statusCheckRollup",
].join(",");

const PR_VIEW_FIELDS = [
  "number",
  "title",
  "body",
  "state",
  "isDraft",
  "author",
  "assignees",
  "headRefName",
  "baseRefName",
  "labels",
  "reviewDecision",
  "reviewRequests",
  "reviews",
  "latestReviews",
  "comments",
  "commits",
  "files",
  "additions",
  "deletions",
  "changedFiles",
  "mergeable",
  "mergeStateStatus",
  "mergedAt",
  "mergedBy",
  "closedAt",
  "createdAt",
  "updatedAt",
  "url",
  "statusCheckRollup",
  "milestone",
].join(",");

const ISSUE_LIST_FIELDS = [
  "number",
  "title",
  "state",
  "stateReason",
  "author",
  "labels",
  "assignees",
  "milestone",
  "updatedAt",
  "createdAt",
  "url",
  "comments",
].join(",");

const ISSUE_VIEW_FIELDS = [
  "number",
  "title",
  "body",
  "state",
  "stateReason",
  "author",
  "labels",
  "assignees",
  "milestone",
  "comments",
  "closedAt",
  "createdAt",
  "updatedAt",
  "url",
  "closedByPullRequestsReferences",
].join(",");

function expandHome(p) {
  if (typeof p !== "string") return "";
  const trimmed = p.trim();
  if (trimmed === "~") return os.homedir();
  if (trimmed.startsWith("~/")) return path.join(os.homedir(), trimmed.slice(2));
  return trimmed;
}

function isRunnableFile(filePath) {
  if (!filePath) return false;
  try {
    const stat = fs.statSync(filePath);
    if (!stat.isFile()) return false;
    fs.accessSync(filePath, fs.constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

export function loadPluginContext() {
  const ctxPath = process.env.T3LITE_PLUGIN_CONTEXT_GITHUB || process.env.T3LITE_PLUGIN_CONTEXT_FILE;
  if (!ctxPath) {
    return {
      pluginId: "github",
      pluginDir: process.cwd(),
      baseDir: "",
      config: {},
      projects: [],
      _fromEnv: true,
    };
  }
  try {
    const parsed = JSON.parse(fs.readFileSync(ctxPath, "utf8"));
    return {
      pluginId: parsed.pluginId || "github",
      pluginDir: parsed.pluginDir || process.cwd(),
      baseDir: parsed.baseDir || "",
      config: parsed.config && typeof parsed.config === "object" ? parsed.config : {},
      projects: Array.isArray(parsed.projects) ? parsed.projects : [],
      _fromEnv: true,
    };
  } catch {
    return {
      pluginId: "github",
      pluginDir: process.cwd(),
      baseDir: "",
      config: {},
      projects: [],
      _fromEnv: true,
    };
  }
}

export function resolveGhBinary(cfg = {}) {
  const configured = expandHome(cfg?.ghBinary);
  if (configured) {
    if (isRunnableFile(configured)) return configured;
    return configured;
  }
  const envBin = expandHome(process.env.GH_BIN);
  if (envBin && isRunnableFile(envBin)) {
    return envBin;
  }
  const pathEnv = process.env.PATH || "";
  for (const dir of pathEnv.split(path.delimiter)) {
    if (!dir) continue;
    const candidate = path.join(dir, "gh");
    if (isRunnableFile(candidate)) return candidate;
  }
  for (const candidate of FALLBACK_GH_PATHS) {
    if (isRunnableFile(candidate)) return candidate;
  }
  return "";
}

export function buildExecEnv(baseEnv = process.env) {
  const current = String(baseEnv.PATH || "")
    .split(path.delimiter)
    .filter(Boolean);
  const seen = new Set(current);
  const merged = [...current];
  for (const dir of EXTRA_PATH_DIRS) {
    if (!seen.has(dir)) {
      merged.push(dir);
      seen.add(dir);
    }
  }
  return {
    ...baseEnv,
    PATH: merged.join(path.delimiter),
    GH_PROMPT_DISABLED: "1",
    NO_COLOR: "1",
    GIT_TERMINAL_PROMPT: "0",
  };
}

function defaultExecFile(file, args, options) {
  return new Promise((resolve, reject) => {
    execFile(
      file,
      args,
      {
        shell: false,
        maxBuffer: MAX_BUFFER_BYTES,
        ...options,
      },
      (error, stdout, stderr) => {
        if (error) {
          error.stdout = stdout ?? "";
          error.stderr = stderr ?? "";
          reject(error);
          return;
        }
        resolve({ stdout: stdout ?? "", stderr: stderr ?? "" });
      },
    );
  });
}

function toClampedInt(value, fallback, min, max) {
  const n = Number.parseInt(String(value ?? ""), 10);
  if (!Number.isFinite(n)) return fallback;
  return Math.max(min, Math.min(max, n));
}

export function normalizeRepo(raw) {
  if (typeof raw !== "string") {
    throw new Error("Repository is required (expected owner/repo).");
  }
  const trimmed = raw.trim().replace(/\.git$/i, "").replace(/\/+$/, "");
  if (!trimmed) {
    throw new Error("Repository is required (expected owner/repo).");
  }
  const parts = trimmed.split("/");
  if (parts.length !== 2 && parts.length !== 3) {
    throw new Error(`Invalid repository "${raw}". Expected owner/repo or host/owner/repo.`);
  }
  for (const part of parts) {
    if (!part || part.startsWith("-") || part === "." || part === "..") {
      throw new Error(`Invalid repository segment "${part}" in "${raw}".`);
    }
  }
  if (parts.length === 2) {
    if (!/^[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+$/.test(trimmed)) {
      throw new Error(`Invalid repository "${raw}". Expected owner/repo.`);
    }
  } else if (!/^[A-Za-z0-9.-]+\/[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+$/.test(trimmed)) {
    throw new Error(`Invalid repository "${raw}". Expected host/owner/repo.`);
  }
  return trimmed;
}

export function normalizeNumber(raw, label = "number") {
  const str = String(raw ?? "").trim().replace(/^#/, "");
  if (!/^\d+$/.test(str)) {
    throw new Error(`Invalid ${label}: "${raw}". Expected a positive integer.`);
  }
  const num = Number.parseInt(str, 10);
  if (!Number.isSafeInteger(num) || num < 1 || num > 999_999_999) {
    throw new Error(`Invalid ${label}: "${raw}". Must be between 1 and 999999999.`);
  }
  return num;
}

export function normalizeBranch(raw, label = "branch") {
  if (typeof raw !== "string") {
    throw new Error(`Invalid ${label}.`);
  }
  const trimmed = raw.trim();
  if (!trimmed) {
    throw new Error(`Invalid ${label}: cannot be empty.`);
  }
  if (trimmed.startsWith("-")) {
    throw new Error(`Invalid ${label} "${trimmed}": cannot start with "-".`);
  }
  if (/[\s\x00-\x1f\x7f]/.test(trimmed)) {
    throw new Error(`Invalid ${label} "${trimmed}": contains whitespace or control characters.`);
  }
  return trimmed;
}

export function normalizeStringList(raw, label = "value") {
  if (raw === undefined || raw === null || raw === "") return [];
  const items = Array.isArray(raw) ? raw : String(raw).split(",");
  const out = [];
  const seen = new Set();
  for (const item of items) {
    const s = String(item ?? "").trim();
    if (!s) continue;
    if (s.startsWith("-")) {
      throw new Error(`Invalid ${label} "${s}": cannot start with "-".`);
    }
    if (!seen.has(s)) {
      seen.add(s);
      out.push(s);
    }
  }
  return out;
}

export function parseGitHubRemoteUrl(rawUrl) {
  if (typeof rawUrl !== "string") return null;
  const trimmed = rawUrl.trim();
  if (!trimmed) return null;

  let host = "";
  let pathPart = "";

  const scpMatch = /^(?:[^@\s/:]+@)?([A-Za-z0-9.-]+):([^/].*)$/.exec(trimmed);
  if (scpMatch && !trimmed.includes("://")) {
    host = scpMatch[1].toLowerCase();
    pathPart = scpMatch[2];
  } else {
    let parsed;
    try {
      parsed = new URL(trimmed);
    } catch {
      return null;
    }
    if (!["https:", "http:", "ssh:", "git:"].includes(parsed.protocol)) {
      return null;
    }
    host = parsed.hostname.toLowerCase();
    pathPart = parsed.pathname.replace(/^\/+/, "");
  }

  pathPart = pathPart.replace(/\/+$/, "").replace(/\.git$/i, "");
  const segments = pathPart.split("/").filter(Boolean);
  if (segments.length !== 2) return null;
  const [owner, name] = segments;
  if (
    !host ||
    !owner ||
    !name ||
    owner.startsWith("-") ||
    name.startsWith("-") ||
    !/^[A-Za-z0-9._-]+$/.test(owner) ||
    !/^[A-Za-z0-9._-]+$/.test(name)
  ) {
    return null;
  }

  const repo = host === "github.com" ? `${owner}/${name}` : `${host}/${owner}/${name}`;
  return { host, owner, name, repo };
}

const REPO_ADD_METHODS = new Set(["auto", "ssh", "gh", "track"]);

export function parseRepoAddInput(rawInput, rawMethod = "auto") {
  if (typeof rawInput !== "string") {
    throw new Error("Repository URL or owner/repo is required.");
  }
  let cleaned = rawInput.trim();
  cleaned = cleaned.replace(/^(?:git\s+clone|gh\s+repo\s+clone)\s+/i, "").trim();
  if (!cleaned) {
    throw new Error("Repository URL or owner/repo is required.");
  }
  if (cleaned.startsWith("-")) {
    throw new Error(`Invalid repository input "${rawInput}": cannot start with "-".`);
  }
  if (/\s/.test(cleaned)) {
    throw new Error(`Invalid repository input "${rawInput}": unexpected whitespace.`);
  }

  const normalizedMethod = String(rawMethod || "auto").trim().toLowerCase();
  if (!REPO_ADD_METHODS.has(normalizedMethod)) {
    throw new Error(`Invalid add method "${rawMethod}". Expected one of: auto, ssh, gh, track.`);
  }

  let inputKind = "";
  let host = "github.com";
  let owner = "";
  let name = "";
  let repo = "";
  let sshUrl = "";
  let httpsUrl = "";

  const isSshScp = /^(?:[^@\s/:]+@)?([A-Za-z0-9.-]+):([^/].*)$/.test(cleaned) && !cleaned.includes("://");
  const isSshScheme = /^ssh:\/\//i.test(cleaned);
  const isHttpScheme = /^https?:\/\//i.test(cleaned);

  if (isSshScp || isSshScheme) {
    const parsed = parseGitHubRemoteUrl(cleaned);
    if (!parsed) {
      throw new Error(`Invalid SSH repository URL "${rawInput}".`);
    }
    inputKind = "ssh";
    host = parsed.host;
    owner = parsed.owner;
    name = parsed.name;
    // SSH config aliases like "github-work" have no dot and map back to owner/repo for gh queries.
    repo = !host.includes(".") || host === "github.com" ? `${owner}/${name}` : parsed.repo;
    sshUrl = cleaned;
    httpsUrl = host.includes(".") ? `https://${host}/${owner}/${name}.git` : `https://github.com/${owner}/${name}.git`;
  } else if (isHttpScheme) {
    const parsed = parseGitHubRemoteUrl(cleaned);
    if (!parsed) {
      throw new Error(`Invalid HTTP(S) repository URL "${rawInput}".`);
    }
    inputKind = "https";
    host = parsed.host;
    owner = parsed.owner;
    name = parsed.name;
    repo = parsed.repo;
    sshUrl = `git@${host}:${owner}/${name}.git`;
    httpsUrl = `https://${host}/${owner}/${name}.git`;
  } else {
    repo = normalizeRepo(cleaned);
    const parts = repo.split("/");
    if (parts.length === 3) {
      host = parts[0].toLowerCase();
      owner = parts[1];
      name = parts[2];
    } else {
      host = "github.com";
      owner = parts[0];
      name = parts[1];
    }
    inputKind = "shorthand";
    sshUrl = `git@${host}:${owner}/${name}.git`;
    httpsUrl = `https://${host}/${owner}/${name}.git`;
  }

  const method =
    normalizedMethod === "track"
      ? "track"
      : normalizedMethod === "ssh"
        ? "ssh"
        : normalizedMethod === "gh"
          ? "gh"
          : inputKind === "ssh"
            ? "ssh"
            : "gh";

  return { inputKind, host, owner, name, repo, sshUrl, httpsUrl, method };
}

function buildSshCloneEnv(baseEnv = process.env) {
  const env = buildExecEnv(baseEnv);
  if (!env.GIT_SSH_COMMAND) {
    env.GIT_SSH_COMMAND = "ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new";
  }
  return env;
}

function callHostOverUnixSocket(socketPath, token, method, params) {
  return new Promise((resolve, reject) => {
    const payload = JSON.stringify({ method, params });
    const req = http.request(
      {
        socketPath,
        path: "/internal/plugin/v1/call",
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Content-Length": Buffer.byteLength(payload),
          Authorization: `Bearer ${token}`,
        },
        timeout: 10_000,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          let json;
          try {
            json = JSON.parse(text);
          } catch {
            reject(new Error(`Host bridge returned non-JSON response (HTTP ${res.statusCode})`));
            return;
          }
          if ((res.statusCode || 500) >= 400) {
            reject(new Error(json?.error || `Host bridge request failed (HTTP ${res.statusCode})`));
            return;
          }
          resolve(json);
        });
      },
    );
    req.on("timeout", () => {
      req.destroy(new Error("Host bridge request timed out"));
    });
    req.on("error", reject);
    req.write(payload);
    req.end();
  });
}

async function defaultCallHost(method, params = {}, env = process.env) {
  const token = env.T3LITE_PLUGIN_TOKEN_GITHUB || env.T3LITE_HOST_TOKEN;
  const socketPath = env.T3LITE_INTERNAL_SOCKET;
  const endpoint = env.T3LITE_HOST_ENDPOINT;
  if (!token || (!socketPath && !endpoint)) {
    return null;
  }
  if (socketPath && fs.existsSync(socketPath)) {
    try {
      return await callHostOverUnixSocket(socketPath, token, method, params);
    } catch {
      if (!endpoint) throw new Error(`Host bridge call ${method} failed over internal socket.`);
    }
  }
  if (!endpoint) return null;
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

function resolveDataDir(ctx) {
  const cfgDataDir = expandHome(ctx?.config?.dataDir);
  if (cfgDataDir) return cfgDataDir;
  const baseDir = expandHome(ctx?.baseDir);
  if (baseDir) return path.join(baseDir, "github");
  if (ctx?._fromEnv) return path.join(os.homedir(), ".local", "share", "t3lite", "github");
  return "";
}

function atomicWriteJson(filePath, data) {
  fs.mkdirSync(path.dirname(filePath), { recursive: true, mode: 0o700 });
  const tmp = `${filePath}.${crypto.randomBytes(4).toString("hex")}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(data, null, 2) + "\n", { mode: 0o600 });
  fs.renameSync(tmp, filePath);
}

function resolveDefaultCloneBaseDir(settings, projects = []) {
  const configured = expandHome(settings?.cfg?.cloneBaseDir);
  if (configured) return path.resolve(configured);

  const counts = new Map();
  for (const proj of Array.isArray(projects) ? projects : []) {
    const root = typeof proj?.workspaceRoot === "string" ? proj.workspaceRoot.trim() : "";
    if (!root || !path.isAbsolute(root)) continue;
    const parent = path.dirname(path.resolve(root));
    if (parent === path.sep || parent === os.homedir()) continue;
    try {
      if (fs.statSync(parent).isDirectory()) {
        counts.set(parent, (counts.get(parent) || 0) + 1);
      }
    } catch {
      // Skip inaccessible parent directories.
    }
  }
  let bestDir = "";
  let bestCount = 0;
  for (const [dir, count] of counts.entries()) {
    if (count > bestCount || (count === bestCount && dir.localeCompare(bestDir) < 0)) {
      bestDir = dir;
      bestCount = count;
    }
  }
  if (bestDir) return bestDir;

  const exploreDir = path.join(os.homedir(), "explore");
  if (fs.existsSync(exploreDir)) return exploreDir;
  return path.join(os.homedir(), "Repos");
}

function summarizeStatusCheck(item) {
  if (!item || typeof item !== "object") return null;
  const isCheckRun = "status" in item || "conclusion" in item || "detailsUrl" in item || "__typename" in item && item.__typename === "CheckRun";
  if (isCheckRun) {
    const status = String(item.status || "").toUpperCase();
    const conclusion = String(item.conclusion || "").toUpperCase();
    let bucket = "pending";
    if (status === "COMPLETED") {
      if (["SUCCESS", "NEUTRAL", "SKIPPED"].includes(conclusion)) {
        bucket = conclusion === "SKIPPED" ? "skipping" : "pass";
      } else if (["FAILURE", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE", "STALE"].includes(conclusion)) {
        bucket = "fail";
      } else {
        bucket = "pending";
      }
    }
    return {
      name: item.name || item.workflowName || "check",
      workflow: item.workflowName || "",
      state: conclusion || status || "PENDING",
      bucket,
      link: item.detailsUrl || item.link || "",
      startedAt: item.startedAt || null,
      completedAt: item.completedAt || null,
    };
  }
  const state = String(item.state || "").toUpperCase();
  let bucket = "pending";
  if (state === "SUCCESS") bucket = "pass";
  else if (["FAILURE", "ERROR"].includes(state)) bucket = "fail";
  return {
    name: item.context || item.name || "status",
    workflow: item.workflow || "",
    state: state || "PENDING",
    bucket,
    link: item.targetUrl || item.link || "",
    startedAt: item.startedAt || null,
    completedAt: item.completedAt || null,
  };
}

function summarizeChecksRollup(rollup) {
  const checks = [];
  let pass = 0;
  let fail = 0;
  let pending = 0;
  if (Array.isArray(rollup)) {
    for (const raw of rollup) {
      const normalized = summarizeStatusCheck(raw);
      if (!normalized) continue;
      checks.push(normalized);
      if (normalized.bucket === "pass" || normalized.bucket === "skipping") pass += 1;
      else if (normalized.bucket === "fail") fail += 1;
      else pending += 1;
    }
  }
  return {
    checks,
    checksSummary: { total: checks.length, pass, fail, pending },
  };
}

function summarizeCliChecks(items) {
  const checks = [];
  let pass = 0;
  let fail = 0;
  let pending = 0;
  if (Array.isArray(items)) {
    for (const item of items) {
      const rawBucket = String(item.bucket || "").toLowerCase();
      let bucket = "pending";
      if (rawBucket === "pass" || rawBucket === "skipping") {
        bucket = rawBucket;
        pass += 1;
      } else if (rawBucket === "fail" || rawBucket === "cancel") {
        bucket = "fail";
        fail += 1;
      } else {
        pending += 1;
      }
      checks.push({
        name: item.name || "check",
        workflow: item.workflow || "",
        state: item.state || rawBucket.toUpperCase() || "PENDING",
        bucket,
        description: item.description || "",
        event: item.event || "",
        link: item.link || "",
        startedAt: item.startedAt || null,
        completedAt: item.completedAt || null,
      });
    }
  }
  return {
    checks,
    checksSummary: { total: checks.length, pass, fail, pending },
  };
}

function parseJsonOutput(raw, fallbackLabel) {
  const text = String(raw ?? "").trim();
  if (!text) {
    throw new Error(`Empty response from gh while reading ${fallbackLabel}.`);
  }
  try {
    return JSON.parse(text);
  } catch (err) {
    throw new Error(`Failed to parse gh JSON for ${fallbackLabel}: ${err.message}`);
  }
}

function formatExecError(err, fallback) {
  const stderr = String(err?.stderr || "").trim();
  const stdout = String(err?.stdout || "").trim();
  if (stderr) return stderr;
  if (stdout && stdout.length < 400) return stdout;
  if (err?.code === "ENOENT") return "gh CLI binary not found. Install GitHub CLI (brew install gh) or set ghBinary in plugin settings.";
  if (err?.killed) return `Command timed out after ${DEFAULT_TIMEOUT_MS / 1000}s.`;
  return err?.message || fallback;
}

function parseAuthStatus(text) {
  const summary = String(text || "").trim();
  const lines = summary.split(/\r?\n/);
  let host = "github.com";
  let account = "";
  let authenticated = false;
  for (const line of lines) {
    const mAccount = /Logged in to\s+([^\s]+)\s+(?:account|as)\s+([^\s(]+)/i.exec(line);
    if (mAccount) {
      host = mAccount[1];
      account = mAccount[2];
      authenticated = true;
      break;
    }
  }
  if (!authenticated && /Logged in to\s+/i.test(summary)) {
    authenticated = true;
  }
  return { authenticated, account, host, authSummary: summary };
}

function truncateUtf8(str, maxBytes) {
  const buf = Buffer.from(String(str ?? ""), "utf8");
  const totalBytes = buf.length;
  if (totalBytes <= maxBytes) {
    return { text: buf.toString("utf8"), truncated: false, totalBytes };
  }
  let end = maxBytes;
  while (end > 0 && (buf[end] & 0xc0) === 0x80) {
    end -= 1;
  }
  return {
    text: buf.subarray(0, end).toString("utf8"),
    truncated: true,
    totalBytes,
  };
}

function extractNumberFromUrl(url, kind) {
  const re = kind === "pr" ? /\/pull\/(\d+)/ : /\/issues\/(\d+)/;
  const match = re.exec(String(url || ""));
  return match ? Number.parseInt(match[1], 10) : null;
}

function normalizePrListItem(item) {
  const { checksSummary } = summarizeChecksRollup(item.statusCheckRollup);
  return {
    number: item.number,
    title: item.title || "",
    state: item.state || "OPEN",
    isDraft: Boolean(item.isDraft),
    author: item.author?.login || item.author?.name || "",
    headRefName: item.headRefName || "",
    baseRefName: item.baseRefName || "",
    labels: Array.isArray(item.labels) ? item.labels : [],
    reviewDecision: item.reviewDecision || "",
    updatedAt: item.updatedAt || null,
    createdAt: item.createdAt || null,
    url: item.url || "",
    additions: Number(item.additions) || 0,
    deletions: Number(item.deletions) || 0,
    changedFiles: Number(item.changedFiles) || 0,
    commentCount: Array.isArray(item.comments) ? item.comments.length : 0,
    checksSummary,
  };
}

function normalizePrDetail(item) {
  const { checks, checksSummary } = summarizeChecksRollup(item.statusCheckRollup);
  return {
    number: item.number,
    title: item.title || "",
    body: item.body || "",
    state: item.state || "OPEN",
    isDraft: Boolean(item.isDraft),
    author: item.author?.login || item.author?.name || "",
    assignees: Array.isArray(item.assignees) ? item.assignees : [],
    headRefName: item.headRefName || "",
    baseRefName: item.baseRefName || "",
    labels: Array.isArray(item.labels) ? item.labels : [],
    reviewDecision: item.reviewDecision || "",
    reviewRequests: Array.isArray(item.reviewRequests) ? item.reviewRequests : [],
    reviews: Array.isArray(item.reviews) ? item.reviews : [],
    latestReviews: Array.isArray(item.latestReviews) ? item.latestReviews : [],
    comments: Array.isArray(item.comments) ? item.comments : [],
    commits: Array.isArray(item.commits) ? item.commits : [],
    files: Array.isArray(item.files) ? item.files : [],
    additions: Number(item.additions) || 0,
    deletions: Number(item.deletions) || 0,
    changedFiles: Number(item.changedFiles) || 0,
    mergeable: item.mergeable || "",
    mergeStateStatus: item.mergeStateStatus || "",
    mergedAt: item.mergedAt || null,
    mergedBy: item.mergedBy?.login || item.mergedBy?.name || "",
    closedAt: item.closedAt || null,
    createdAt: item.createdAt || null,
    updatedAt: item.updatedAt || null,
    url: item.url || "",
    milestone: item.milestone || null,
    checks,
    checksSummary,
  };
}

function normalizeIssueListItem(item) {
  return {
    number: item.number,
    title: item.title || "",
    state: item.state || "OPEN",
    stateReason: item.stateReason || "",
    author: item.author?.login || item.author?.name || "",
    labels: Array.isArray(item.labels) ? item.labels : [],
    assignees: Array.isArray(item.assignees) ? item.assignees : [],
    milestone: item.milestone || null,
    updatedAt: item.updatedAt || null,
    createdAt: item.createdAt || null,
    url: item.url || "",
    commentCount: Array.isArray(item.comments) ? item.comments.length : 0,
  };
}

function normalizeIssueDetail(item) {
  return {
    number: item.number,
    title: item.title || "",
    body: item.body || "",
    state: item.state || "OPEN",
    stateReason: item.stateReason || "",
    author: item.author?.login || item.author?.name || "",
    labels: Array.isArray(item.labels) ? item.labels : [],
    assignees: Array.isArray(item.assignees) ? item.assignees : [],
    milestone: item.milestone || null,
    comments: Array.isArray(item.comments) ? item.comments : [],
    closedAt: item.closedAt || null,
    createdAt: item.createdAt || null,
    updatedAt: item.updatedAt || null,
    url: item.url || "",
    closedByPullRequestsReferences: Array.isArray(item.closedByPullRequestsReferences)
      ? item.closedByPullRequestsReferences
      : [],
  };
}

export function createGitHubService({
  loadContext = loadPluginContext,
  execFileImpl = defaultExecFile,
  callHostImpl = defaultCallHost,
} = {}) {
  const cache = new Map();
  const memorySavedRepos = new Map();

  function getSettings() {
    const ctx = loadContext() || {};
    const cfg = ctx.config && typeof ctx.config === "object" ? ctx.config : {};
    const defaultRepos = [];
    if (Array.isArray(cfg.defaultRepos)) {
      for (const entry of cfg.defaultRepos) {
        try {
          defaultRepos.push(normalizeRepo(String(entry)));
        } catch {
          // Ignore malformed configured repo entries so other repos remain usable.
        }
      }
    }
    return {
      ctx,
      cfg,
      dataDir: resolveDataDir(ctx),
      projects: Array.isArray(ctx.projects) ? ctx.projects : [],
      defaultRepos,
      defaultLimit: toClampedInt(cfg.defaultLimit, DEFAULT_LIST_LIMIT, 1, 100),
      cacheTtlMs: toClampedInt(cfg.cacheTtlSec, DEFAULT_CACHE_TTL_SEC, 0, 600) * 1000,
    };
  }

  function readSavedRepos(settings) {
    if (!settings.dataDir) {
      return [...memorySavedRepos.values()];
    }
    const filePath = path.join(settings.dataDir, "repos.json");
    if (!fs.existsSync(filePath)) return [];
    try {
      const parsed = JSON.parse(fs.readFileSync(filePath, "utf8"));
      return Array.isArray(parsed?.repos) ? parsed.repos : Array.isArray(parsed) ? parsed : [];
    } catch {
      return [];
    }
  }

  function writeSavedRepos(settings, list) {
    if (!settings.dataDir) {
      memorySavedRepos.clear();
      for (const item of list) {
        if (item?.repo) memorySavedRepos.set(String(item.repo).toLowerCase(), item);
      }
      return;
    }
    const filePath = path.join(settings.dataDir, "repos.json");
    atomicWriteJson(filePath, { repos: list });
  }

  function upsertSavedRepo(settings, entry) {
    const list = readSavedRepos(settings);
    const key = String(entry.repo || "").toLowerCase();
    const next = list.filter((x) => String(x?.repo || "").toLowerCase() !== key);
    next.push(entry);
    writeSavedRepos(settings, next);
  }

  async function resolveLiveProjects(settings) {
    if (typeof callHostImpl === "function") {
      try {
        const res = await callHostImpl("core.workspace.listProjects", {});
        if (Array.isArray(res?.projects)) {
          return res.projects;
        }
      } catch {
        // Fall back to static plugin context projects when host bridge is unavailable.
      }
    }
    return settings.projects;
  }

  function cacheGet(key, ttlMs, refresh) {
    if (refresh || ttlMs <= 0) return null;
    const hit = cache.get(key);
    if (!hit) return null;
    if (Date.now() - hit.at >= ttlMs) {
      cache.delete(key);
      return null;
    }
    return hit.value;
  }

  function cacheSet(key, repo, value, ttlMs) {
    if (ttlMs <= 0) return value;
    cache.set(key, { at: Date.now(), repo: repo || "", value });
    return value;
  }

  function invalidateRepo(repo) {
    const target = repo ? String(repo).toLowerCase() : "";
    for (const [key, entry] of cache.entries()) {
      if (!target || entry.repo.toLowerCase() === target || key.startsWith("repos:") || key.startsWith("notifications:")) {
        cache.delete(key);
      }
    }
  }

  async function runGh(args, { cfg, cwd, timeout = DEFAULT_TIMEOUT_MS, allowNonZero = false } = {}) {
    const ghBin = resolveGhBinary(cfg);
    if (!ghBin) {
      throw new Error("gh CLI binary not found. Install GitHub CLI (brew install gh) or set ghBinary in plugin settings.");
    }
    const opts = {
      env: buildExecEnv(),
      timeout,
      ...(cwd ? { cwd } : {}),
    };
    try {
      const res = await execFileImpl(ghBin, args, opts);
      return { ghBin, code: 0, stdout: String(res.stdout ?? ""), stderr: String(res.stderr ?? "") };
    } catch (err) {
      if (allowNonZero) {
        return {
          ghBin,
          code: typeof err?.code === "number" ? err.code : 1,
          stdout: String(err?.stdout ?? ""),
          stderr: String(err?.stderr ?? ""),
          error: err,
        };
      }
      throw new Error(formatExecError(err, "gh command failed."));
    }
  }

  async function runGit(args, cwd) {
    try {
      const res = await execFileImpl("git", ["-C", cwd, ...args], {
        env: buildExecEnv(),
        timeout: GIT_TIMEOUT_MS,
      });
      return String(res.stdout ?? "").trim();
    } catch {
      return "";
    }
  }

  async function detectProjectRepo(project) {
    const root = typeof project?.workspaceRoot === "string" ? project.workspaceRoot.trim() : "";
    if (!root) return null;
    let remoteUrl = await runGit(["remote", "get-url", "origin"], root);
    if (!remoteUrl) {
      const remoteList = await runGit(["remote", "-v"], root);
      const firstLine = remoteList.split(/\r?\n/).find((l) => l.includes("(fetch)"));
      if (firstLine) {
        const parts = firstLine.trim().split(/\s+/);
        if (parts.length >= 2) remoteUrl = parts[1];
      }
    }
    const parsed = parseGitHubRemoteUrl(remoteUrl);
    if (!parsed) return null;
    const currentBranch = await runGit(["branch", "--show-current"], root);
    return {
      repo: parsed.repo,
      host: parsed.host,
      projectId: project.id || "",
      projectTitle: project.title || path.basename(root),
      workspaceRoot: root,
      currentBranch,
      source: "project",
    };
  }

  async function listRepos({ includeRemote = false, refresh = false } = {}) {
    const settings = getSettings();
    const cacheKey = `repos:${includeRemote ? "all" : "local"}`;
    const hit = cacheGet(cacheKey, settings.cacheTtlMs, refresh);
    if (hit) return hit;

    const liveProjects = await resolveLiveProjects(settings);
    const defaultCloneBaseDir = resolveDefaultCloneBaseDir(settings, liveProjects);
    const byKey = new Map();
    const detected = await Promise.all(liveProjects.map((p) => detectProjectRepo(p)));
    for (const item of detected) {
      if (!item) continue;
      const key = item.repo.toLowerCase();
      if (!byKey.has(key)) byKey.set(key, item);
    }

    const savedList = readSavedRepos(settings);
    for (const saved of savedList) {
      const repoName = String(saved?.repo || "").trim();
      if (!repoName) continue;
      const key = repoName.toLowerCase();
      if (byKey.has(key)) continue;
      const ws = typeof saved.workspaceRoot === "string" ? saved.workspaceRoot.trim() : "";
      const hasCheckout = Boolean(ws && fs.existsSync(path.join(ws, ".git")));
      const currentBranch = hasCheckout ? await runGit(["branch", "--show-current"], ws) : "";
      byKey.set(key, {
        repo: repoName,
        host: saved.host || (repoName.split("/").length === 3 ? repoName.split("/")[0] : "github.com"),
        projectId: saved.projectId || "",
        projectTitle: saved.title || (hasCheckout ? path.basename(ws) : ""),
        workspaceRoot: hasCheckout ? ws : "",
        currentBranch,
        remoteUrl: saved.remoteUrl || "",
        addMethod: saved.method || "",
        source: hasCheckout ? "cloned" : "saved",
      });
    }

    for (const repo of settings.defaultRepos) {
      const key = repo.toLowerCase();
      if (!byKey.has(key)) {
        const parts = repo.split("/");
        byKey.set(key, {
          repo,
          host: parts.length === 3 ? parts[0] : "github.com",
          projectId: "",
          projectTitle: "",
          workspaceRoot: "",
          currentBranch: "",
          source: "config",
        });
      }
    }

    if (includeRemote) {
      const res = await runGh(
        [
          "repo",
          "list",
          "--limit",
          "30",
          "--json",
          "nameWithOwner,description,isPrivate,updatedAt,url,defaultBranchRef",
        ],
        { cfg: settings.cfg },
      );
      const list = parseJsonOutput(res.stdout, "repo list");
      if (Array.isArray(list)) {
        for (const item of list) {
          const name = String(item.nameWithOwner || "").trim();
          if (!name) continue;
          const key = name.toLowerCase();
          const existing = byKey.get(key);
          if (existing) {
            existing.description = item.description || "";
            existing.isPrivate = Boolean(item.isPrivate);
            existing.defaultBranch = item.defaultBranchRef?.name || existing.defaultBranch || "";
            existing.url = item.url || "";
            continue;
          }
          byKey.set(key, {
            repo: name,
            host: "github.com",
            projectId: "",
            projectTitle: "",
            workspaceRoot: "",
            currentBranch: "",
            description: item.description || "",
            isPrivate: Boolean(item.isPrivate),
            defaultBranch: item.defaultBranchRef?.name || "",
            url: item.url || "",
            updatedAt: item.updatedAt || null,
            source: "github",
          });
        }
      }
    }

    const rank = { project: 0, cloned: 1, saved: 2, config: 3, github: 4 };
    const repos = [...byKey.values()].sort((a, b) => {
      const ra = rank[a.source] ?? 5;
      const rb = rank[b.source] ?? 5;
      if (ra !== rb) return ra - rb;
      return a.repo.localeCompare(b.repo);
    });
    return cacheSet(cacheKey, "", { repos, defaultCloneBaseDir }, settings.cacheTtlMs);
  }

  async function addRepo({
    input,
    repo,
    url,
    method = "auto",
    clone = true,
    destinationPath,
    dest,
    title,
    registerProject = true,
  } = {}) {
    const rawTarget = input ?? url ?? repo;
    const rawMethod = clone === false ? "track" : method;
    const parsed = parseRepoAddInput(rawTarget, rawMethod);
    const settings = getSettings();
    const effectiveTitle = String(title || parsed.name).trim() || parsed.name;

    if (parsed.method === "track") {
      const remoteUrl = parsed.inputKind === "ssh" ? parsed.sshUrl : parsed.httpsUrl;
      upsertSavedRepo(settings, {
        repo: parsed.repo,
        host: parsed.host,
        method: "track",
        remoteUrl,
        workspaceRoot: "",
        projectId: "",
        title: effectiveTitle,
        addedAt: new Date().toISOString(),
      });
      invalidateRepo();
      return {
        ok: true,
        repo: parsed.repo,
        host: parsed.host,
        title: effectiveTitle,
        method: "track",
        cloned: false,
        reusedExisting: false,
        workspaceRoot: "",
        remoteUrl,
        projectRegistered: false,
        project: null,
      };
    }

    const liveProjects = await resolveLiveProjects(settings);
    const explicitDest = String(destinationPath ?? dest ?? "").trim();
    let destDir = "";

    if (!explicitDest) {
      for (const proj of liveProjects) {
        const detected = await detectProjectRepo(proj);
        if (
          detected &&
          detected.repo.toLowerCase() === parsed.repo.toLowerCase() &&
          detected.workspaceRoot &&
          fs.existsSync(path.join(detected.workspaceRoot, ".git"))
        ) {
          destDir = detected.workspaceRoot;
          break;
        }
      }
    }

    if (!destDir) {
      const baseDir = resolveDefaultCloneBaseDir(settings, liveProjects);
      destDir = explicitDest
        ? path.resolve(expandHome(explicitDest))
        : path.resolve(path.join(baseDir, parsed.name));
    }

    if (!path.isAbsolute(destDir) || destDir.startsWith("-")) {
      throw new Error(`Invalid destination path "${destDir}".`);
    }
    const resolvedHome = path.resolve(os.homedir());
    if (destDir === path.sep || destDir === resolvedHome) {
      throw new Error(`Refusing to clone directly into "${destDir}".`);
    }

    let cloned = false;
    let reusedExisting = false;
    let usedMethod = parsed.method;
    let remoteUrl = usedMethod === "ssh" ? parsed.sshUrl : parsed.httpsUrl;

    if (fs.existsSync(path.join(destDir, ".git"))) {
      const originUrl = await runGit(["remote", "get-url", "origin"], destDir);
      const originParsed = parseGitHubRemoteUrl(originUrl);
      if (
        !originParsed ||
        originParsed.owner.toLowerCase() !== parsed.owner.toLowerCase() ||
        originParsed.name.toLowerCase() !== parsed.name.toLowerCase()
      ) {
        throw new Error(
          `Directory "${destDir}" already contains a git repository with a different origin (${originUrl || "none"}).`,
        );
      }
      reusedExisting = true;
      remoteUrl = originUrl || remoteUrl;
    } else if (fs.existsSync(destDir) && fs.readdirSync(destDir).length > 0) {
      throw new Error(`Destination directory "${destDir}" already exists and is not empty.`);
    } else {
      fs.mkdirSync(path.dirname(destDir), { recursive: true });
      if (usedMethod === "ssh") {
        await execFileImpl("git", ["clone", "--", parsed.sshUrl, destDir], {
          env: buildSshCloneEnv(),
          timeout: CLONE_TIMEOUT_MS,
        });
        cloned = true;
      } else {
        const ghBin = resolveGhBinary(settings.cfg);
        if (ghBin) {
          await runGh(["repo", "clone", parsed.repo, destDir], {
            cfg: settings.cfg,
            timeout: CLONE_TIMEOUT_MS,
          });
          cloned = true;
        } else if (String(rawMethod || "auto").trim().toLowerCase() === "auto" && parsed.inputKind === "https") {
          await execFileImpl("git", ["clone", "--", parsed.httpsUrl, destDir], {
            env: buildExecEnv(),
            timeout: CLONE_TIMEOUT_MS,
          });
          cloned = true;
          usedMethod = "https";
          remoteUrl = parsed.httpsUrl;
        } else {
          throw new Error(
            "gh CLI binary not found. Install GitHub CLI (brew install gh), set ghBinary in plugin settings, or use --ssh.",
          );
        }
      }
    }

    let projectRegistered = false;
    let project = null;
    if (registerProject !== false && typeof callHostImpl === "function") {
      try {
        const hostRes = await callHostImpl("core.workspace.addProject", {
          workspaceRoot: destDir,
          title: effectiveTitle,
        });
        if (hostRes?.project) {
          projectRegistered = true;
          project = hostRes.project;
        }
      } catch {
        // Leave projectRegistered false when host bridge lacks workspace.write or is unavailable.
      }
    }

    upsertSavedRepo(settings, {
      repo: parsed.repo,
      host: parsed.host,
      method: usedMethod,
      remoteUrl,
      workspaceRoot: destDir,
      projectId: project?.id || "",
      title: effectiveTitle,
      addedAt: new Date().toISOString(),
    });
    invalidateRepo();

    return {
      ok: true,
      repo: parsed.repo,
      host: parsed.host,
      title: effectiveTitle,
      method: usedMethod,
      cloned,
      reusedExisting,
      workspaceRoot: destDir,
      remoteUrl,
      projectRegistered,
      project,
    };
  }

  async function removeRepo({ repo } = {}) {
    const target = parseRepoAddInput(String(repo || ""), "track").repo;
    const settings = getSettings();
    const list = readSavedRepos(settings);
    const next = list.filter((x) => String(x?.repo || "").toLowerCase() !== target.toLowerCase());
    const removed = next.length !== list.length;
    writeSavedRepos(settings, next);
    invalidateRepo();
    return { ok: true, repo: target, removed };
  }

  async function findProjectForRepo(repo) {
    const normalized = normalizeRepo(repo).toLowerCase();
    const { repos } = await listRepos({ includeRemote: false });
    return repos.find((r) => r.repo.toLowerCase() === normalized && r.workspaceRoot) || null;
  }

  async function getStatus({ refresh = false } = {}) {
    const settings = getSettings();
    const ghPath = resolveGhBinary(settings.cfg);
    if (!ghPath) {
      const { repos, defaultCloneBaseDir } = await listRepos({ includeRemote: false, refresh });
      return {
        ghInstalled: false,
        ghPath: "",
        ghVersion: "",
        authenticated: false,
        account: "",
        host: "github.com",
        authSummary: "",
        error: "gh CLI binary not found. Install GitHub CLI (brew install gh) or set ghBinary in plugin settings.",
        defaultCloneBaseDir,
        repos,
      };
    }

    let ghVersion = "";
    try {
      const verRes = await runGh(["--version"], { cfg: settings.cfg, timeout: 8_000 });
      ghVersion = verRes.stdout.split(/\r?\n/)[0]?.trim() || "";
    } catch (err) {
      const { repos, defaultCloneBaseDir } = await listRepos({ includeRemote: false, refresh });
      return {
        ghInstalled: false,
        ghPath,
        ghVersion: "",
        authenticated: false,
        account: "",
        host: "github.com",
        authSummary: "",
        error: err.message,
        defaultCloneBaseDir,
        repos,
      };
    }

    const authRes = await runGh(["auth", "status"], {
      cfg: settings.cfg,
      timeout: 10_000,
      allowNonZero: true,
    });
    const combined = [authRes.stdout, authRes.stderr].filter(Boolean).join("\n").trim();
    const auth = parseAuthStatus(combined);
    const { repos, defaultCloneBaseDir } = await listRepos({ includeRemote: false, refresh });
    return {
      ghInstalled: true,
      ghPath,
      ghVersion,
      authenticated: authRes.code === 0 ? auth.authenticated || true : false,
      account: auth.account,
      host: auth.host,
      authSummary: auth.authSummary,
      error: authRes.code === 0 ? "" : auth.authSummary || "Not logged in to GitHub. Run `gh auth login`.",
      defaultCloneBaseDir,
      repos,
    };
  }

  async function getRepoMeta({ repo, refresh = false } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const settings = getSettings();
    const cacheKey = `repoMeta:${normalizedRepo.toLowerCase()}`;
    const hit = cacheGet(cacheKey, settings.cacheTtlMs, refresh);
    if (hit) return hit;

    const { repos } = await listRepos({ includeRemote: false, refresh });
    const matched = repos.find((r) => r.repo.toLowerCase() === normalizedRepo.toLowerCase()) || null;

    const viewRes = await runGh(
      ["repo", "view", normalizedRepo, "--json", "nameWithOwner,defaultBranchRef,url,description,isPrivate"],
      { cfg: settings.cfg },
    );
    const view = parseJsonOutput(viewRes.stdout, "repo view");

    let labels = [];
    try {
      const labelRes = await runGh(
        ["label", "list", "--repo", normalizedRepo, "--limit", "50", "--json", "name,color,description"],
        { cfg: settings.cfg },
      );
      const parsedLabels = parseJsonOutput(labelRes.stdout, "label list");
      if (Array.isArray(parsedLabels)) labels = parsedLabels;
    } catch {
      labels = [];
    }

    const meta = {
      repo: view.nameWithOwner || normalizedRepo,
      description: view.description || "",
      isPrivate: Boolean(view.isPrivate),
      url: view.url || "",
      defaultBranch: view.defaultBranchRef?.name || "",
      currentBranch: matched?.currentBranch || "",
      projectId: matched?.projectId || "",
      projectTitle: matched?.projectTitle || "",
      labels,
    };
    return cacheSet(cacheKey, normalizedRepo, meta, settings.cacheTtlMs);
  }

  async function listPrs({ repo, state = "open", search = "", author = "", limit, refresh = false } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const normalizedState = String(state || "open").trim().toLowerCase();
    if (!PR_STATES.has(normalizedState)) {
      throw new Error(`Invalid PR state "${state}". Expected one of: open, closed, merged, all.`);
    }
    const settings = getSettings();
    const clampedLimit = toClampedInt(limit, settings.defaultLimit, 1, 100);
    const searchStr = typeof search === "string" ? search.trim() : "";
    const authorStr = typeof author === "string" ? author.trim() : "";
    if (authorStr.startsWith("-")) {
      throw new Error(`Invalid author filter "${authorStr}".`);
    }

    const cacheKey = `pr.list:${normalizedRepo.toLowerCase()}:${normalizedState}:${clampedLimit}:${searchStr}:${authorStr}`;
    const hit = cacheGet(cacheKey, settings.cacheTtlMs, refresh);
    if (hit) return hit;

    const args = [
      "pr",
      "list",
      "--repo",
      normalizedRepo,
      "--state",
      normalizedState,
      "--limit",
      String(clampedLimit),
    ];
    if (searchStr) args.push("--search", searchStr);
    if (authorStr) args.push("--author", authorStr);
    args.push("--json", PR_LIST_FIELDS);

    const res = await runGh(args, { cfg: settings.cfg });
    const parsed = parseJsonOutput(res.stdout, "PR list");
    const items = Array.isArray(parsed) ? parsed.map(normalizePrListItem) : [];
    return cacheSet(cacheKey, normalizedRepo, { repo: normalizedRepo, state: normalizedState, items }, settings.cacheTtlMs);
  }

  async function getPr({ repo, number, refresh = false } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const settings = getSettings();
    const cacheKey = `pr.get:${normalizedRepo.toLowerCase()}:${num}`;
    const hit = cacheGet(cacheKey, settings.cacheTtlMs, refresh);
    if (hit) return hit;

    const res = await runGh(
      ["pr", "view", String(num), "--repo", normalizedRepo, "--json", PR_VIEW_FIELDS],
      { cfg: settings.cfg },
    );
    const parsed = parseJsonOutput(res.stdout, `PR #${num}`);
    return cacheSet(cacheKey, normalizedRepo, { repo: normalizedRepo, pr: normalizePrDetail(parsed) }, settings.cacheTtlMs);
  }

  async function getPrDiff({ repo, number, maxBytes = DEFAULT_DIFF_MAX_BYTES } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const settings = getSettings();
    const cap = toClampedInt(maxBytes, DEFAULT_DIFF_MAX_BYTES, 1024, HARD_DIFF_MAX_BYTES);

    const res = await runGh(["pr", "diff", String(num), "--repo", normalizedRepo], { cfg: settings.cfg });
    const { text, truncated, totalBytes } = truncateUtf8(res.stdout, cap);
    return { repo: normalizedRepo, number: num, diff: text, truncated, totalBytes };
  }

  async function getPrChecks({ repo, number } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const settings = getSettings();

    // gh pr checks exits 1 (failed) or 8 (pending) even when stdout contains valid JSON.
    const res = await runGh(
      [
        "pr",
        "checks",
        String(num),
        "--repo",
        normalizedRepo,
        "--json",
        "bucket,completedAt,description,event,link,name,startedAt,state,workflow",
      ],
      { cfg: settings.cfg, allowNonZero: true },
    );
    const trimmed = res.stdout.trim();
    if (trimmed.startsWith("[")) {
      const parsed = parseJsonOutput(trimmed, `PR #${num} checks`);
      return { repo: normalizedRepo, number: num, ...summarizeCliChecks(parsed) };
    }
    if (res.code === 0) {
      return { repo: normalizedRepo, number: num, checks: [], checksSummary: { total: 0, pass: 0, fail: 0, pending: 0 } };
    }
    const msg = (res.stderr || res.stdout || "").trim();
    if (/no checks reported/i.test(msg)) {
      return { repo: normalizedRepo, number: num, checks: [], checksSummary: { total: 0, pass: 0, fail: 0, pending: 0 } };
    }
    throw new Error(formatExecError(res.error || new Error(msg), `Failed to load checks for PR #${num}.`));
  }

  async function createPr({ repo, title, body = "", head, base, draft = false, labels = [] } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const cleanTitle = typeof title === "string" ? title.trim() : "";
    if (!cleanTitle) throw new Error("PR title is required.");
    const settings = getSettings();

    const args = ["pr", "create", "--repo", normalizedRepo, "--title", cleanTitle, "--body", String(body ?? "")];
    if (head) args.push("--head", normalizeBranch(head, "head branch"));
    if (base) args.push("--base", normalizeBranch(base, "base branch"));
    if (draft) args.push("--draft");
    for (const label of normalizeStringList(labels, "label")) {
      args.push("--label", label);
    }

    const res = await runGh(args, { cfg: settings.cfg });
    invalidateRepo(normalizedRepo);
    const url = res.stdout.trim().split(/\r?\n/).pop() || "";
    return {
      ok: true,
      repo: normalizedRepo,
      url,
      number: extractNumberFromUrl(url, "pr"),
    };
  }

  async function commentPr({ repo, number, body } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const cleanBody = typeof body === "string" ? body.trim() : "";
    if (!cleanBody) throw new Error("Comment body is required.");
    const settings = getSettings();

    const res = await runGh(
      ["pr", "comment", String(num), "--repo", normalizedRepo, "--body", cleanBody],
      { cfg: settings.cfg },
    );
    invalidateRepo(normalizedRepo);
    return { ok: true, repo: normalizedRepo, number: num, url: res.stdout.trim() };
  }

  async function reviewPr({ repo, number, event, body = "" } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const normalizedEvent = String(event || "").trim().toLowerCase();
    if (!REVIEW_EVENTS.has(normalizedEvent)) {
      throw new Error(`Invalid review event "${event}". Expected one of: comment, approve, request-changes.`);
    }
    const cleanBody = typeof body === "string" ? body.trim() : "";
    if (normalizedEvent !== "approve" && !cleanBody) {
      throw new Error(`A review body is required when using "${normalizedEvent}".`);
    }
    const settings = getSettings();

    const args = ["pr", "review", String(num), "--repo", normalizedRepo, `--${normalizedEvent}`];
    if (cleanBody) args.push("--body", cleanBody);
    await runGh(args, { cfg: settings.cfg });
    invalidateRepo(normalizedRepo);
    return { ok: true, repo: normalizedRepo, number: num, event: normalizedEvent };
  }

  async function mergePr({ repo, number, method = "squash", deleteBranch = false } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const normalizedMethod = String(method || "squash").trim().toLowerCase();
    if (!MERGE_METHODS.has(normalizedMethod)) {
      throw new Error(`Invalid merge method "${method}". Expected one of: squash, merge, rebase.`);
    }
    const settings = getSettings();

    const args = ["pr", "merge", String(num), "--repo", normalizedRepo, `--${normalizedMethod}`];
    if (deleteBranch) args.push("--delete-branch");
    const res = await runGh(args, { cfg: settings.cfg });
    invalidateRepo(normalizedRepo);
    return { ok: true, repo: normalizedRepo, number: num, method: normalizedMethod, output: res.stdout.trim() };
  }

  async function setPrState({ repo, number, state } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const normalizedState = String(state || "").trim().toLowerCase();
    if (normalizedState !== "closed" && normalizedState !== "open") {
      throw new Error(`Invalid PR target state "${state}". Expected "open" or "closed".`);
    }
    const settings = getSettings();
    const action = normalizedState === "closed" ? "close" : "reopen";
    await runGh(["pr", action, String(num), "--repo", normalizedRepo], { cfg: settings.cfg });
    invalidateRepo(normalizedRepo);
    return { ok: true, repo: normalizedRepo, number: num, state: normalizedState };
  }

  async function checkoutPr({ repo, number } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "PR number");
    const matched = await findProjectForRepo(normalizedRepo);
    if (!matched) {
      throw new Error(`Repository "${normalizedRepo}" is not linked to a connected local project.`);
    }
    const settings = getSettings();
    const res = await runGh(["pr", "checkout", String(num)], {
      cfg: settings.cfg,
      cwd: matched.workspaceRoot,
    });
    invalidateRepo(normalizedRepo);
    return {
      ok: true,
      repo: normalizedRepo,
      number: num,
      workspaceRoot: matched.workspaceRoot,
      output: (res.stdout || res.stderr).trim(),
    };
  }

  async function listIssues({ repo, state = "open", search = "", label = "", assignee = "", limit, refresh = false } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const normalizedState = String(state || "open").trim().toLowerCase();
    if (!ISSUE_STATES.has(normalizedState)) {
      throw new Error(`Invalid issue state "${state}". Expected one of: open, closed, all.`);
    }
    const settings = getSettings();
    const clampedLimit = toClampedInt(limit, settings.defaultLimit, 1, 100);
    const searchStr = typeof search === "string" ? search.trim() : "";
    const labelStr = typeof label === "string" ? label.trim() : "";
    const assigneeStr = typeof assignee === "string" ? assignee.trim() : "";
    if (labelStr.startsWith("-")) throw new Error(`Invalid label filter "${labelStr}".`);
    if (assigneeStr.startsWith("-")) throw new Error(`Invalid assignee filter "${assigneeStr}".`);

    const cacheKey = `issue.list:${normalizedRepo.toLowerCase()}:${normalizedState}:${clampedLimit}:${searchStr}:${labelStr}:${assigneeStr}`;
    const hit = cacheGet(cacheKey, settings.cacheTtlMs, refresh);
    if (hit) return hit;

    const args = [
      "issue",
      "list",
      "--repo",
      normalizedRepo,
      "--state",
      normalizedState,
      "--limit",
      String(clampedLimit),
    ];
    if (searchStr) args.push("--search", searchStr);
    if (labelStr) args.push("--label", labelStr);
    if (assigneeStr) args.push("--assignee", assigneeStr);
    args.push("--json", ISSUE_LIST_FIELDS);

    const res = await runGh(args, { cfg: settings.cfg });
    const parsed = parseJsonOutput(res.stdout, "issue list");
    const items = Array.isArray(parsed) ? parsed.map(normalizeIssueListItem) : [];
    return cacheSet(cacheKey, normalizedRepo, { repo: normalizedRepo, state: normalizedState, items }, settings.cacheTtlMs);
  }

  async function getIssue({ repo, number, refresh = false } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "issue number");
    const settings = getSettings();
    const cacheKey = `issue.get:${normalizedRepo.toLowerCase()}:${num}`;
    const hit = cacheGet(cacheKey, settings.cacheTtlMs, refresh);
    if (hit) return hit;

    const res = await runGh(
      ["issue", "view", String(num), "--repo", normalizedRepo, "--json", ISSUE_VIEW_FIELDS],
      { cfg: settings.cfg },
    );
    const parsed = parseJsonOutput(res.stdout, `Issue #${num}`);
    return cacheSet(cacheKey, normalizedRepo, { repo: normalizedRepo, issue: normalizeIssueDetail(parsed) }, settings.cacheTtlMs);
  }

  async function createIssue({ repo, title, body = "", labels = [], assignees = [] } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const cleanTitle = typeof title === "string" ? title.trim() : "";
    if (!cleanTitle) throw new Error("Issue title is required.");
    const settings = getSettings();

    const args = ["issue", "create", "--repo", normalizedRepo, "--title", cleanTitle, "--body", String(body ?? "")];
    for (const label of normalizeStringList(labels, "label")) {
      args.push("--label", label);
    }
    for (const assignee of normalizeStringList(assignees, "assignee")) {
      args.push("--assignee", assignee);
    }

    const res = await runGh(args, { cfg: settings.cfg });
    invalidateRepo(normalizedRepo);
    const url = res.stdout.trim().split(/\r?\n/).pop() || "";
    return {
      ok: true,
      repo: normalizedRepo,
      url,
      number: extractNumberFromUrl(url, "issue"),
    };
  }

  async function commentIssue({ repo, number, body } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "issue number");
    const cleanBody = typeof body === "string" ? body.trim() : "";
    if (!cleanBody) throw new Error("Comment body is required.");
    const settings = getSettings();

    const res = await runGh(
      ["issue", "comment", String(num), "--repo", normalizedRepo, "--body", cleanBody],
      { cfg: settings.cfg },
    );
    invalidateRepo(normalizedRepo);
    return { ok: true, repo: normalizedRepo, number: num, url: res.stdout.trim() };
  }

  async function setIssueState({ repo, number, state, reason } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "issue number");
    const normalizedState = String(state || "").trim().toLowerCase();
    if (normalizedState !== "closed" && normalizedState !== "open") {
      throw new Error(`Invalid issue target state "${state}". Expected "open" or "closed".`);
    }
    const settings = getSettings();
    const args = ["issue", normalizedState === "closed" ? "close" : "reopen", String(num), "--repo", normalizedRepo];
    if (normalizedState === "closed" && reason) {
      const normalizedReason = String(reason).trim().toLowerCase();
      if (!CLOSE_REASONS.has(normalizedReason)) {
        throw new Error(`Invalid close reason "${reason}". Expected "completed" or "not planned".`);
      }
      args.push("--reason", normalizedReason);
    }
    await runGh(args, { cfg: settings.cfg });
    invalidateRepo(normalizedRepo);
    return { ok: true, repo: normalizedRepo, number: num, state: normalizedState };
  }

  async function editIssueLabels({ repo, number, addLabels = [], removeLabels = [] } = {}) {
    const normalizedRepo = normalizeRepo(repo);
    const num = normalizeNumber(number, "issue number");
    const add = normalizeStringList(addLabels, "label");
    const remove = normalizeStringList(removeLabels, "label");
    if (add.length === 0 && remove.length === 0) {
      throw new Error("Provide at least one label to add or remove.");
    }
    const settings = getSettings();

    const args = ["issue", "edit", String(num), "--repo", normalizedRepo];
    for (const label of add) args.push("--add-label", label);
    for (const label of remove) args.push("--remove-label", label);
    await runGh(args, { cfg: settings.cfg });
    invalidateRepo(normalizedRepo);
    return { ok: true, repo: normalizedRepo, number: num, addLabels: add, removeLabels: remove };
  }

  function normalizeNotificationItem(n) {
    const repo = String(n?.repository?.full_name || "").trim();
    const repoHtmlUrl = String(n?.repository?.html_url || (repo ? `https://github.com/${repo}` : "")).replace(/\/+$/, "");
    const subjectUrl = String(n?.subject?.url || "");
    const match = /\/(pulls|issues)\/(\d+)(?:$|\?)/.exec(subjectUrl);
    const kind = match ? (match[1] === "pulls" ? "pr" : "issue") : "";
    const number = match ? Number.parseInt(match[2], 10) : null;
    const url = match
      ? repoHtmlUrl
        ? `${repoHtmlUrl}/${kind === "pr" ? "pull" : "issues"}/${number}`
        : ""
      : repoHtmlUrl;
    const pluginPath = match && repo ? `${repo}/${kind}/${number}` : "";
    return {
      id: String(n?.id || ""),
      unread: Boolean(n?.unread),
      reason: String(n?.reason || ""),
      updatedAt: n?.updated_at || null,
      repo,
      subjectType: String(n?.subject?.type || ""),
      title: String(n?.subject?.title || ""),
      kind,
      number,
      url,
      pluginPath,
    };
  }

  async function listNotifications({ repo = "", all = false, participating = false, limit = 20, refresh = false } = {}) {
    const settings = getSettings();
    const clamped = toClampedInt(limit, 20, 1, 50);
    const normalizedRepo = repo && String(repo).trim() ? normalizeRepo(String(repo).trim()) : "";
    const cacheKey = `notifications:${normalizedRepo.toLowerCase()}:${Boolean(all)}:${Boolean(participating)}:${clamped}`;
    const hit = cacheGet(cacheKey, settings.cacheTtlMs, refresh);
    if (hit) return hit;

    const query = `all=${Boolean(all)}&participating=${Boolean(participating)}&per_page=${clamped}`;
    const args = ["api"];
    if (normalizedRepo) {
      const parts = normalizedRepo.split("/");
      if (parts.length === 3 && parts[0].toLowerCase() !== "github.com") {
        args.push("--hostname", parts[0]);
      }
      const [owner, name] = parts.slice(-2);
      args.push(`/repos/${owner}/${name}/notifications?${query}`);
    } else {
      args.push(`/notifications?${query}`);
    }
    const res = await runGh(args, { cfg: settings.cfg });
    const parsed = parseJsonOutput(res.stdout || "[]", "notifications");
    const items = Array.isArray(parsed) ? parsed.map(normalizeNotificationItem) : [];
    return cacheSet(cacheKey, normalizedRepo, { items }, settings.cacheTtlMs);
  }

  async function markNotificationRead({ threadId = "", repo = "", all = false } = {}) {
    const settings = getSettings();
    if (all) {
      const normalizedRepo = repo && String(repo).trim() ? normalizeRepo(String(repo).trim()) : "";
      const args = ["api", "--method", "PUT"];
      if (normalizedRepo) {
        const parts = normalizedRepo.split("/");
        if (parts.length === 3 && parts[0].toLowerCase() !== "github.com") {
          args.push("--hostname", parts[0]);
        }
        const [owner, name] = parts.slice(-2);
        args.push(`/repos/${owner}/${name}/notifications`);
      } else {
        args.push("/notifications");
      }
      args.push("-f", "read=true");
      await runGh(args, { cfg: settings.cfg });
    } else {
      const cleanId = String(threadId || "").trim();
      if (!/^\d+$/.test(cleanId)) {
        throw new Error(`Invalid notification threadId "${threadId}". Expected digits.`);
      }
      await runGh(["api", "--method", "PATCH", `/notifications/threads/${cleanId}`], { cfg: settings.cfg });
    }
    invalidateRepo();
    return { ok: true };
  }

  return {
    getStatus,
    listRepos,
    addRepo,
    removeRepo,
    listNotifications,
    markNotificationRead,
    getRepoMeta,
    listPrs,
    getPr,
    getPrDiff,
    getPrChecks,
    createPr,
    commentPr,
    reviewPr,
    mergePr,
    setPrState,
    checkoutPr,
    listIssues,
    getIssue,
    createIssue,
    commentIssue,
    setIssueState,
    editIssueLabels,
    invalidateRepo,
  };
}

export const githubService = createGitHubService();
