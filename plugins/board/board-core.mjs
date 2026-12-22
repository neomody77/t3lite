import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const MODULE_DIR = path.dirname(fileURLToPath(import.meta.url));
export const USAGE_BOARD_ID = "usage";
const VALID_WIDGET_TYPES = new Set([
  "metric",
  "timeseries",
  "table",
  "status",
  "kanban",
  "markdown",
  "usage-summary",
  "usage-quotas",
]);
const VALID_USAGE_PERIODS = new Set(["24h", "7d", "30d", "90d"]);
const VALID_STATUSES = new Set(["ok", "warn", "error", "info"]);
const VALID_PRIORITIES = new Set(["low", "medium", "high", "urgent"]);
const MAX_TABLE_ROWS = 500;
const DEFAULT_KANBAN_COLUMNS = [
  { id: "todo", title: "To Do" },
  { id: "in-progress", title: "In Progress" },
  { id: "done", title: "Done" },
];

function expandHome(p) {
  if (typeof p !== "string") return "";
  const trimmed = p.trim();
  if (trimmed === "~") return os.homedir();
  if (trimmed.startsWith("~/")) return path.join(os.homedir(), trimmed.slice(2));
  return trimmed;
}

function nowIso() {
  return new Date().toISOString();
}

function toInt(val, fallback, min, max) {
  const n = Number.parseInt(String(val ?? ""), 10);
  if (!Number.isFinite(n) || n < min) return fallback;
  return Math.min(max, n);
}

export function safeId(raw, prefix = "id") {
  const s = typeof raw === "string" ? raw.trim() : "";
  if (/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(s)) return s;
  const slug = s
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
  if (slug && /^[a-zA-Z0-9]/.test(slug)) return slug;
  return `${prefix}-${crypto.randomBytes(5).toString("hex")}`;
}

export function loadPluginContext() {
  const ctxPath = process.env.T3LITE_PLUGIN_CONTEXT_FILE;
  if (!ctxPath) {
    return {
      pluginId: "board",
      pluginDir: MODULE_DIR,
      baseDir: "",
      config: {},
      projects: [],
    };
  }
  try {
    const parsed = JSON.parse(fs.readFileSync(ctxPath, "utf8"));
    return {
      pluginId: parsed.pluginId || "board",
      pluginDir: parsed.pluginDir || MODULE_DIR,
      baseDir: parsed.baseDir || "",
      config: parsed.config && typeof parsed.config === "object" ? parsed.config : {},
      projects: Array.isArray(parsed.projects) ? parsed.projects : [],
    };
  } catch {
    return {
      pluginId: "board",
      pluginDir: MODULE_DIR,
      baseDir: "",
      config: {},
      projects: [],
    };
  }
}

export function getSettings(ctx = loadPluginContext(), overrides = {}) {
  const cfg = ctx.config || {};
  const dataDir =
    expandHome(overrides.dataDir) ||
    expandHome(process.env.T3LITE_BOARD_DATA_DIR) ||
    expandHome(cfg.dataDir) ||
    path.join(os.homedir(), ".local", "share", "t3lite", "board");
  return {
    dataDir,
    pluginDir: ctx.pluginDir || MODULE_DIR,
    cliPath: path.join(MODULE_DIR, "cli.mjs"),
    maxHistoryPoints: toInt(cfg.maxHistoryPoints, 200, 10, 2000),
    defaultRefreshSec: toInt(cfg.defaultRefreshSec, 30, 0, 3600),
    projects: Array.isArray(ctx.projects) ? ctx.projects : [],
  };
}

function boardsFilePath(settings) {
  return path.join(settings.dataDir, "boards.json");
}

function atomicWriteJson(filePath, data) {
  const dir = path.dirname(filePath);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmp = path.join(
    dir,
    `.${path.basename(filePath)}.${process.pid}.${crypto.randomBytes(4).toString("hex")}.tmp`,
  );
  fs.writeFileSync(tmp, JSON.stringify(data, null, 2) + "\n", { mode: 0o600 });
  fs.renameSync(tmp, filePath);
}

function readStore(settings) {
  const file = boardsFilePath(settings);
  if (!fs.existsSync(file)) return { version: 1, boards: [] };
  try {
    const parsed = JSON.parse(fs.readFileSync(file, "utf8"));
    return {
      version: 1,
      boards: Array.isArray(parsed.boards) ? parsed.boards : [],
    };
  } catch {
    return { version: 1, boards: [] };
  }
}

function writeStore(settings, store) {
  atomicWriteJson(boardsFilePath(settings), { version: 1, boards: store.boards });
}

function normalizeStatus(raw, fallback = "info") {
  const s = String(raw ?? "").trim().toLowerCase();
  if (VALID_STATUSES.has(s)) return s;
  if (s === "warning") return "warn";
  if (s === "healthy" || s === "up" || s === "succeeded" || s === "success") return "ok";
  if (s === "down" || s === "failed" || s === "fail" || s === "critical") return "error";
  return fallback;
}

function normalizePriority(raw, fallback = "medium") {
  const s = String(raw ?? "").trim().toLowerCase();
  return VALID_PRIORITIES.has(s) ? s : fallback;
}

