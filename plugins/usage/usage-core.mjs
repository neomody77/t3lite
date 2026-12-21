import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const VALID_PERIODS = new Set(["24h", "7d", "30d", "90d"]);

function expandHome(p) {
  if (typeof p !== "string") return "";
  const trimmed = p.trim();
  if (trimmed === "~") return os.homedir();
  if (trimmed.startsWith("~/")) return path.join(os.homedir(), trimmed.slice(2));
  return trimmed;
}

export function loadPluginContext() {
  const ctxPath = process.env.T3LITE_PLUGIN_CONTEXT_FILE;
  if (!ctxPath) {
    return { pluginId: "usage", pluginDir: process.cwd(), baseDir: "", config: {}, projects: [] };
  }
  try {
    const parsed = JSON.parse(fs.readFileSync(ctxPath, "utf8"));
    return {
      pluginId: parsed.pluginId || "usage",
      pluginDir: parsed.pluginDir || process.cwd(),
      baseDir: parsed.baseDir || "",
      config: parsed.config && typeof parsed.config === "object" ? parsed.config : {},
      projects: Array.isArray(parsed.projects) ? parsed.projects : [],
    };
  } catch {
    return { pluginId: "usage", pluginDir: process.cwd(), baseDir: "", config: {}, projects: [] };
  }
}

export function getSettings(ctx = loadPluginContext()) {
  const cfg = ctx.config || {};
  const dataDir =
    expandHome(cfg.dataDir) || path.join(os.homedir(), ".local", "share", "t3lite", "usage");
  const rawPeriod = String(cfg.defaultPeriod || "7d").trim().toLowerCase();
  const defaultPeriod = VALID_PERIODS.has(rawPeriod) ? rawPeriod : "7d";
  const defaultTimezone = String(cfg.defaultTimezone || "").trim();
  return { dataDir, defaultPeriod, defaultTimezone };
}

function overridesFilePath(settings) {
  return path.join(settings.dataDir, "price-overrides.json");
}