function normalizeStringList(raw) {
  if (!Array.isArray(raw)) return [];
  const out = [];
  const seen = new Set();
  for (const item of raw) {
    const s = String(item ?? "").trim();
    if (!s || seen.has(s)) continue;
    seen.add(s);
    out.push(s);
  }
  return out;
}

function normalizePoint(raw) {
  if (!raw || typeof raw !== "object") return null;
  const value = Number(raw.value);
  if (!Number.isFinite(value)) return null;
  const ts = typeof raw.ts === "string" && raw.ts.trim() ? raw.ts.trim() : nowIso();
  return { ts, value };
}

function trimPoints(points, maxPoints) {
  if (!Array.isArray(points)) return [];
  if (points.length <= maxPoints) return points;
  return points.slice(points.length - maxPoints);
}

function normalizeWidgetData(type, raw = {}, maxHistoryPoints = 200) {
  const d = raw && typeof raw === "object" ? raw : {};
  switch (type) {
    case "metric":
      return {
        value: d.value !== undefined ? d.value : "—",
        unit: typeof d.unit === "string" ? d.unit : "",
        delta: typeof d.delta === "string" ? d.delta : "",
        status: normalizeStatus(d.status, "info"),
        subtitle: typeof d.subtitle === "string" ? d.subtitle : "",
        history: trimPoints(
          (Array.isArray(d.history) ? d.history : []).map(normalizePoint).filter(Boolean),
          maxHistoryPoints,
        ),
      };
    case "timeseries": {
      const series = Array.isArray(d.series)
        ? d.series
            .filter((s) => s && typeof s === "object")
            .map((s) => ({
              name: String(s.name || "default").trim() || "default",
              unit: typeof s.unit === "string" ? s.unit : "",
              points: trimPoints(
                (Array.isArray(s.points) ? s.points : []).map(normalizePoint).filter(Boolean),
                maxHistoryPoints,
              ),
            }))
        : [];
      return {
        chartType: d.chartType === "bar" ? "bar" : "line",
        unit: typeof d.unit === "string" ? d.unit : "",
        series,
      };
    }
    case "table": {
      const columns = Array.isArray(d.columns) ? d.columns.map((c) => String(c ?? "")) : [];
      const rows = Array.isArray(d.rows)
        ? d.rows.slice(-MAX_TABLE_ROWS).map((r) => (Array.isArray(r) ? r : [r]))
        : [];
      return { columns, rows };
    }
    case "status": {
      const items = Array.isArray(d.items)
        ? d.items
            .filter((item) => item && typeof item === "object")
            .map((item) => ({
              id: safeId(item.id || item.name || "item", "svc"),
              name: String(item.name || item.id || "Item").trim(),
              status: normalizeStatus(item.status, "ok"),
              detail: typeof item.detail === "string" ? item.detail : "",
              updatedAt:
                typeof item.updatedAt === "string" && item.updatedAt.trim()
                  ? item.updatedAt.trim()
                  : nowIso(),
            }))
        : [];
      return { items };
    }
    case "kanban": {
      const rawCols = Array.isArray(d.columns) && d.columns.length > 0 ? d.columns : DEFAULT_KANBAN_COLUMNS;
      const columns = [];
      const seenCols = new Set();
      for (const col of rawCols) {
        if (!col || typeof col !== "object") continue;
        const id = safeId(col.id || col.title || "col", "col");
        if (seenCols.has(id)) continue;
        seenCols.add(id);
        columns.push({ id, title: String(col.title || id).trim() || id });
      }
      if (columns.length === 0) {
        columns.push(...DEFAULT_KANBAN_COLUMNS.map((c) => ({ ...c })));
      }
      const fallbackCol = columns[0].id;
      const cards = Array.isArray(d.cards)
        ? d.cards
            .filter((c) => c && typeof c === "object")
            .map((c) => ({
              id: safeId(c.id || c.title || "card", "card"),
              columnId: seenCols.has(String(c.columnId || "").trim())
                ? String(c.columnId).trim()
                : fallbackCol,
              title: String(c.title || "Untitled").trim() || "Untitled",
              description: typeof c.description === "string" ? c.description : "",
              priority: normalizePriority(c.priority, "medium"),
              tags: normalizeStringList(c.tags),
              threadId: typeof c.threadId === "string" ? c.threadId.trim() : "",
              assignee: typeof c.assignee === "string" ? c.assignee.trim() : "",
              updatedAt:
                typeof c.updatedAt === "string" && c.updatedAt.trim() ? c.updatedAt.trim() : nowIso(),
            }))
        : [];
      return { columns, cards };
    }
    case "usage-summary": {
      const period = String(d.period || "7d").trim().toLowerCase();
      return {
        period: VALID_USAGE_PERIODS.has(period) ? period : "7d",
        provider: typeof d.provider === "string" ? d.provider.trim() : "",
      };
    }
    case "usage-quotas":
      return {};
    case "markdown":
    default:
      return { content: typeof d.content === "string" ? d.content : "" };
  }
}

function normalizeWidget(input, maxHistoryPoints, fallbackOrder = 0) {
  const type = VALID_WIDGET_TYPES.has(String(input?.type || "").trim().toLowerCase())
    ? String(input.type).trim().toLowerCase()
    : "markdown";
  return {
    id: safeId(input?.id || input?.title || type, "w"),
    type,
    title: String(input?.title || input?.id || type).trim() || type,
    span: Number(input?.span) === 2 ? 2 : 1,
    cronJobId: typeof input?.cronJobId === "string" ? input.cronJobId.trim() : "",
    sourceLabel: typeof input?.sourceLabel === "string" ? input.sourceLabel.trim() : "",
    order: Number.isFinite(Number(input?.order)) ? Number(input.order) : fallbackOrder,
    updatedAt:
      typeof input?.updatedAt === "string" && input.updatedAt.trim() ? input.updatedAt.trim() : nowIso(),
    data: normalizeWidgetData(type, input?.data, maxHistoryPoints),
  };
}

function buildTemplateWidgets(template, maxHistoryPoints) {
  const ts = nowIso();
  if (template === "monitor") {
    return [
      normalizeWidget(
        {
          id: "cpu-usage",
          type: "metric",
          title: "CPU Usage",
          span: 1,
          sourceLabel: "template",
          order: 0,
          updatedAt: ts,
          data: { value: 24.5, unit: "%", delta: "-2.1%", status: "ok", subtitle: "Waiting for script push", history: [] },
        },
        maxHistoryPoints,
        0,
      ),
      normalizeWidget(
        {
          id: "memory-usage",
          type: "metric",
          title: "Memory",
          span: 1,
          sourceLabel: "template",
          order: 1,
          updatedAt: ts,
          data: { value: 61.2, unit: "%", delta: "+0.8%", status: "ok", subtitle: "Waiting for script push", history: [] },
        },
        maxHistoryPoints,
        1,
      ),
      normalizeWidget(
        {
          id: "latency-trend",
          type: "timeseries",
          title: "Latency Trend",
          span: 2,
          sourceLabel: "template",
          order: 2,
          updatedAt: ts,
          data: { chartType: "line", unit: "ms", series: [{ name: "p95", unit: "ms", points: [] }] },
        },
        maxHistoryPoints,
        2,
      ),
      normalizeWidget(
        {
          id: "services",
          type: "status",
          title: "Services",
          span: 2,
          sourceLabel: "template",
          order: 3,
          updatedAt: ts,
          data: {
            items: [
              { id: "api", name: "API Gateway", status: "ok", detail: "200 OK", updatedAt: ts },
              { id: "worker", name: "Background Worker", status: "info", detail: "Bind a cron check", updatedAt: ts },
            ],
          },
        },
        maxHistoryPoints,
        3,
      ),
    ];
  }
  if (template === "kanban") {
    return [
      normalizeWidget(
        {
          id: "tasks",
          type: "kanban",
          title: "Tasks",
          span: 2,
          sourceLabel: "template",
          order: 0,
          updatedAt: ts,
          data: {
            columns: DEFAULT_KANBAN_COLUMNS,
            cards: [
              {
                id: "welcome-card",
                columnId: "todo",
                title: "Connect a Crontab job or MCP agent",
                description: "Use Automation to schedule periodic script or agent updates into this board.",
                priority: "medium",
                tags: ["setup"],
                updatedAt: ts,
              },
            ],
          },
        },
        maxHistoryPoints,
        0,
      ),
    ];
  }
  return [];
}

function summarizeBoard(board) {
  const widgetCronIds = (Array.isArray(board.widgets) ? board.widgets : [])
    .map((w) => w.cronJobId)
    .filter(Boolean);
  const cronJobIds = normalizeStringList([...(board.cronJobIds || []), ...widgetCronIds]);
  return {
    id: board.id,
    name: board.name,
    description: board.description || "",
    widgetCount: Array.isArray(board.widgets) ? board.widgets.length : 0,
    cronJobIds,
    refreshSec: Number.isFinite(Number(board.refreshSec)) ? Number(board.refreshSec) : 30,
    updatedAt: board.updatedAt || "",
  };
}

function sortWidgets(widgets) {
  return [...(Array.isArray(widgets) ? widgets : [])].sort((a, b) => (a.order ?? 0) - (b.order ?? 0));
}

function buildUsageSystemBoard() {
  return {
    id: USAGE_BOARD_ID,
    name: "Usage",
    description: "Token usage, estimated cost breakdown, and live provider quotas",
    system: true,
    kind: "usage",
    refreshSec: 0,
    cronJobIds: [],
    widgets: [],
    updatedAt: "",
  };
}

function assertMutableBoard(boardId) {
  if (String(boardId || "").trim() === USAGE_BOARD_ID) {
    throw new Error("Usage is a built-in system board and cannot be modified or deleted");
  }
}