function atomicWriteJson(filePath, data) {
  fs.mkdirSync(path.dirname(filePath), { recursive: true, mode: 0o700 });
  const tmp = `${filePath}.${crypto.randomBytes(4).toString("hex")}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(data, null, 2) + "\n", { mode: 0o600 });
  fs.renameSync(tmp, filePath);
}

export function getOverrides(settings = getSettings()) {
  const file = overridesFilePath(settings);
  if (!fs.existsSync(file)) return {};
  try {
    const parsed = JSON.parse(fs.readFileSync(file, "utf8"));
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : {};
  } catch {
    return {};
  }
}

function toRateNumber(val, label) {
  if (val === undefined || val === null || val === "") return null;
  const n = Number(val);
  if (!Number.isFinite(n) || n < 0) {
    throw new Error(`${label} must be a non-negative number`);
  }
  return n;
}

export function setOverride(params = {}, settings = getSettings()) {
  const modelKey = String(params.modelKey || params.model || "").trim();
  if (!modelKey) {
    throw new Error("modelKey is required");
  }
  const inputPer1M = toRateNumber(params.inputPer1M, "inputPer1M");
  const outputPer1M = toRateNumber(params.outputPer1M, "outputPer1M");
  if (inputPer1M === null || outputPer1M === null) {
    throw new Error("inputPer1M and outputPer1M are required");
  }
  const cacheReadRaw = toRateNumber(params.cacheReadPer1M, "cacheReadPer1M");
  const cacheWriteRaw = toRateNumber(params.cacheWritePer1M, "cacheWritePer1M");
  const entry = {
    inputPer1M,
    outputPer1M,
    cacheReadPer1M: cacheReadRaw ?? inputPer1M,
    cacheWritePer1M: cacheWriteRaw ?? inputPer1M,
    updatedAt: new Date().toISOString(),
  };
  const overrides = getOverrides(settings);
  overrides[modelKey] = entry;
  atomicWriteJson(overridesFilePath(settings), overrides);
  return { modelKey, override: entry, overrides };
}

export function deleteOverride(params = {}, settings = getSettings()) {
  const modelKey = String(params.modelKey || params.model || "").trim();
  if (!modelKey) throw new Error("modelKey is required");
  const overrides = getOverrides(settings);
  const existed = Object.prototype.hasOwnProperty.call(overrides, modelKey);
  if (existed) {
    delete overrides[modelKey];
    atomicWriteJson(overridesFilePath(settings), overrides);
  }
  return { deleted: existed, modelKey, overrides };
}

function resolveTimeZone(raw) {
  const candidate =
    String(raw || "").trim() ||
    (() => {
      try {
        return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
      } catch {
        return "UTC";
      }
    })();
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: candidate }).format(new Date());
    return candidate;
  } catch {
    return "UTC";
  }
}

function formatDayInZone(date, timeZone) {
  const parts = new Intl.DateTimeFormat("en-CA", {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).formatToParts(date);
  const get = (type) => parts.find((p) => p.type === type)?.value || "";
  return `${get("year")}-${get("month")}-${get("day")}`;
}

export function computeWindow(opts = {}) {
  const now = opts.now instanceof Date ? opts.now : new Date(opts.now || Date.now());
  const timeZone = resolveTimeZone(opts.timeZone);
  const rawSince = String(opts.sinceDay || "").trim();
  const rawUntil = String(opts.untilDay || "").trim();
  if (/^\d{4}-\d{2}-\d{2}$/.test(rawSince) && /^\d{4}-\d{2}-\d{2}$/.test(rawUntil)) {
    return {
      period: "custom",
      timeZone,
      sinceDay: rawSince,
      untilDay: rawUntil,
      resolution: "day",
    };
  }
  const rawPeriod = String(opts.period || "7d").trim().toLowerCase();
  const period = VALID_PERIODS.has(rawPeriod) ? rawPeriod : "7d";
  if (period === "24h") {
    const start = new Date(now.getTime() - 24 * 60 * 60 * 1000);
    return {
      period,
      timeZone,
      sinceDay: formatDayInZone(start, timeZone),
      untilDay: formatDayInZone(now, timeZone),
      sinceTime: start.toISOString(),
      untilTime: now.toISOString(),
      resolution: "hour",
    };
  }
  const days = period === "90d" ? 90 : period === "30d" ? 30 : 7;
  const start = new Date(now.getTime() - (days - 1) * 24 * 60 * 60 * 1000);
  return {
    period,
    timeZone,
    sinceDay: formatDayInZone(start, timeZone),
    untilDay: formatDayInZone(now, timeZone),
    resolution: "day",
  };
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

function num(v) {
  const n = Number(v);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

function bucketTotalTokens(totals) {
  return (
    num(totals?.uncachedInputTokens) +
    num(totals?.cachedInputTokens) +
    num(totals?.cacheCreationTokens) +
    num(totals?.outputTokens)
  );
}

function findOverride(overrides, provider, model) {
  if (!overrides || typeof overrides !== "object") return null;
  const qualified = `${provider}/${model}`;
  if (overrides[qualified]) return { key: qualified, value: overrides[qualified] };
  if (overrides[model]) return { key: model, value: overrides[model] };
  return null;
}

function hourLabelInZone(iso, timeZone) {
  try {
    return new Intl.DateTimeFormat("en-GB", {
      timeZone,
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    }).format(new Date(iso));
  } catch {
    return String(iso || "").slice(11, 16);
  }
}

export function applyOverridesAndAggregate(summary, overrides = {}, providerFilter = "") {
  const rawBuckets = Array.isArray(summary?.buckets) ? summary.buckets : [];
  const timeZone = summary?.timeZone || "UTC";
  const filterNorm = String(providerFilter || "").trim().toLowerCase();

  const totals = {
    costUsd: 0,
    cacheSavingsUsd: 0,
    totalTokens: 0,
    uncachedInputTokens: 0,
    cachedInputTokens: 0,
    cacheCreationTokens: 0,
    outputTokens: 0,
    reasoningTokens: 0,
    unpricedTokens: 0,
    records: 0,
    sessions: 0,
  };

  const seriesMap = new Map();
  const providerMap = new Map();
  const modelMap = new Map();
  const availableProviders = new Set();

  for (const b of rawBuckets) {
    const provider = String(b?.provider || "").trim() || "unknown";
    availableProviders.add(provider);
    if (filterNorm && provider.toLowerCase() !== filterNorm) {
      continue;
    }
    const model = String(b?.model || "").trim() || "unknown";
    const t = b?.totals || {};
    const uncachedInput = num(t.uncachedInputTokens);
    const cachedInput = num(t.cachedInputTokens);
    const cacheCreation = num(t.cacheCreationTokens);
    const output = num(t.outputTokens);
    const reasoning = num(t.reasoningTokens);
    const totalTokens = bucketTotalTokens(t);
    const records = num(b?.records);
    const sessions = num(b?.sessions);

    let costUsd = num(b?.costUsd);
    let cacheSavingsUsd = num(b?.cacheSavingsUsd);
    let costSource = String(b?.costSource || "unpriced");
    let unpricedTokens = num(b?.unpricedTokens);
    let hasOverride = false;

    const matched = findOverride(overrides, provider, model);
    if (matched) {
      const ov = matched.value;
      const inRate = num(ov.inputPer1M) / 1_000_000;
      const outRate = num(ov.outputPer1M) / 1_000_000;
      const readRate = num(ov.cacheReadPer1M ?? ov.inputPer1M) / 1_000_000;
      const writeRate = num(ov.cacheWritePer1M ?? ov.inputPer1M) / 1_000_000;
      costUsd =
        uncachedInput * inRate +
        cachedInput * readRate +
        cacheCreation * writeRate +
        output * outRate;
      cacheSavingsUsd = Math.max(0, cachedInput * (inRate - readRate));
      costSource = "override";
      unpricedTokens = 0;
      hasOverride = true;
    }

    totals.costUsd += costUsd;
    totals.cacheSavingsUsd += cacheSavingsUsd;
    totals.totalTokens += totalTokens;
    totals.uncachedInputTokens += uncachedInput;
    totals.cachedInputTokens += cachedInput;
    totals.cacheCreationTokens += cacheCreation;
    totals.outputTokens += output;
    totals.reasoningTokens += reasoning;
    totals.unpricedTokens += unpricedTokens;
    totals.records += records;
    totals.sessions += sessions;

    const seriesKey = b?.hourStart ? String(b.hourStart) : String(b?.day || "");
    const seriesLabel = b?.hourStart
      ? hourLabelInZone(b.hourStart, timeZone)
      : String(b?.day || "").slice(5);
    let sEntry = seriesMap.get(seriesKey);
    if (!sEntry) {
      sEntry = { key: seriesKey, label: seriesLabel, costUsd: 0, totalTokens: 0, byProvider: {} };
      seriesMap.set(seriesKey, sEntry);
    }
    sEntry.costUsd += costUsd;
    sEntry.totalTokens += totalTokens;
    if (!sEntry.byProvider[provider]) {
      sEntry.byProvider[provider] = { costUsd: 0, totalTokens: 0 };
    }
    sEntry.byProvider[provider].costUsd += costUsd;
    sEntry.byProvider[provider].totalTokens += totalTokens;

    let pEntry = providerMap.get(provider);
    if (!pEntry) {
      pEntry = {
        provider,
        costUsd: 0,
        cacheSavingsUsd: 0,
        totalTokens: 0,
        uncachedInputTokens: 0,
        cachedInputTokens: 0,
        cacheCreationTokens: 0,
        outputTokens: 0,
        reasoningTokens: 0,
        unpricedTokens: 0,
        records: 0,
        sessions: 0,
        _models: new Set(),
      };
      providerMap.set(provider, pEntry);
    }
    pEntry.costUsd += costUsd;
    pEntry.cacheSavingsUsd += cacheSavingsUsd;
    pEntry.totalTokens += totalTokens;
    pEntry.uncachedInputTokens += uncachedInput;
    pEntry.cachedInputTokens += cachedInput;
    pEntry.cacheCreationTokens += cacheCreation;
    pEntry.outputTokens += output;
    pEntry.reasoningTokens += reasoning;
    pEntry.unpricedTokens += unpricedTokens;
    pEntry.records += records;
    pEntry.sessions += sessions;
    pEntry._models.add(model);

    const mKey = `${provider}\0${model}`;
    let mEntry = modelMap.get(mKey);
    if (!mEntry) {
      mEntry = {
        provider,
        model,
        costUsd: 0,
        cacheSavingsUsd: 0,
        totalTokens: 0,
        uncachedInputTokens: 0,
        cachedInputTokens: 0,
        cacheCreationTokens: 0,
        outputTokens: 0,
        reasoningTokens: 0,
        unpricedTokens: 0,
        costSource,
        hasOverride,
        records: 0,
        sessions: 0,
      };
      modelMap.set(mKey, mEntry);
    }
    mEntry.costUsd += costUsd;
    mEntry.cacheSavingsUsd += cacheSavingsUsd;
    mEntry.totalTokens += totalTokens;
    mEntry.uncachedInputTokens += uncachedInput;
    mEntry.cachedInputTokens += cachedInput;
    mEntry.cacheCreationTokens += cacheCreation;
    mEntry.outputTokens += output;
    mEntry.reasoningTokens += reasoning;
    mEntry.unpricedTokens += unpricedTokens;
    mEntry.records += records;
    mEntry.sessions += sessions;
    if (hasOverride) {
      mEntry.costSource = "override";
      mEntry.hasOverride = true;
    } else if (mEntry.costSource === "unpriced" && costSource !== "unpriced") {
      mEntry.costSource = costSource;
    }
  }

  const series = [...seriesMap.values()].sort((a, b) => a.key.localeCompare(b.key));
  const providers = [...providerMap.values()]
    .map(({ _models, ...rest }) => ({ ...rest, modelsCount: _models.size }))
    .sort((a, b) => b.costUsd - a.costUsd || b.totalTokens - a.totalTokens);
  const models = [...modelMap.values()].sort(
    (a, b) => b.costUsd - a.costUsd || b.totalTokens - a.totalTokens,
  );

  return {
    totals,
    series,
    providers,
    models,
    availableProviders: [...availableProviders].sort(),
  };
}

export async function getOverview(params = {}, settings = getSettings()) {
  const win = computeWindow({
    period: params.period || settings.defaultPeriod,
    sinceDay: params.sinceDay,
    untilDay: params.untilDay,
    timeZone: params.timeZone || settings.defaultTimezone,
  });
  const payload = {
    timeZone: win.timeZone,
    sinceDay: win.sinceDay,
    untilDay: win.untilDay,
    resolution: win.resolution,
  };
  if (win.sinceTime) payload.sinceTime = win.sinceTime;
  if (win.untilTime) payload.untilTime = win.untilTime;

  const summary = await callHost("host.getUsageSummary", payload);
  const overrides = getOverrides(settings);
  const agg = applyOverridesAndAggregate(summary, overrides, params.provider || "");
  return {
    window: win,
    readAt: summary?.readAt || new Date().toISOString(),
    pricing: summary?.pricing || { status: "unavailable", knownModels: 0 },
    scanDurationMs: num(summary?.scanDurationMs),
    sources: Array.isArray(summary?.sources) ? summary.sources : [],
    overrides,
    providerFilter: String(params.provider || ""),
    ...agg,
  };
}

export async function getLimits(params = {}) {
  return callHost("host.getProviderLimits", { refresh: Boolean(params.refresh) });
}

export async function refreshRates() {
  return callHost("host.refreshUsageRates", {});
}