export function listBoards(filter = {}, settings = getSettings()) {
  const store = readStore(settings);
  const query = String(filter?.query || "").trim().toLowerCase();
  const usageBoard = {
    id: USAGE_BOARD_ID,
    name: "Usage",
    description: "Token usage, estimated cost breakdown, and live provider quotas",
    system: true,
    kind: "usage",
    widgetCount: 4,
    cronJobIds: [],
    refreshSec: 0,
    updatedAt: "",
  };
  const customBoards = store.boards
    .filter((b) => {
      if (b.id === USAGE_BOARD_ID) return false;
      if (!query) return true;
      return (
        String(b.name || "").toLowerCase().includes(query) ||
        String(b.id || "").toLowerCase().includes(query) ||
        String(b.description || "").toLowerCase().includes(query)
      );
    })
    .sort((a, b) => String(b.updatedAt || "").localeCompare(String(a.updatedAt || "")))
    .map(summarizeBoard);
  const includeUsage =
    !query ||
    usageBoard.name.toLowerCase().includes(query) ||
    usageBoard.id.includes(query) ||
    usageBoard.description.toLowerCase().includes(query);
  return includeUsage ? [usageBoard, ...customBoards] : customBoards;
}

export function getBoard(boardId, settings = getSettings()) {
  const id = String(boardId || "").trim();
  if (id === USAGE_BOARD_ID) return buildUsageSystemBoard();
  const store = readStore(settings);
  const board = store.boards.find((b) => b.id === id);
  if (!board) throw new Error(`Board not found: ${id}`);
  return { ...board, widgets: sortWidgets(board.widgets) };
}

export function upsertBoard(input = {}, settings = getSettings()) {
  const name = String(input?.name || "").trim();
  if (!name) throw new Error("Board name is required");
  const store = readStore(settings);
  const requestedId = typeof input?.id === "string" ? input.id.trim() : "";
  const id = requestedId ? safeId(requestedId, "board") : safeId(name, "board");
  assertMutableBoard(id);
  const idx = store.boards.findIndex((b) => b.id === id);
  const ts = nowIso();

  if (idx >= 0) {
    const existing = store.boards[idx];
    const updated = {
      ...existing,
      name,
      description: input.description !== undefined ? String(input.description || "") : existing.description || "",
      refreshSec:
        input.refreshSec !== undefined
          ? toInt(input.refreshSec, settings.defaultRefreshSec, 0, 3600)
          : existing.refreshSec ?? settings.defaultRefreshSec,
      cronJobIds:
        input.cronJobIds !== undefined ? normalizeStringList(input.cronJobIds) : normalizeStringList(existing.cronJobIds),
      widgets: Array.isArray(input.widgets)
        ? input.widgets.map((w, i) => normalizeWidget(w, settings.maxHistoryPoints, i))
        : existing.widgets || [],
      updatedAt: ts,
    };
    store.boards[idx] = updated;
    writeStore(settings, store);
    return { ...updated, widgets: sortWidgets(updated.widgets) };
  }

  const template = ["monitor", "kanban", "blank"].includes(input.template) ? input.template : "blank";
  const widgets = Array.isArray(input.widgets)
    ? input.widgets.map((w, i) => normalizeWidget(w, settings.maxHistoryPoints, i))
    : buildTemplateWidgets(template, settings.maxHistoryPoints);
  const created = {
    id,
    name,
    description: String(input.description || ""),
    refreshSec:
      input.refreshSec !== undefined
        ? toInt(input.refreshSec, settings.defaultRefreshSec, 0, 3600)
        : settings.defaultRefreshSec,
    cronJobIds: normalizeStringList(input.cronJobIds),
    widgets,
    createdAt: ts,
    updatedAt: ts,
  };
  store.boards.push(created);
  writeStore(settings, store);
  return { ...created, widgets: sortWidgets(created.widgets) };
}

export function deleteBoard(boardId, settings = getSettings()) {
  const id = String(boardId || "").trim();
  assertMutableBoard(id);
  const store = readStore(settings);
  const next = store.boards.filter((b) => b.id !== id);
  if (next.length === store.boards.length) {
    throw new Error(`Board not found: ${id}`);
  }
  store.boards = next;
  writeStore(settings, store);
  return { deleted: true, boardId: id };
}

export function upsertWidget(boardId, widgetInput = {}, settings = getSettings()) {
  const id = String(boardId || "").trim();
  assertMutableBoard(id);
  const store = readStore(settings);
  const board = store.boards.find((b) => b.id === id);
  if (!board) throw new Error(`Board not found: ${id}`);
  if (!Array.isArray(board.widgets)) board.widgets = [];

  const widgetId = widgetInput?.id ? safeId(widgetInput.id, "w") : safeId(widgetInput?.title || widgetInput?.type || "w", "w");
  const idx = board.widgets.findIndex((w) => w.id === widgetId);
  const ts = nowIso();

  let widget;
  if (idx >= 0) {
    const existing = board.widgets[idx];
    const nextType = VALID_WIDGET_TYPES.has(String(widgetInput.type || "").trim().toLowerCase())
      ? String(widgetInput.type).trim().toLowerCase()
      : existing.type;
    widget = normalizeWidget(
      {
        ...existing,
        ...widgetInput,
        id: existing.id,
        type: nextType,
        data: widgetInput.data !== undefined ? widgetInput.data : nextType === existing.type ? existing.data : {},
        updatedAt: ts,
      },
      settings.maxHistoryPoints,
      existing.order ?? idx,
    );
    board.widgets[idx] = widget;
  } else {
    const maxOrder = board.widgets.reduce((m, w) => Math.max(m, Number(w.order) || 0), -1);
    widget = normalizeWidget(
      { ...widgetInput, id: widgetId, order: widgetInput.order ?? maxOrder + 1, updatedAt: ts },
      settings.maxHistoryPoints,
      maxOrder + 1,
    );
    board.widgets.push(widget);
  }
  board.updatedAt = ts;
  writeStore(settings, store);
  return { board: { ...board, widgets: sortWidgets(board.widgets) }, widget };
}

export function deleteWidget(boardId, widgetId, settings = getSettings()) {
  const bId = String(boardId || "").trim();
  assertMutableBoard(bId);
  const wId = String(widgetId || "").trim();
  const store = readStore(settings);
  const board = store.boards.find((b) => b.id === bId);
  if (!board) throw new Error(`Board not found: ${bId}`);
  const before = (board.widgets || []).length;
  board.widgets = (board.widgets || []).filter((w) => w.id !== wId);
  if (board.widgets.length === before) throw new Error(`Widget not found: ${wId}`);
  board.updatedAt = nowIso();
  writeStore(settings, store);
  return { deleted: true, boardId: bId, widgetId: wId, board: { ...board, widgets: sortWidgets(board.widgets) } };
}

export function pushWidgetData(boardId, widgetId, payload = {}, settings = getSettings()) {
  const bId = String(boardId || "").trim();
  assertMutableBoard(bId);
  const wId = safeId(widgetId, "w");
  const store = readStore(settings);
  const board = store.boards.find((b) => b.id === bId);
  if (!board) throw new Error(`Board not found: ${bId}`);
  if (!Array.isArray(board.widgets)) board.widgets = [];

  const ts = typeof payload.ts === "string" && payload.ts.trim() ? payload.ts.trim() : nowIso();
  const mode = payload.mode === "append" ? "append" : "replace";
  let idx = board.widgets.findIndex((w) => w.id === wId);

  if (idx < 0) {
    if (payload.upsertWidget === false) throw new Error(`Widget not found: ${wId}`);
    const inferredType = VALID_WIDGET_TYPES.has(String(payload.type || "").trim().toLowerCase())
      ? String(payload.type).trim().toLowerCase()
      : Array.isArray(payload.series)
        ? "timeseries"
        : Array.isArray(payload.columns) || Array.isArray(payload.rows)
          ? "table"
          : Array.isArray(payload.items)
            ? "status"
            : typeof payload.content === "string"
              ? "markdown"
              : "metric";
    const maxOrder = board.widgets.reduce((m, w) => Math.max(m, Number(w.order) || 0), -1);
    const created = normalizeWidget(
      {
        id: wId,
        type: inferredType,
        title: payload.title || wId,
        span: payload.span || (inferredType === "metric" ? 1 : 2),
        order: maxOrder + 1,
        sourceLabel: payload.source || payload.sourceLabel || "",
        updatedAt: ts,
        data: {},
      },
      settings.maxHistoryPoints,
      maxOrder + 1,
    );
    board.widgets.push(created);
    idx = board.widgets.length - 1;
  }

  const widget = board.widgets[idx];
  const data = widget.data && typeof widget.data === "object" ? { ...widget.data } : {};
  const maxPoints = settings.maxHistoryPoints;

  if (payload.title) widget.title = String(payload.title).trim();
  if (payload.source || payload.sourceLabel) widget.sourceLabel = String(payload.source || payload.sourceLabel).trim();

  switch (widget.type) {
    case "metric": {
      if (payload.value !== undefined) data.value = payload.value;
      if (payload.unit !== undefined) data.unit = String(payload.unit ?? "");
      if (payload.delta !== undefined) data.delta = String(payload.delta ?? "");
      if (payload.status !== undefined) data.status = normalizeStatus(payload.status, data.status || "info");
      if (payload.subtitle !== undefined) data.subtitle = String(payload.subtitle ?? "");
      if (Array.isArray(payload.history)) {
        data.history = trimPoints(payload.history.map(normalizePoint).filter(Boolean), maxPoints);
      } else {
        const numericVal = Number(payload.value);
        const shouldAppend =
          payload.appendPoint === true ||
          (payload.appendPoint !== false && typeof payload.value === "number" && Number.isFinite(numericVal));
        if (shouldAppend && Number.isFinite(numericVal)) {
          const hist = Array.isArray(data.history) ? [...data.history] : [];
          hist.push({ ts, value: numericVal });
          data.history = trimPoints(hist, maxPoints);
        }
      }
      break;
    }
    case "timeseries": {
      if (payload.chartType === "bar" || payload.chartType === "line") data.chartType = payload.chartType;
      if (payload.unit !== undefined) data.unit = String(payload.unit ?? "");
      if (Array.isArray(payload.series)) {
        data.series = payload.series
          .filter((s) => s && typeof s === "object")
          .map((s) => ({
            name: String(s.name || "default").trim() || "default",
            unit: typeof s.unit === "string" ? s.unit : data.unit || "",
            points: trimPoints(
              (Array.isArray(s.points) ? s.points : []).map(normalizePoint).filter(Boolean),
              maxPoints,
            ),
          }));
      } else if (payload.value !== undefined || payload.point !== undefined) {
        const seriesName = String(payload.seriesName || payload.name || "default").trim() || "default";
        const numericVal =
          payload.point && typeof payload.point === "object"
            ? Number(payload.point.value)
            : Number(payload.value);
        const pointTs =
          payload.point && typeof payload.point === "object" && payload.point.ts
            ? String(payload.point.ts)
            : ts;
        if (!Number.isFinite(numericVal)) {
          throw new Error("timeseries push requires a numeric value or series array");
        }
        const series = Array.isArray(data.series) ? data.series.map((s) => ({ ...s, points: [...(s.points || [])] })) : [];
        let target = series.find((s) => s.name === seriesName);
        if (!target) {
          target = { name: seriesName, unit: payload.unit ? String(payload.unit) : data.unit || "", points: [] };
          series.push(target);
        } else if (payload.unit !== undefined) {
          target.unit = String(payload.unit ?? "");
        }
        target.points.push({ ts: pointTs, value: numericVal });
        target.points = trimPoints(target.points, maxPoints);
        data.series = series;
      }
      break;
    }
    case "table": {
      if (Array.isArray(payload.columns)) data.columns = payload.columns.map((c) => String(c ?? ""));
      if (Array.isArray(payload.rows)) {
        const incoming = payload.rows.map((r) => (Array.isArray(r) ? r : [r]));
        const nextRows = mode === "append" ? [...(Array.isArray(data.rows) ? data.rows : []), ...incoming] : incoming;
        data.rows = nextRows.slice(-MAX_TABLE_ROWS);
      }
      break;
    }
    case "status": {
      if (Array.isArray(payload.items)) {
        const normalized = payload.items
          .filter((i) => i && typeof i === "object")
          .map((i) => ({
            id: safeId(i.id || i.name || "item", "svc"),
            name: String(i.name || i.id || "Item").trim(),
            status: normalizeStatus(i.status, "ok"),
            detail: typeof i.detail === "string" ? i.detail : "",
            updatedAt: typeof i.updatedAt === "string" && i.updatedAt.trim() ? i.updatedAt.trim() : ts,
          }));
        if (mode === "append") {
          const map = new Map((Array.isArray(data.items) ? data.items : []).map((i) => [i.id, i]));
          for (const item of normalized) map.set(item.id, item);
          data.items = [...map.values()];
        } else {
          data.items = normalized;
        }
      }
      break;
    }
    case "markdown": {
      const incoming = payload.content !== undefined ? String(payload.content ?? "") : payload.value !== undefined ? String(payload.value ?? "") : "";
      if (mode === "append" && data.content) {
        data.content = `${data.content}\n\n---\n\n${incoming}`;
      } else {
        data.content = incoming;
      }
      break;
    }
    case "kanban": {
      const normalized = normalizeWidgetData("kanban", {
        columns: Array.isArray(payload.columns) ? payload.columns : data.columns,
        cards: Array.isArray(payload.cards) ? payload.cards : data.cards,
      }, maxPoints);
      data.columns = normalized.columns;
      data.cards = normalized.cards;
      break;
    }
    default:
      break;
  }

  widget.data = normalizeWidgetData(widget.type, data, maxPoints);
  widget.updatedAt = ts;
  board.widgets[idx] = widget;
  board.updatedAt = ts;
  writeStore(settings, store);
  return {
    boardId: board.id,
    widgetId: widget.id,
    updatedAt: ts,
    widget,
    board: { ...board, widgets: sortWidgets(board.widgets) },
  };
}

function requireKanbanWidget(store, boardId, widgetId) {
  const bId = String(boardId || "").trim();
  const wId = String(widgetId || "").trim();
  const board = store.boards.find((b) => b.id === bId);
  if (!board) throw new Error(`Board not found: ${bId}`);
  const widget = (board.widgets || []).find((w) => w.id === wId);
  if (!widget) throw new Error(`Widget not found: ${wId}`);
  if (widget.type !== "kanban") throw new Error(`Widget ${wId} is not a kanban widget`);
  if (!widget.data || typeof widget.data !== "object") {
    widget.data = normalizeWidgetData("kanban", {});
  }
  if (!Array.isArray(widget.data.columns) || widget.data.columns.length === 0) {
    widget.data.columns = DEFAULT_KANBAN_COLUMNS.map((c) => ({ ...c }));
  }
  if (!Array.isArray(widget.data.cards)) {
    widget.data.cards = [];
  }
  return { board, widget };
}

export function upsertCard(boardId, widgetId, cardInput = {}, settings = getSettings()) {
  const title = String(cardInput?.title || "").trim();
  const store = readStore(settings);
  const { board, widget } = requireKanbanWidget(store, boardId, widgetId);
  const colIds = new Set(widget.data.columns.map((c) => c.id));
  const requestedId = typeof cardInput?.id === "string" ? cardInput.id.trim() : "";
  const idx = requestedId ? widget.data.cards.findIndex((c) => c.id === requestedId) : -1;
  const ts = nowIso();

  let card;
  if (idx >= 0) {
    const existing = widget.data.cards[idx];
    const nextCol = cardInput.columnId && colIds.has(String(cardInput.columnId).trim())
      ? String(cardInput.columnId).trim()
      : existing.columnId;
    card = {
      ...existing,
      columnId: nextCol,
      title: title || existing.title,
      description: cardInput.description !== undefined ? String(cardInput.description ?? "") : existing.description || "",
      priority: cardInput.priority !== undefined ? normalizePriority(cardInput.priority, existing.priority) : existing.priority,
      tags: cardInput.tags !== undefined ? normalizeStringList(cardInput.tags) : existing.tags || [],
      threadId: cardInput.threadId !== undefined ? String(cardInput.threadId || "").trim() : existing.threadId || "",
      assignee: cardInput.assignee !== undefined ? String(cardInput.assignee || "").trim() : existing.assignee || "",
      updatedAt: ts,
    };
    widget.data.cards[idx] = card;
  } else {
    if (!title) throw new Error("Card title is required");
    const targetCol = cardInput.columnId && colIds.has(String(cardInput.columnId).trim())
      ? String(cardInput.columnId).trim()
      : widget.data.columns[0].id;
    card = {
      id: requestedId ? safeId(requestedId, "card") : safeId(title, "card"),
      columnId: targetCol,
      title,
      description: String(cardInput.description ?? ""),
      priority: normalizePriority(cardInput.priority, "medium"),
      tags: normalizeStringList(cardInput.tags),
      threadId: String(cardInput.threadId || "").trim(),
      assignee: String(cardInput.assignee || "").trim(),
      updatedAt: ts,
    };
    widget.data.cards.push(card);
  }
  widget.updatedAt = ts;
  board.updatedAt = ts;
  writeStore(settings, store);
  return { card, widget, board: { ...board, widgets: sortWidgets(board.widgets) } };
}

export function moveCard(boardId, widgetId, cardId, targetColumnId, targetIndex, settings = getSettings()) {
  const store = readStore(settings);
  const { board, widget } = requireKanbanWidget(store, boardId, widgetId);
  const colId = String(targetColumnId || "").trim();
  if (!widget.data.columns.some((c) => c.id === colId)) {
    throw new Error(`Column not found: ${colId}`);
  }
  const cId = String(cardId || "").trim();
  const idx = widget.data.cards.findIndex((c) => c.id === cId);
  if (idx < 0) throw new Error(`Card not found: ${cId}`);

  const [card] = widget.data.cards.splice(idx, 1);
  card.columnId = colId;
  card.updatedAt = nowIso();

  if (Number.isInteger(targetIndex) && targetIndex >= 0) {
    const colCards = widget.data.cards.filter((c) => c.columnId === colId);
    const otherCards = widget.data.cards.filter((c) => c.columnId !== colId);
    const clamped = Math.min(targetIndex, colCards.length);
    colCards.splice(clamped, 0, card);
    widget.data.cards = [...otherCards, ...colCards];
  } else {
    widget.data.cards.push(card);
  }

  widget.updatedAt = card.updatedAt;
  board.updatedAt = card.updatedAt;
  writeStore(settings, store);
  return { card, widget, board: { ...board, widgets: sortWidgets(board.widgets) } };
}

export function deleteCard(boardId, widgetId, cardId, settings = getSettings()) {
  const store = readStore(settings);
  const { board, widget } = requireKanbanWidget(store, boardId, widgetId);
  const cId = String(cardId || "").trim();
  const before = widget.data.cards.length;
  widget.data.cards = widget.data.cards.filter((c) => c.id !== cId);
  if (widget.data.cards.length === before) throw new Error(`Card not found: ${cId}`);
  const ts = nowIso();
  widget.updatedAt = ts;
  board.updatedAt = ts;
  writeStore(settings, store);
  return { deleted: true, cardId: cId, widget, board: { ...board, widgets: sortWidgets(board.widgets) } };
}

export function bindCronJob(boardId, { widgetId = "", jobId = "", unbind = false } = {}, settings = getSettings()) {
  assertMutableBoard(boardId);
  const store = readStore(settings);
  const board = store.boards.find((b) => b.id === String(boardId || "").trim());
  if (!board) throw new Error(`Board not found: ${boardId}`);
  const jId = String(jobId || "").trim();
  const wId = String(widgetId || "").trim();
  const ts = nowIso();

  if (wId) {
    const widget = (board.widgets || []).find((w) => w.id === wId);
    if (!widget) throw new Error(`Widget not found: ${wId}`);
    widget.cronJobId = unbind ? "" : jId;
    widget.updatedAt = ts;
  } else {
    const set = new Set(normalizeStringList(board.cronJobIds));
    if (unbind) {
      set.delete(jId);
      // Also clear matching widget binding so unlink removes it completely.
      for (const w of board.widgets || []) {
        if (w.cronJobId === jId) w.cronJobId = "";
      }
    } else if (jId) {
      set.add(jId);
    }
    board.cronJobIds = [...set];
  }
  board.updatedAt = ts;
  writeStore(settings, store);
  return { ...board, widgets: sortWidgets(board.widgets) };
}

// --- Host API v1 & cross-plugin RPC bridge ---

export function hasHostBridge() {
  return Boolean(process.env.T3LITE_HOST_ENDPOINT && process.env.T3LITE_HOST_TOKEN);
}

export async function callHost(method, params = {}) {
  const endpoint = process.env.T3LITE_HOST_ENDPOINT;
  const token = process.env.T3LITE_HOST_TOKEN;
  if (!endpoint || !token) {
    throw new Error("T3Lite host bridge is unavailable");
  }
  const resp = await fetch(endpoint, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${token}`,
      "X-T3Lite-Plugin-Id": "board",
    },
    body: JSON.stringify({ method, params }),
  });
  const text = await resp.text();
  let data = {};
  try {
    data = text ? JSON.parse(text) : {};
  } catch {
    data = { raw: text };
  }
  if (!resp.ok) {
    throw new Error(data.error || `Host API ${method} failed (${resp.status})`);
  }
  return data;
}

export async function emitCliAudit(action, status, details = {}) {
  const endpoint = process.env.T3LITE_AUDIT_ENDPOINT;
  const token = process.env.T3LITE_HOST_TOKEN;
  if (!endpoint || !token) return;
  try {
    await fetch(endpoint, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${token}`,
        "X-T3Lite-Plugin-Id": "board",
      },
      body: JSON.stringify({
        pluginId: "board",
        channel: "plugin",
        action,
        status,
        actorType: "cli",
        actorId: "board-cli",
        paramsSummary: details.params || {},
        resultSummary: details.result || undefined,
        error: details.error || "",
      }),
    });
  } catch {
    // Best-effort audit reporting.
  }
}

export async function callCronPlugin(method, params = {}) {
  return callHost("core.plugins.call", {
    pluginId: "cron",
    method,
    params,
  });
}

export async function listCronJobsSafe() {
  if (!hasHostBridge()) return { available: false, jobs: [], reason: "host bridge unavailable" };
  try {
    const res = await callCronPlugin("cron.list", {});
    return {
      available: true,
      jobs: Array.isArray(res?.jobs) ? res.jobs : [],
      activeRunIds: Array.isArray(res?.activeRunIds) ? res.activeRunIds : [],
    };
  } catch (err) {
    return {
      available: false,
      jobs: [],
      reason: err instanceof Error ? err.message : String(err),
    };
  }
}

export async function getCronRunsSafe(jobId, limit = 1) {
  if (!hasHostBridge()) return [];
  try {
    const res = await callCronPlugin("cron.runs", { jobId, limit });
    return Array.isArray(res?.runs) ? res.runs : [];
  } catch {
    return [];
  }
}

export async function enrichBoardWithCron(board) {
  const widgetCronIds = (board.widgets || []).map((w) => w.cronJobId).filter(Boolean);
  const linkedIds = normalizeStringList([...(board.cronJobIds || []), ...widgetCronIds]);
  if (linkedIds.length === 0) {
    return { ...board, cronAvailable: hasHostBridge(), linkedCronJobs: [] };
  }
  const cronList = await listCronJobsSafe();
  if (!cronList.available) {
    return {
      ...board,
      cronAvailable: false,
      cronReason: cronList.reason || "",
      linkedCronJobs: linkedIds.map((id) => ({ id, missing: true })),
    };
  }
  const jobMap = new Map(cronList.jobs.map((j) => [j.id, j]));
  const linkedCronJobs = await Promise.all(
    linkedIds.map(async (id) => {
      const job = jobMap.get(id);
      if (!job) return { id, missing: true };
      const runs = await getCronRunsSafe(id, 1);
      const lastRun = runs[0] || null;
      return {
        id: job.id,
        name: job.name,
        kind: job.kind,
        schedule: job.schedule,
        enabled: Boolean(job.enabled),
        lastRun: lastRun
          ? {
              id: lastRun.id,
              status: lastRun.status,
              startedAt: lastRun.startedAt,
              finishedAt: lastRun.finishedAt,
              durationMs: lastRun.durationMs,
              threadId: lastRun.threadId || "",
              trigger: lastRun.trigger || "",
            }
          : null,
      };
    }),
  );
  return { ...board, cronAvailable: true, linkedCronJobs };
}

export async function getHostMeta(settings = getSettings()) {
  const meta = {
    cliPath: settings.cliPath,
    dataDir: settings.dataDir,
    defaultRefreshSec: settings.defaultRefreshSec,
    projects: settings.projects || [],
    providers: [],
    defaultModelSelection: null,
    cronAvailable: false,
    plugins: [],
  };
  if (!hasHostBridge()) return meta;
  const [projRes, provRes, pluginRes] = await Promise.allSettled([
    callHost("core.workspace.listProjects", {}),
    callHost("core.workspace.listProviders", {}),
    callHost("core.plugins.list", {}),
  ]);
  if (projRes.status === "fulfilled" && Array.isArray(projRes.value?.projects)) {
    meta.projects = projRes.value.projects;
  }
  if (provRes.status === "fulfilled") {
    meta.providers = Array.isArray(provRes.value?.providers) ? provRes.value.providers : [];
    meta.defaultModelSelection = provRes.value?.defaultModelSelection || null;
  }
  if (pluginRes.status === "fulfilled" && Array.isArray(pluginRes.value?.plugins)) {
    meta.plugins = pluginRes.value.plugins;
    meta.cronAvailable = pluginRes.value.plugins.some((p) => p.id === "cron" && p.enabled);
  }
  return meta;
}
