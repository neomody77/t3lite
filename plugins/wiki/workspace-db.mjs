import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { fileURLToPath } from "node:url";

const MODULE_DIR = path.dirname(fileURLToPath(import.meta.url));
export const USAGE_BOARD_ID = "usage";
export const DEFAULT_DASHBOARD_PAGE = "";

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
const VALID_IMAGE_MIMES = new Set(["image/png", "image/jpeg", "image/webp", "image/gif"]);
const MIME_BY_EXT = {
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".webp": "image/webp",
  ".gif": "image/gif",
  ".svg": "image/svg+xml",
  ".pdf": "application/pdf",
  ".txt": "text/plain",
  ".md": "text/markdown",
  ".markdown": "text/markdown",
  ".csv": "text/csv",
  ".tsv": "text/tab-separated-values",
  ".json": "application/json",
  ".yaml": "application/yaml",
  ".yml": "application/yaml",
  ".xml": "application/xml",
  ".html": "text/html",
  ".htm": "text/html",
  ".zip": "application/zip",
  ".tar": "application/x-tar",
  ".gz": "application/gzip",
  ".tgz": "application/gzip",
  ".7z": "application/x-7z-compressed",
  ".rar": "application/vnd.rar",
  ".doc": "application/msword",
  ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
  ".xls": "application/vnd.ms-excel",
  ".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
  ".ppt": "application/vnd.ms-powerpoint",
  ".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
  ".mp3": "audio/mpeg",
  ".wav": "audio/wav",
  ".m4a": "audio/mp4",
  ".ogg": "audio/ogg",
  ".mp4": "video/mp4",
  ".mov": "video/quicktime",
  ".webm": "video/webm",
  ".js": "text/javascript",
  ".mjs": "text/javascript",
  ".cjs": "text/javascript",
  ".ts": "text/typescript",
  ".tsx": "text/typescript",
  ".jsx": "text/javascript",
  ".py": "text/x-python",
  ".go": "text/x-go",
  ".rs": "text/x-rust",
  ".java": "text/x-java-source",
  ".c": "text/x-c",
  ".cpp": "text/x-c++",
  ".h": "text/x-c",
  ".sh": "text/x-shellscript",
  ".sql": "text/x-sql",
  ".log": "text/plain",
  ".toml": "application/toml",
  ".ini": "text/plain",
  ".conf": "text/plain",
};
const MAX_TABLE_ROWS = 500;
const MAX_ASSET_BYTES = 10 * 1024 * 1024;

export function isImageMime(mimeType) {
  const clean = String(mimeType || "").split(";", 1)[0].trim().toLowerCase();
  return VALID_IMAGE_MIMES.has(clean);
}

export function inferMimeType(filename = "", rawMimeType = "") {
  const normalized = String(rawMimeType || "").split(";", 1)[0].trim().toLowerCase();
  if (
    normalized &&
    normalized !== "application/octet-stream" &&
    /^[a-z0-9.+-]+\/[a-z0-9.+-]+$/i.test(normalized)
  ) {
    return normalized;
  }
  const ext = path.extname(String(filename || "")).toLowerCase();
  if (ext && MIME_BY_EXT[ext]) return MIME_BY_EXT[ext];
  return "application/octet-stream";
}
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

export function loadPluginContext(env = process.env) {
  const ctxPath = env.T3LITE_PLUGIN_CONTEXT_WIKI || env.T3LITE_PLUGIN_CONTEXT_FILE;
  if (!ctxPath) {
    return {
      pluginId: "wiki",
      pluginDir: MODULE_DIR,
      baseDir: env.T3LITE_BASE_DIR || "",
      config: {},
      projects: [],
    };
  }
  try {
    const parsed = JSON.parse(fs.readFileSync(ctxPath, "utf8"));
    return {
      pluginId: parsed.pluginId || "wiki",
      pluginDir: parsed.pluginDir || MODULE_DIR,
      baseDir: parsed.baseDir || env.T3LITE_BASE_DIR || "",
      config: parsed.config && typeof parsed.config === "object" ? parsed.config : {},
      projects: Array.isArray(parsed.projects) ? parsed.projects : [],
    };
  } catch {
    return {
      pluginId: "wiki",
      pluginDir: MODULE_DIR,
      baseDir: env.T3LITE_BASE_DIR || "",
      config: {},
      projects: [],
    };
  }
}

export function getSettings(ctx = loadPluginContext(), overrides = {}) {
  const cfg = ctx.config || {};
  const dbPath = path.resolve(
    expandHome(overrides.dbPath) ||
      expandHome(process.env.T3LITE_WORKSPACE_DB) ||
      expandHome(cfg.workspaceDbPath) ||
      path.join(os.homedir(), ".local", "share", "t3lite", "workspace", "workspace.sqlite"),
  );
  const wikiRoot = path.resolve(
    expandHome(overrides.wikiRoot) ||
      expandHome(process.env.T3LITE_WIKI_ROOT) ||
      expandHome(cfg.rootDir) ||
      path.join(os.homedir(), ".local", "share", "t3lite", "wiki"),
  );
  const legacyBoardsFile = path.resolve(
    expandHome(overrides.legacyBoardsFile) ||
      (overrides.dataDir ? path.join(expandHome(overrides.dataDir), "boards.json") : "") ||
      (process.env.T3LITE_BOARD_DATA_DIR
        ? path.join(expandHome(process.env.T3LITE_BOARD_DATA_DIR), "boards.json")
        : "") ||
      path.join(os.homedir(), ".local", "share", "t3lite", "board", "boards.json"),
  );
  return {
    dbPath,
    wikiRoot,
    legacyBoardsFile,
    pluginDir: ctx.pluginDir || MODULE_DIR,
    cliPath: path.join(MODULE_DIR, "cli.mjs"),
    maxHistoryPoints: toInt(cfg.maxHistoryPoints, 200, 10, 5000),
    defaultRefreshSec: toInt(cfg.defaultRefreshSec, 30, 0, 3600),
    skipLegacyMigration: Boolean(overrides.skipLegacyMigration),
    projects: Array.isArray(ctx.projects) ? ctx.projects : [],
  };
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

function parseJson(raw, fallback) {
  if (!raw || typeof raw !== "string") return fallback;
  try {
    return JSON.parse(raw);
  } catch {
    return fallback;
  }
}

function ensureSchema(db) {
  db.exec(`
    PRAGMA journal_mode = WAL;
    PRAGMA busy_timeout = 5000;
    PRAGMA foreign_keys = ON;

    CREATE TABLE IF NOT EXISTS meta (
      key TEXT PRIMARY KEY,
      value TEXT NOT NULL
    );

    CREATE TABLE IF NOT EXISTS boards (
      id TEXT PRIMARY KEY,
      name TEXT NOT NULL,
      description TEXT NOT NULL DEFAULT '',
      project_id TEXT NOT NULL DEFAULT '',
      refresh_sec INTEGER NOT NULL DEFAULT 30,
      page_path TEXT NOT NULL DEFAULT '',
      cron_job_ids_json TEXT NOT NULL DEFAULT '[]',
      created_at TEXT NOT NULL,
      updated_at TEXT NOT NULL
    );

    CREATE TABLE IF NOT EXISTS widgets (
      id TEXT PRIMARY KEY,
      board_id TEXT NOT NULL,
      widget_key TEXT NOT NULL,
      type TEXT NOT NULL,
      title TEXT NOT NULL,
      span INTEGER NOT NULL DEFAULT 1,
      sort_order INTEGER NOT NULL DEFAULT 0,
      config_json TEXT NOT NULL DEFAULT '{}',
      data_json TEXT NOT NULL DEFAULT '{}',
      cron_job_id TEXT NOT NULL DEFAULT '',
      created_at TEXT NOT NULL,
      updated_at TEXT NOT NULL,
      UNIQUE(board_id, widget_key),
      FOREIGN KEY(board_id) REFERENCES boards(id) ON DELETE CASCADE
    );

    CREATE TABLE IF NOT EXISTS widget_points (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      widget_id TEXT NOT NULL,
      series_name TEXT NOT NULL,
      ts TEXT NOT NULL,
      value REAL NOT NULL,
      meta_json TEXT NOT NULL DEFAULT '{}',
      FOREIGN KEY(widget_id) REFERENCES widgets(id) ON DELETE CASCADE
    );

    CREATE INDEX IF NOT EXISTS idx_widget_points_lookup
      ON widget_points(widget_id, series_name, ts);

    CREATE TABLE IF NOT EXISTS kanban_cards (
      id TEXT PRIMARY KEY,
      widget_id TEXT NOT NULL,
      column_id TEXT NOT NULL,
      position INTEGER NOT NULL DEFAULT 0,
      title TEXT NOT NULL,
      description TEXT NOT NULL DEFAULT '',
      priority TEXT NOT NULL DEFAULT 'medium',
      tags_json TEXT NOT NULL DEFAULT '[]',
      thread_id TEXT NOT NULL DEFAULT '',
      created_at TEXT NOT NULL,
      updated_at TEXT NOT NULL,
      FOREIGN KEY(widget_id) REFERENCES widgets(id) ON DELETE CASCADE
    );

    CREATE INDEX IF NOT EXISTS idx_kanban_cards_lookup
      ON kanban_cards(widget_id, column_id, position);

    CREATE TABLE IF NOT EXISTS assets (
      id TEXT PRIMARY KEY,
      sha256 TEXT UNIQUE NOT NULL,
      mime_type TEXT NOT NULL,
      filename TEXT NOT NULL DEFAULT '',
      size_bytes INTEGER NOT NULL,
      data BLOB NOT NULL,
      created_at TEXT NOT NULL
    );

    CREATE TABLE IF NOT EXISTS workspace_meta (
      key TEXT PRIMARY KEY,
      value TEXT NOT NULL,
      updated_at TEXT NOT NULL
    );
  `);
}

function writeBoardMarkdownPage(settings, board, widgetKeys) {
  if (!settings.wikiRoot || !board || !board.id || board.id === USAGE_BOARD_ID) return "";
  const relPath = board.pagePath || `boards/${safeId(board.id, "board")}.md`;
  const fullPath = path.join(settings.wikiRoot, relPath);
  if (fs.existsSync(fullPath)) return relPath;
  fs.mkdirSync(path.dirname(fullPath), { recursive: true });
  const lines = [
    "---",
    `title: ${JSON.stringify(board.name || board.id)}`,
    `tags: ["board"]`,
    `updatedAt: ${nowIso()}`,
    "---",
    "",
    `# ${board.name || board.id}`,
    "",
  ];
  if (board.description) {
    lines.push(board.description, "");
  }
  for (const key of widgetKeys) {
    lines.push("```t3-widget", JSON.stringify({ boardId: board.id, widgetId: key }), "```", "");
  }
  fs.writeFileSync(fullPath, lines.join("\n"), "utf8");
  return relPath;
}

function widgetInternalId(boardId, widgetKey) {
  return `${boardId}::${widgetKey}`;
}

function normalizeKanbanColumns(raw) {
  const cols = Array.isArray(raw) ? raw : DEFAULT_KANBAN_COLUMNS;
  const out = [];
  const seen = new Set();
  for (const c of cols) {
    const id = safeId(c?.id || c?.title, "col");
    if (seen.has(id)) continue;
    seen.add(id);
    out.push({ id, title: String(c?.title || id).trim() || id });
  }
  return out.length > 0 ? out : [...DEFAULT_KANBAN_COLUMNS];
}

function pruneSeriesPoints(db, widgetId, seriesName, maxPoints) {
  const countRow = db
    .prepare("SELECT COUNT(*) AS cnt FROM widget_points WHERE widget_id = ? AND series_name = ?")
    .get(widgetId, seriesName);
  const excess = Number(countRow?.cnt || 0) - maxPoints;
  if (excess <= 0) return;
  db.prepare(
    `DELETE FROM widget_points WHERE id IN (
      SELECT id FROM widget_points
      WHERE widget_id = ? AND series_name = ?
      ORDER BY id ASC
      LIMIT ?
    )`,
  ).run(widgetId, seriesName, excess);
}

function migrateLegacyBoardsIfNeeded(db, settings) {
  if (settings.skipLegacyMigration) return;
  const flag = db.prepare("SELECT value FROM meta WHERE key = 'migrated_boards_json_at'").get();
  if (flag?.value) return;
  const legacyFile = settings.legacyBoardsFile;
  if (!legacyFile || !fs.existsSync(legacyFile)) {
    db.prepare("INSERT OR REPLACE INTO meta (key, value) VALUES ('migrated_boards_json_at', ?)").run(
      `none:${nowIso()}`,
    );
    return;
  }
  let parsed;
  try {
    parsed = JSON.parse(fs.readFileSync(legacyFile, "utf8"));
  } catch {
    return;
  }
  const boards = Array.isArray(parsed?.boards) ? parsed.boards : [];
  const ts = nowIso();
  db.exec("BEGIN");
  try {
    const insertBoard = db.prepare(
      `INSERT OR IGNORE INTO boards
        (id, name, description, project_id, refresh_sec, page_path, cron_job_ids_json, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    );
    const insertWidget = db.prepare(
      `INSERT OR REPLACE INTO widgets
        (id, board_id, widget_key, type, title, span, sort_order, config_json, data_json, cron_job_id, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    );
    const insertPoint = db.prepare(
      `INSERT INTO widget_points (widget_id, series_name, ts, value, meta_json) VALUES (?, ?, ?, ?, '{}')`,
    );
    const insertCard = db.prepare(
      `INSERT OR REPLACE INTO kanban_cards
        (id, widget_id, column_id, position, title, description, priority, tags_json, thread_id, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    );

    const pagesToWrite = [];
    for (const rawBoard of boards) {
      const boardId = safeId(rawBoard?.id || rawBoard?.name, "board");
      if (boardId === USAGE_BOARD_ID) continue;
      const name = String(rawBoard?.name || boardId).trim();
      const description = String(rawBoard?.description || "").trim();
      const projectId = String(rawBoard?.projectId || "").trim();
      const refreshSec = toInt(rawBoard?.refreshSec, settings.defaultRefreshSec, 0, 3600);
      const pagePath = `boards/${boardId}.md`;
      const cronJobIds = normalizeStringList(rawBoard?.cronJobIds);
      insertBoard.run(
        boardId,
        name,
        description,
        projectId,
        refreshSec,
        pagePath,
        JSON.stringify(cronJobIds),
        String(rawBoard?.createdAt || ts),
        String(rawBoard?.updatedAt || ts),
      );
      const rawWidgets = Array.isArray(rawBoard?.widgets) ? rawBoard.widgets : [];
      const widgetKeys = [];
      rawWidgets.forEach((rawW, idx) => {
        const wKey = safeId(rawW?.id || rawW?.title, `w-${idx + 1}`);
        const wId = widgetInternalId(boardId, wKey);
        const type = VALID_WIDGET_TYPES.has(rawW?.type) ? rawW.type : "markdown";
        const title = String(rawW?.title || wKey).trim();
        const span = Math.min(3, Math.max(1, toInt(rawW?.span, 1, 1, 3)));
        const cronJobId = String(rawW?.cronJobId || "").trim();
        const rawData = rawW?.data && typeof rawW.data === "object" ? { ...rawW.data } : {};
        const config = {};

        if (type === "kanban") {
          config.columns = normalizeKanbanColumns(rawData.columns);
          delete rawData.columns;
        }
        if (type === "timeseries") {
          config.chartType = rawData.chartType === "bar" ? "bar" : "line";
          config.unit = String(rawData.unit || "").trim();
        }
        if (type === "metric") {
          config.unit = String(rawData.unit || "").trim();
        }
        const historyPoints = Array.isArray(rawData.history) ? rawData.history : [];
        const seriesList = Array.isArray(rawData.series) ? rawData.series : [];
        const cards = Array.isArray(rawData.cards) ? rawData.cards : [];
        delete rawData.history;
        delete rawData.series;
        delete rawData.cards;

        insertWidget.run(
          wId,
          boardId,
          wKey,
          type,
          title,
          span,
          Number.isFinite(Number(rawW?.order)) ? Number(rawW.order) : idx,
          JSON.stringify(config),
          JSON.stringify(rawData),
          cronJobId,
          String(rawW?.createdAt || ts),
          String(rawW?.updatedAt || ts),
        );
        widgetKeys.push(wKey);

        if (type === "metric") {
          for (const pt of historyPoints) {
            const v = Number(pt?.value);
            if (!Number.isFinite(v)) continue;
            insertPoint.run(wId, "value", String(pt?.ts || ts), v);
          }
          pruneSeriesPoints(db, wId, "value", settings.maxHistoryPoints);
        } else if (type === "timeseries") {
          for (const s of seriesList) {
            const sName = String(s?.name || "value").trim() || "value";
            for (const pt of Array.isArray(s?.points) ? s.points : []) {
              const v = Number(pt?.value);
              if (!Number.isFinite(v)) continue;
              insertPoint.run(wId, sName, String(pt?.ts || pt?.x || ts), v);
            }
            pruneSeriesPoints(db, wId, sName, settings.maxHistoryPoints);
          }
        } else if (type === "kanban") {
          const validCols = new Set(config.columns.map((c) => c.id));
          cards.forEach((c, cIdx) => {
            const cId = safeId(c?.id || c?.title, `card-${cIdx + 1}`);
            const colId = validCols.has(c?.columnId) ? c.columnId : config.columns[0].id;
            insertCard.run(
              `${wId}::${cId}`,
              wId,
              colId,
              cIdx,
              String(c?.title || "Untitled").trim(),
              String(c?.description || ""),
              normalizePriority(c?.priority),
              JSON.stringify(normalizeStringList(c?.tags)),
              String(c?.threadId || ""),
              String(c?.createdAt || ts),
              String(c?.updatedAt || ts),
            );
          });
        }
      });
      pagesToWrite.push({
        board: { id: boardId, name, description, pagePath },
        widgetKeys,
      });
    }
    db.prepare("INSERT OR REPLACE INTO meta (key, value) VALUES ('migrated_boards_json_at', ?)").run(ts);
    db.exec("COMMIT");

    for (const item of pagesToWrite) {
      try {
        writeBoardMarkdownPage(settings, item.board, item.widgetKeys);
      } catch {
        // Ignore wiki write errors during migration; board remains intact in SQLite.
      }
    }
  } catch (err) {
    db.exec("ROLLBACK");
    throw err;
  }
}

export function withDb(settings, fn) {
  const s = settings || getSettings();
  fs.mkdirSync(path.dirname(s.dbPath), { recursive: true, mode: 0o700 });
  const db = new DatabaseSync(s.dbPath);
  try {
    ensureSchema(db);
    migrateLegacyBoardsIfNeeded(db, s);
    return fn(db, s);
  } finally {
    db.close();
  }
}

function hydrateWidget(db, row) {
  if (!row) return null;
  const config = parseJson(row.config_json, {});
  const data = parseJson(row.data_json, {});

  if (row.type === "metric") {
    const pts = db
      .prepare(
        `SELECT ts, value FROM widget_points
         WHERE widget_id = ? AND series_name = 'value'
         ORDER BY id ASC`,
      )
      .all(row.id);
    if (config.unit && data.unit === undefined) data.unit = config.unit;
    data.history = pts.map((p) => ({ ts: p.ts, value: Number(p.value) }));
  } else if (row.type === "timeseries") {
    const pts = db
      .prepare(
        `SELECT series_name, ts, value FROM widget_points
         WHERE widget_id = ?
         ORDER BY series_name ASC, id ASC`,
      )
      .all(row.id);
    const bySeries = new Map();
    for (const p of pts) {
      if (!bySeries.has(p.series_name)) bySeries.set(p.series_name, []);
      bySeries.get(p.series_name).push({ ts: p.ts, value: Number(p.value) });
    }
    data.chartType = config.chartType || data.chartType || "line";
    if (config.unit && data.unit === undefined) data.unit = config.unit;
    data.series = [...bySeries.entries()].map(([name, points]) => ({ name, points }));
  } else if (row.type === "kanban") {
    const columns = normalizeKanbanColumns(config.columns);
    const cardRows = db
      .prepare(
        `SELECT id, column_id, position, title, description, priority, tags_json, thread_id, created_at, updated_at
         FROM kanban_cards
         WHERE widget_id = ?
         ORDER BY column_id ASC, position ASC, created_at ASC`,
      )
      .all(row.id);
    const prefix = `${row.id}::`;
    data.columns = columns;
    data.cards = cardRows.map((c) => ({
      id: c.id.startsWith(prefix) ? c.id.slice(prefix.length) : c.id,
      columnId: c.column_id,
      title: c.title,
      description: c.description,
      priority: c.priority,
      tags: parseJson(c.tags_json, []),
      threadId: c.thread_id,
      createdAt: c.created_at,
      updatedAt: c.updated_at,
    }));
  }

  return {
    id: row.widget_key,
    boardId: row.board_id,
    type: row.type,
    title: row.title,
    span: Number(row.span) || 1,
    order: Number(row.sort_order) || 0,
    cronJobId: row.cron_job_id || "",
    data,
    createdAt: row.created_at,
    updatedAt: row.updated_at,
  };
}

function hydrateBoard(db, row) {
  if (!row) return null;
  const widgetRows = db
    .prepare("SELECT * FROM widgets WHERE board_id = ? ORDER BY sort_order ASC, created_at ASC")
    .all(row.id);
  return {
    id: row.id,
    name: row.name,
    description: row.description,
    projectId: row.project_id,
    refreshSec: Number(row.refresh_sec) || 0,
    pagePath: row.page_path || "",
    cronJobIds: parseJson(row.cron_job_ids_json, []),
    widgets: widgetRows.map((w) => hydrateWidget(db, w)),
    createdAt: row.created_at,
    updatedAt: row.updated_at,
  };
}

function ensureBoardRow(db, settings, boardId, fallbackName = "") {
  const id = safeId(boardId, "board");
  const existing = db.prepare("SELECT * FROM boards WHERE id = ?").get(id);
  if (existing) return existing;
  const ts = nowIso();
  const name = String(fallbackName || id).trim();
  const pagePath = `boards/${id}.md`;
  db.prepare(
    `INSERT INTO boards (id, name, description, project_id, refresh_sec, page_path, cron_job_ids_json, created_at, updated_at)
     VALUES (?, ?, '', '', ?, ?, '[]', ?, ?)`,
  ).run(id, name, settings.defaultRefreshSec, pagePath, ts, ts);
  return db.prepare("SELECT * FROM boards WHERE id = ?").get(id);
}

export function listBoards(filter = {}, settings = getSettings()) {
  return withDb(settings, (db) => {
    const rows = db.prepare("SELECT * FROM boards ORDER BY updated_at DESC").all();
    const projectId = String(filter?.projectId || "").trim();
    const out = [];
    for (const row of rows) {
      if (projectId && row.project_id !== projectId) continue;
      const countRow = db.prepare("SELECT COUNT(*) AS cnt FROM widgets WHERE board_id = ?").get(row.id);
      out.push({
        id: row.id,
        name: row.name,
        description: row.description,
        projectId: row.project_id,
        refreshSec: Number(row.refresh_sec) || 0,
        pagePath: row.page_path || "",
        cronJobIds: parseJson(row.cron_job_ids_json, []),
        widgetCount: Number(countRow?.cnt || 0),
        createdAt: row.created_at,
        updatedAt: row.updated_at,
      });
    }
    return out;
  });
}

export function getBoard(boardId, settings = getSettings()) {
  const id = safeId(boardId, "board");
  if (id === USAGE_BOARD_ID) {
    return {
      id: USAGE_BOARD_ID,
      name: "Usage",
      description: "Token usage, costs, and provider quotas.",
      system: true,
      widgets: [],
      createdAt: "",
      updatedAt: "",
    };
  }
  return withDb(settings, (db) => {
    const row = db.prepare("SELECT * FROM boards WHERE id = ?").get(id);
    if (!row) throw new Error(`Board not found: ${id}`);
    return hydrateBoard(db, row);
  });
}

export function getWidget(boardId, widgetId, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  const wKey = safeId(widgetId, "widget");
  return withDb(settings, (db) => {
    const row = db
      .prepare("SELECT * FROM widgets WHERE board_id = ? AND widget_key = ?")
      .get(bId, wKey);
    if (!row) throw new Error(`Widget not found: ${bId}/${wKey}`);
    const boardRow = db.prepare("SELECT refresh_sec, name FROM boards WHERE id = ?").get(bId);
    const widget = hydrateWidget(db, row);
    return {
      ...widget,
      boardName: boardRow?.name || bId,
      refreshSec: Number(boardRow?.refresh_sec ?? settings.defaultRefreshSec),
    };
  });
}

export function upsertBoard(input = {}, settings = getSettings()) {
  const id = safeId(input.id || input.name, "board");
  if (id === USAGE_BOARD_ID) throw new Error("Cannot modify built-in usage board");
  return withDb(settings, (db, s) => {
    const existing = db.prepare("SELECT * FROM boards WHERE id = ?").get(id);
    const ts = nowIso();
    const name = String(input.name ?? existing?.name ?? id).trim() || id;
    const description = String(input.description ?? existing?.description ?? "").trim();
    const projectId = String(input.projectId ?? existing?.project_id ?? "").trim();
    const refreshSec =
      input.refreshSec !== undefined
        ? toInt(input.refreshSec, s.defaultRefreshSec, 0, 3600)
        : Number(existing?.refresh_sec ?? s.defaultRefreshSec);
    const pagePath = String(input.pagePath ?? existing?.page_path ?? `boards/${id}.md`).trim();
    const cronJobIds =
      input.cronJobIds !== undefined
        ? normalizeStringList(input.cronJobIds)
        : parseJson(existing?.cron_job_ids_json, []);

    if (existing) {
      db.prepare(
        `UPDATE boards SET name = ?, description = ?, project_id = ?, refresh_sec = ?, page_path = ?, cron_job_ids_json = ?, updated_at = ?
         WHERE id = ?`,
      ).run(name, description, projectId, refreshSec, pagePath, JSON.stringify(cronJobIds), ts, id);
    } else {
      db.prepare(
        `INSERT INTO boards (id, name, description, project_id, refresh_sec, page_path, cron_job_ids_json, created_at, updated_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      ).run(id, name, description, projectId, refreshSec, pagePath, JSON.stringify(cronJobIds), ts, ts);
    }
    const board = hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(id));
    if (!existing) {
      try {
        writeBoardMarkdownPage(s, board, board.widgets.map((w) => w.id));
      } catch {
        // Non-fatal
      }
    }
    return board;
  });
}

export function deleteBoard(boardId, settings = getSettings()) {
  const id = safeId(boardId, "board");
  if (id === USAGE_BOARD_ID) throw new Error("Cannot delete built-in usage board");
  return withDb(settings, (db) => {
    const res = db.prepare("DELETE FROM boards WHERE id = ?").run(id);
    if (res.changes === 0) throw new Error(`Board not found: ${id}`);
    return { deleted: true, boardId: id };
  });
}

export function upsertWidget(boardId, widgetInput = {}, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  if (bId === USAGE_BOARD_ID) throw new Error("Cannot modify built-in usage board");
  return withDb(settings, (db, s) => {
    const boardRow = ensureBoardRow(db, s, bId);
    const wKey = safeId(widgetInput.id || widgetInput.title, "widget");
    const wId = widgetInternalId(bId, wKey);
    const existing = db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId);
    const ts = nowIso();
    const rawType = String(widgetInput.type || existing?.type || "metric").trim();
    const type = VALID_WIDGET_TYPES.has(rawType) ? rawType : "metric";
    const title = String(widgetInput.title ?? existing?.title ?? wKey).trim() || wKey;
    const span =
      widgetInput.span !== undefined
        ? Math.min(3, Math.max(1, toInt(widgetInput.span, 1, 1, 3)))
        : Number(existing?.span || 1);
    const sortOrder =
      widgetInput.order !== undefined
        ? Number(widgetInput.order) || 0
        : existing
          ? Number(existing.sort_order) || 0
          : Number(
              db.prepare("SELECT COUNT(*) AS cnt FROM widgets WHERE board_id = ?").get(bId)?.cnt || 0,
            );
    const cronJobId =
      widgetInput.cronJobId !== undefined
        ? String(widgetInput.cronJobId || "").trim()
        : String(existing?.cron_job_id || "");
    const config = parseJson(existing?.config_json, {});
    const data = parseJson(existing?.data_json, {});
    if (widgetInput.data && typeof widgetInput.data === "object") {
      Object.assign(data, widgetInput.data);
    }
    if (type === "kanban") {
      config.columns = normalizeKanbanColumns(data.columns ?? config.columns);
      delete data.columns;
      delete data.cards;
    }
    if (type === "timeseries" && data.chartType) {
      config.chartType = data.chartType === "bar" ? "bar" : "line";
    }
    if (data.unit !== undefined) {
      config.unit = String(data.unit || "").trim();
    }

    if (existing) {
      db.prepare(
        `UPDATE widgets SET type = ?, title = ?, span = ?, sort_order = ?, config_json = ?, data_json = ?, cron_job_id = ?, updated_at = ?
         WHERE id = ?`,
      ).run(type, title, span, sortOrder, JSON.stringify(config), JSON.stringify(data), cronJobId, ts, wId);
    } else {
      db.prepare(
        `INSERT INTO widgets (id, board_id, widget_key, type, title, span, sort_order, config_json, data_json, cron_job_id, created_at, updated_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      ).run(wId, bId, wKey, type, title, span, sortOrder, JSON.stringify(config), JSON.stringify(data), cronJobId, ts, ts);
    }
    db.prepare("UPDATE boards SET updated_at = ? WHERE id = ?").run(ts, bId);
    const widget = hydrateWidget(db, db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId));
    const board = hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(bId));
    if (!existing && !fs.existsSync(path.join(s.wikiRoot, boardRow.page_path || `boards/${bId}.md`))) {
      try {
        writeBoardMarkdownPage(s, board, board.widgets.map((w) => w.id));
      } catch {
        // Non-fatal
      }
    }
    return { widget, board };
  });
}

export function deleteWidget(boardId, widgetId, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  const wKey = safeId(widgetId, "widget");
  return withDb(settings, (db) => {
    const res = db.prepare("DELETE FROM widgets WHERE board_id = ? AND widget_key = ?").run(bId, wKey);
    if (res.changes === 0) throw new Error(`Widget not found: ${bId}/${wKey}`);
    db.prepare("UPDATE boards SET updated_at = ? WHERE id = ?").run(nowIso(), bId);
    const board = hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(bId));
    return { deleted: true, boardId: bId, widgetId: wKey, board };
  });
}

export function pushWidgetData(boardId, widgetId, payload = {}, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  if (bId === USAGE_BOARD_ID) throw new Error("Cannot push data to built-in usage board");
  const wKey = safeId(widgetId, "widget");
  const wId = widgetInternalId(bId, wKey);
  return withDb(settings, (db, s) => {
    const ts = String(payload.ts || nowIso());
    const existedBoard = Boolean(db.prepare("SELECT id FROM boards WHERE id = ?").get(bId));
    ensureBoardRow(db, s, bId, payload.boardName || bId);
    let existing = db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId);
    const type = VALID_WIDGET_TYPES.has(payload.type)
      ? payload.type
      : existing?.type || (Array.isArray(payload.rows) ? "table" : Array.isArray(payload.items) ? "status" : payload.seriesName || Array.isArray(payload.series) ? "timeseries" : payload.content !== undefined ? "markdown" : "metric");
    const title = String(payload.title ?? existing?.title ?? wKey).trim() || wKey;
    const span =
      payload.span !== undefined
        ? Math.min(3, Math.max(1, toInt(payload.span, 1, 1, 3)))
        : Number(existing?.span || (type === "timeseries" || type === "table" || type === "kanban" ? 2 : 1));
    const config = parseJson(existing?.config_json, {});
    const data = parseJson(existing?.data_json, {});
    const sortOrder = existing
      ? Number(existing.sort_order) || 0
      : Number(db.prepare("SELECT COUNT(*) AS cnt FROM widgets WHERE board_id = ?").get(bId)?.cnt || 0);
    const cronJobId = String(existing?.cron_job_id || "");

    if (payload.source) data.lastSource = String(payload.source);
    data.lastUpdatedAt = ts;

    if (!existing) {
      db.prepare(
        `INSERT INTO widgets (id, board_id, widget_key, type, title, span, sort_order, config_json, data_json, cron_job_id, created_at, updated_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      ).run(wId, bId, wKey, type, title, span, sortOrder, JSON.stringify(config), JSON.stringify(data), cronJobId, ts, ts);
      existing = db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId);
    }

    if (type === "metric") {
      if (payload.value !== undefined) data.value = payload.value;
      if (payload.unit !== undefined) {
        data.unit = String(payload.unit);
        config.unit = String(payload.unit);
      }
      if (payload.delta !== undefined) data.delta = String(payload.delta);
      if (payload.status !== undefined) data.status = normalizeStatus(payload.status);
      if (payload.subtitle !== undefined) data.subtitle = String(payload.subtitle);
      const numVal = Number(payload.value);
      if (Number.isFinite(numVal) && payload.value !== "" && payload.value !== null && payload.value !== undefined) {
        if (payload.mode === "replace") {
          db.prepare("DELETE FROM widget_points WHERE widget_id = ? AND series_name = 'value'").run(wId);
        }
        db.prepare("INSERT INTO widget_points (widget_id, series_name, ts, value, meta_json) VALUES (?, 'value', ?, ?, '{}')").run(
          wId,
          ts,
          numVal,
        );
        pruneSeriesPoints(db, wId, "value", s.maxHistoryPoints);
      }
    } else if (type === "timeseries") {
      if (payload.chartType === "bar" || payload.chartType === "line") {
        config.chartType = payload.chartType;
        data.chartType = payload.chartType;
      }
      if (payload.unit !== undefined) {
        config.unit = String(payload.unit);
        data.unit = String(payload.unit);
      }
      if (payload.mode === "replace" && Array.isArray(payload.series)) {
        db.prepare("DELETE FROM widget_points WHERE widget_id = ?").run(wId);
      }
      if (Array.isArray(payload.series)) {
        for (const ser of payload.series) {
          const sName = String(ser?.name || "value").trim() || "value";
          if (payload.mode === "replace") {
            db.prepare("DELETE FROM widget_points WHERE widget_id = ? AND series_name = ?").run(wId, sName);
          }
          for (const pt of Array.isArray(ser?.points) ? ser.points : []) {
            const v = Number(pt?.value);
            if (!Number.isFinite(v)) continue;
            db.prepare("INSERT INTO widget_points (widget_id, series_name, ts, value, meta_json) VALUES (?, ?, ?, ?, '{}')").run(
              wId,
              sName,
              String(pt?.ts || pt?.x || ts),
              v,
            );
          }
          pruneSeriesPoints(db, wId, sName, s.maxHistoryPoints);
        }
      } else if (payload.value !== undefined) {
        const sName = String(payload.seriesName || "value").trim() || "value";
        const v = Number(payload.value);
        if (Number.isFinite(v)) {
          db.prepare("INSERT INTO widget_points (widget_id, series_name, ts, value, meta_json) VALUES (?, ?, ?, ?, '{}')").run(
            wId,
            sName,
            ts,
            v,
          );
          pruneSeriesPoints(db, wId, sName, s.maxHistoryPoints);
        }
      }
    } else if (type === "table") {
      if (Array.isArray(payload.columns)) data.columns = payload.columns.map(String);
      if (Array.isArray(payload.rows)) {
        data.rows =
          payload.mode === "append" && Array.isArray(data.rows)
            ? [...data.rows, ...payload.rows].slice(-MAX_TABLE_ROWS)
            : payload.rows.slice(0, MAX_TABLE_ROWS);
      }
    } else if (type === "status") {
      if (Array.isArray(payload.items)) {
        data.items = payload.items.map((item, idx) => ({
          id: safeId(item?.id || item?.name, `item-${idx + 1}`),
          name: String(item?.name || item?.id || `Item ${idx + 1}`),
          status: normalizeStatus(item?.status),
          detail: String(item?.detail || ""),
          updatedAt: String(item?.updatedAt || ts),
        }));
      }
    } else if (type === "markdown") {
      if (payload.content !== undefined) {
        data.content =
          payload.mode === "append" && data.content
            ? `${data.content}\n\n${String(payload.content)}`
            : String(payload.content);
      }
    } else if (type === "kanban") {
      if (Array.isArray(payload.columns)) {
        config.columns = normalizeKanbanColumns(payload.columns);
      } else if (!Array.isArray(config.columns)) {
        config.columns = [...DEFAULT_KANBAN_COLUMNS];
      }
    }

    db.prepare(
      `UPDATE widgets SET type = ?, title = ?, span = ?, config_json = ?, data_json = ?, updated_at = ? WHERE id = ?`,
    ).run(type, title, span, JSON.stringify(config), JSON.stringify(data), ts, wId);
    db.prepare("UPDATE boards SET updated_at = ? WHERE id = ?").run(ts, bId);

    const widget = hydrateWidget(db, db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId));
    const board = hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(bId));
    if (!existedBoard) {
      try {
        writeBoardMarkdownPage(s, board, board.widgets.map((w) => w.id));
      } catch {
        // Non-fatal
      }
    }
    return { widget, board };
  });
}

function ensureKanbanWidget(db, s, boardId, widgetId) {
  const bId = safeId(boardId, "board");
  const wKey = safeId(widgetId, "kanban");
  const wId = widgetInternalId(bId, wKey);
  ensureBoardRow(db, s, bId);
  let row = db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId);
  if (!row) {
    const ts = nowIso();
    const sortOrder = Number(
      db.prepare("SELECT COUNT(*) AS cnt FROM widgets WHERE board_id = ?").get(bId)?.cnt || 0,
    );
    db.prepare(
      `INSERT INTO widgets (id, board_id, widget_key, type, title, span, sort_order, config_json, data_json, cron_job_id, created_at, updated_at)
       VALUES (?, ?, ?, 'kanban', ?, 2, ?, ?, '{}', '', ?, ?)`,
    ).run(wId, bId, wKey, wKey, sortOrder, JSON.stringify({ columns: DEFAULT_KANBAN_COLUMNS }), ts, ts);
    row = db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId);
  }
  if (row.type !== "kanban") throw new Error(`Widget ${bId}/${wKey} is not a kanban widget`);
  return row;
}

export function upsertCard(boardId, widgetId, cardInput = {}, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  const wKey = safeId(widgetId, "kanban");
  return withDb(settings, (db, s) => {
    const wRow = ensureKanbanWidget(db, s, bId, wKey);
    const config = parseJson(wRow.config_json, {});
    const cols = normalizeKanbanColumns(config.columns);
    const validCols = new Set(cols.map((c) => c.id));
    const cShort = safeId(cardInput.id || cardInput.title, "card");
    const cId = `${wRow.id}::${cShort}`;
    const existing = db.prepare("SELECT * FROM kanban_cards WHERE id = ?").get(cId);
    const ts = nowIso();
    const colId = validCols.has(cardInput.columnId)
      ? cardInput.columnId
      : existing?.column_id || cols[0].id;
    const title = String(cardInput.title ?? existing?.title ?? "Untitled").trim() || "Untitled";
    const description = String(cardInput.description ?? existing?.description ?? "");
    const priority = normalizePriority(cardInput.priority ?? existing?.priority);
    const tags =
      cardInput.tags !== undefined
        ? normalizeStringList(cardInput.tags)
        : parseJson(existing?.tags_json, []);
    const threadId = String(cardInput.threadId ?? existing?.thread_id ?? "");
    const position = existing
      ? Number(existing.position) || 0
      : Number(
          db
            .prepare("SELECT COUNT(*) AS cnt FROM kanban_cards WHERE widget_id = ? AND column_id = ?")
            .get(wRow.id, colId)?.cnt || 0,
        );

    if (existing) {
      db.prepare(
        `UPDATE kanban_cards SET column_id = ?, title = ?, description = ?, priority = ?, tags_json = ?, thread_id = ?, updated_at = ? WHERE id = ?`,
      ).run(colId, title, description, priority, JSON.stringify(tags), threadId, ts, cId);
    } else {
      db.prepare(
        `INSERT INTO kanban_cards (id, widget_id, column_id, position, title, description, priority, tags_json, thread_id, created_at, updated_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      ).run(cId, wRow.id, colId, position, title, description, priority, JSON.stringify(tags), threadId, ts, ts);
    }
    db.prepare("UPDATE widgets SET updated_at = ? WHERE id = ?").run(ts, wRow.id);
    db.prepare("UPDATE boards SET updated_at = ? WHERE id = ?").run(ts, bId);
    const widget = hydrateWidget(db, db.prepare("SELECT * FROM widgets WHERE id = ?").get(wRow.id));
    const board = hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(bId));
    const card = widget.data.cards.find((c) => c.id === cShort) || null;
    return { card, widget, board };
  });
}

export function moveCard(boardId, widgetId, cardId, targetColumnId, targetIndex, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  const wKey = safeId(widgetId, "kanban");
  const cShort = safeId(cardId, "card");
  return withDb(settings, (db) => {
    const wId = widgetInternalId(bId, wKey);
    const wRow = db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId);
    if (!wRow || wRow.type !== "kanban") throw new Error(`Kanban widget not found: ${bId}/${wKey}`);
    const config = parseJson(wRow.config_json, {});
    const cols = normalizeKanbanColumns(config.columns);
    if (!cols.some((c) => c.id === targetColumnId)) {
      throw new Error(`Invalid target column: ${targetColumnId}`);
    }
    const cId = `${wId}::${cShort}`;
    const existing = db.prepare("SELECT * FROM kanban_cards WHERE id = ?").get(cId);
    if (!existing) throw new Error(`Card not found: ${cShort}`);
    const ts = nowIso();
    const siblings = db
      .prepare("SELECT id FROM kanban_cards WHERE widget_id = ? AND column_id = ? AND id != ? ORDER BY position ASC")
      .all(wId, targetColumnId, cId)
      .map((r) => r.id);
    const idx =
      Number.isInteger(targetIndex) && targetIndex >= 0 && targetIndex <= siblings.length
        ? targetIndex
        : siblings.length;
    siblings.splice(idx, 0, cId);
    db.prepare("UPDATE kanban_cards SET column_id = ?, updated_at = ? WHERE id = ?").run(targetColumnId, ts, cId);
    const updatePos = db.prepare("UPDATE kanban_cards SET position = ? WHERE id = ?");
    siblings.forEach((id, pos) => updatePos.run(pos, id));
    db.prepare("UPDATE widgets SET updated_at = ? WHERE id = ?").run(ts, wId);
    db.prepare("UPDATE boards SET updated_at = ? WHERE id = ?").run(ts, bId);
    const widget = hydrateWidget(db, db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId));
    const board = hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(bId));
    const card = widget.data.cards.find((c) => c.id === cShort) || null;
    return { card, widget, board };
  });
}

export function deleteCard(boardId, widgetId, cardId, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  const wKey = safeId(widgetId, "kanban");
  const cShort = safeId(cardId, "card");
  return withDb(settings, (db) => {
    const wId = widgetInternalId(bId, wKey);
    const cId = `${wId}::${cShort}`;
    const res = db.prepare("DELETE FROM kanban_cards WHERE id = ?").run(cId);
    if (res.changes === 0) throw new Error(`Card not found: ${cShort}`);
    const ts = nowIso();
    db.prepare("UPDATE widgets SET updated_at = ? WHERE id = ?").run(ts, wId);
    db.prepare("UPDATE boards SET updated_at = ? WHERE id = ?").run(ts, bId);
    const widget = hydrateWidget(db, db.prepare("SELECT * FROM widgets WHERE id = ?").get(wId));
    const board = hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(bId));
    return { deleted: true, cardId: cShort, widget, board };
  });
}

export function saveAsset({ bytes, base64, mimeType, filename = "" } = {}, settings = getSettings()) {
  const safeName = path.basename(String(filename || "")).slice(0, 160);
  const cleanMime = inferMimeType(safeName, mimeType);
  const buf = Buffer.isBuffer(bytes)
    ? bytes
    : bytes instanceof Uint8Array
      ? Buffer.from(bytes)
      : typeof base64 === "string"
        ? Buffer.from(base64.replace(/\s+/g, ""), "base64")
        : null;
  if (!buf || buf.length === 0) throw new Error("Empty file data");
  if (buf.length > MAX_ASSET_BYTES) {
    throw new Error(`File exceeds ${MAX_ASSET_BYTES} byte limit`);
  }
  const sha = crypto.createHash("sha256").update(buf).digest("hex");
  const isImg = isImageMime(cleanMime);
  return withDb(settings, (db) => {
    const existing = db.prepare("SELECT id, mime_type, filename, size_bytes FROM assets WHERE sha256 = ?").get(sha);
    if (existing) {
      return {
        id: existing.id,
        url: `t3-asset://${existing.id}`,
        mimeType: existing.mime_type,
        filename: existing.filename,
        sizeBytes: Number(existing.size_bytes),
        kind: isImageMime(existing.mime_type) ? "image" : "file",
        deduplicated: true,
      };
    }
    const id = `${isImg ? "img" : "file"}-${sha.slice(0, 16)}`;
    db.prepare(
      "INSERT INTO assets (id, sha256, mime_type, filename, size_bytes, data, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
    ).run(id, sha, cleanMime, safeName, buf.length, buf, nowIso());
    return {
      id,
      url: `t3-asset://${id}`,
      mimeType: cleanMime,
      filename: safeName,
      sizeBytes: buf.length,
      kind: isImg ? "image" : "file",
      deduplicated: false,
    };
  });
}

export function readAssetMeta(rawId, settings = getSettings()) {
  const id = String(rawId || "").replace(/^t3-asset:\/\//, "").trim();
  if (!/^[a-zA-Z0-9_-]{4,80}$/.test(id)) throw new Error("Invalid asset id");
  return withDb(settings, (db) => {
    const row = db
      .prepare("SELECT id, mime_type, filename, size_bytes, created_at FROM assets WHERE id = ?")
      .get(id);
    if (!row) throw new Error(`Asset not found: ${id}`);
    return {
      id: row.id,
      url: `t3-asset://${row.id}`,
      mimeType: row.mime_type,
      filename: row.filename,
      sizeBytes: Number(row.size_bytes),
      kind: isImageMime(row.mime_type) ? "image" : "file",
      createdAt: row.created_at,
    };
  });
}

export function listAssets(settings = getSettings()) {
  return withDb(settings, (db) => {
    const rows = db
      .prepare("SELECT id, mime_type, filename, size_bytes, created_at FROM assets ORDER BY created_at DESC LIMIT 200")
      .all();
    return rows.map((row) => ({
      id: row.id,
      url: `t3-asset://${row.id}`,
      mimeType: row.mime_type,
      filename: row.filename,
      sizeBytes: Number(row.size_bytes),
      kind: isImageMime(row.mime_type) ? "image" : "file",
      createdAt: row.created_at,
    }));
  });
}

export function readAsset(rawId, settings = getSettings()) {
  const id = String(rawId || "").replace(/^t3-asset:\/\//, "").trim();
  if (!/^[a-zA-Z0-9_-]{4,80}$/.test(id)) throw new Error("Invalid asset id");
  return withDb(settings, (db) => {
    const row = db
      .prepare("SELECT id, mime_type, filename, size_bytes, data, created_at FROM assets WHERE id = ?")
      .get(id);
    if (!row) throw new Error(`Asset not found: ${id}`);
    const buf = Buffer.from(row.data);
    return {
      id: row.id,
      url: `t3-asset://${row.id}`,
      mimeType: row.mime_type,
      filename: row.filename,
      sizeBytes: Number(row.size_bytes),
      kind: isImageMime(row.mime_type) ? "image" : "file",
      createdAt: row.created_at,
      base64: buf.toString("base64"),
      dataUrl: `data:${row.mime_type};base64,${buf.toString("base64")}`,
    };
  });
}

export function bindCronJob(boardId, { widgetId = "", jobId = "", unbind = false } = {}, settings = getSettings()) {
  const bId = safeId(boardId, "board");
  const cleanJobId = String(jobId || "").trim();
  return withDb(settings, (db) => {
    const row = db.prepare("SELECT * FROM boards WHERE id = ?").get(bId);
    if (!row) throw new Error(`Board not found: ${bId}`);
    const ts = nowIso();
    const list = new Set(parseJson(row.cron_job_ids_json, []));
    if (widgetId) {
      const wKey = safeId(widgetId, "widget");
      const wId = widgetInternalId(bId, wKey);
      const nextJob = unbind ? "" : cleanJobId;
      db.prepare("UPDATE widgets SET cron_job_id = ?, updated_at = ? WHERE id = ?").run(nextJob, ts, wId);
    }
    if (cleanJobId) {
      if (unbind) list.delete(cleanJobId);
      else list.add(cleanJobId);
    }
    db.prepare("UPDATE boards SET cron_job_ids_json = ?, updated_at = ? WHERE id = ?").run(
      JSON.stringify([...list]),
      ts,
      bId,
    );
    return hydrateBoard(db, db.prepare("SELECT * FROM boards WHERE id = ?").get(bId));
  });
}

export function hasHostBridge() {
  const token = process.env.T3LITE_HOST_TOKEN || process.env.T3LITE_PLUGIN_TOKEN_WIKI;
  return Boolean(token && (process.env.T3LITE_INTERNAL_SOCKET || process.env.T3LITE_HOST_ENDPOINT));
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
          "X-T3Lite-Plugin-Id": "wiki",
        },
        timeout: 10_000,
      },
      (res) => {
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          let data = {};
          try {
            data = text ? JSON.parse(text) : {};
          } catch {
            data = { raw: text };
          }
          if ((res.statusCode || 500) >= 400) {
            reject(new Error(data.error || `Host API ${method} failed (${res.statusCode})`));
            return;
          }
          resolve(data);
        });
      },
    );
    req.on("timeout", () => req.destroy(new Error(`Host API ${method} timed out`)));
    req.on("error", reject);
    req.write(payload);
    req.end();
  });
}

export async function callHost(method, params = {}) {
  const endpoint = process.env.T3LITE_HOST_ENDPOINT;
  const socketPath = process.env.T3LITE_INTERNAL_SOCKET;
  const token = process.env.T3LITE_HOST_TOKEN || process.env.T3LITE_PLUGIN_TOKEN_WIKI;
  if (!token || (!socketPath && !endpoint)) throw new Error("T3Lite host bridge is unavailable");
  if (socketPath && fs.existsSync(socketPath)) {
    try {
      return await callHostOverUnixSocket(socketPath, token, method, params);
    } catch (err) {
      if (!endpoint) throw err;
    }
  }
  const resp = await fetch(endpoint, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${token}`,
      "X-T3Lite-Plugin-Id": "wiki",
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
  if (!resp.ok) throw new Error(data.error || `Host API ${method} failed (${resp.status})`);
  return data;
}

function parseDashboardRef(raw) {
  const trimmed = String(raw ?? "").trim();
  if (!trimmed) return { active: false, pageRef: "", space: "global", path: "" };
  const idx = trimmed.indexOf(":");
  if (idx > 0 && !trimmed.slice(0, idx).includes("/")) {
    const space = trimmed.slice(0, idx).trim() || "global";
    const relPath = trimmed.slice(idx + 1).trim().replace(/^\/+/, "");
    if (!relPath) return { active: false, pageRef: "", space, path: "" };
    return { active: true, pageRef: `${space}:${relPath}`, space, path: relPath };
  }
  const relPath = trimmed.replace(/^\/+/, "");
  return { active: true, pageRef: `global:${relPath}`, space: "global", path: relPath };
}

export function getDashboard(settings = getSettings()) {
  const rowValue = withDb(settings, (db) => {
    const row = db.prepare("SELECT value FROM workspace_meta WHERE key = 'dashboard_page'").get();
    return row ? String(row.value) : null;
  });
  let raw = rowValue;
  if (raw === null) {
    const cfgVal = loadPluginContext().config?.dashboardPage;
    raw = typeof cfgVal === "string" ? cfgVal : "";
  }
  return parseDashboardRef(raw);
}

export function setDashboard(pageRefRaw, settings = getSettings()) {
  const parsed = parseDashboardRef(pageRefRaw);
  withDb(settings, (db) => {
    db.prepare(
      `INSERT INTO workspace_meta(key, value, updated_at) VALUES('dashboard_page', ?, ?)
       ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
    ).run(parsed.pageRef, nowIso());
  });
  return parsed;
}

const ACTIVE_SESSION_STATUSES = new Set(["running", "starting", "preparing", "queued", "waiting"]);

export async function getOverviewSessions(params = {}, _settings = getSettings()) {
  if (!hasHostBridge()) {
    return { available: false, reason: "host bridge unavailable", sessions: [], projects: [], counts: { running: 0, waiting: 0, total: 0 } };
  }
  try {
    const limit = Math.max(10, Math.min(200, Number(params.limit) || 60));
    const [threadsRes, projRes] = await Promise.all([
      callHost("core.threads.list", { limit }),
      callHost("core.workspace.listProjects", {}),
    ]);
    const projects = Array.isArray(projRes?.projects) ? projRes.projects : [];
    const projTitle = new Map(projects.map((p) => [p.id, p.title || ""]));
    const rawThreads = Array.isArray(threadsRes?.threads) ? threadsRes.threads : [];
    let running = 0;
    let waiting = 0;
    const sessions = rawThreads.map((t) => {
      const status = String(t.status || "idle");
      const hasPending = Boolean(t.hasPendingApproval);
      const isWorking = ACTIVE_SESSION_STATUSES.has(status) || hasPending;
      if (status === "waiting" || hasPending) waiting += 1;
      else if (isWorking) running += 1;
      return {
        id: t.id,
        projectId: t.projectId || "",
        projectTitle: projTitle.get(t.projectId) || "",
        title: t.title || "Untitled",
        status,
        hasPendingApproval: hasPending,
        activeRunId: t.activeRunId || null,
        model: t.model || "",
        branch: t.branch || "",
        updatedAt: t.updatedAt || null,
        isWorking,
      };
    });
    sessions.sort((a, b) => {
      if (a.isWorking !== b.isWorking) return a.isWorking ? -1 : 1;
      const ta = a.updatedAt ? Date.parse(a.updatedAt) : 0;
      const tb = b.updatedAt ? Date.parse(b.updatedAt) : 0;
      return tb - ta;
    });
    return {
      available: true,
      sessions,
      projects,
      counts: { running, waiting, total: sessions.length },
    };
  } catch (err) {
    return {
      available: false,
      reason: err instanceof Error ? err.message : String(err),
      sessions: [],
      projects: [],
      counts: { running: 0, waiting: 0, total: 0 },
    };
  }
}

export async function getOverviewGitHub(params = {}) {
  if (!hasHostBridge()) {
    return { available: false, reason: "host bridge unavailable", repos: [], items: [] };
  }
  const kind = String(params.kind || "prs").trim().toLowerCase();
  const limit = Math.max(1, Math.min(50, Number(params.limit) || 20));
  const requestedRepo = String(params.repo || "").trim();
  const callGh = (method, p = {}) => callHost("core.plugins.call", { pluginId: "github", method, params: p });
  try {
    const repoRes = await callGh("github.repos", { includeRemote: false, refresh: Boolean(params.refresh) });
    const repoEntries = Array.isArray(repoRes?.repos) ? repoRes.repos : [];
    const repoNames = repoEntries.map((r) => r.repo).filter(Boolean);

    if (kind === "notifications") {
      const notifRes = await callGh("github.notifications.list", {
        repo: requestedRepo && requestedRepo !== "all" ? requestedRepo : "",
        all: Boolean(params.showAll),
        limit,
        refresh: Boolean(params.refresh),
      });
      return {
        available: true,
        repos: repoNames,
        items: Array.isArray(notifRes?.items) ? notifRes.items : [],
      };
    }

    const targets =
      requestedRepo && requestedRepo !== "all" ? [requestedRepo] : repoNames.slice(0, 4);
    if (targets.length === 0) {
      return { available: true, repos: [], items: [] };
    }
    const method = kind === "issues" ? "github.issue.list" : "github.pr.list";
    const state = String(params.state || "open").trim().toLowerCase();
    const results = await Promise.allSettled(
      targets.map((repo) => callGh(method, { repo, state, limit, refresh: Boolean(params.refresh) })),
    );
    const items = [];
    results.forEach((res, idx) => {
      if (res.status !== "fulfilled") return;
      const repo = targets[idx];
      const list = Array.isArray(res.value?.items) ? res.value.items : [];
      for (const item of list) {
        items.push({ ...item, repo });
      }
    });
    items.sort((a, b) => {
      const ta = a.updatedAt ? Date.parse(a.updatedAt) : 0;
      const tb = b.updatedAt ? Date.parse(b.updatedAt) : 0;
      return tb - ta;
    });
    return {
      available: true,
      repos: repoNames,
      items: items.slice(0, limit),
    };
  } catch (err) {
    return {
      available: false,
      reason: err instanceof Error ? err.message : String(err),
      repos: [],
      items: [],
    };
  }
}

export async function markOverviewGitHubNotificationRead(params = {}) {
  return callHost("core.plugins.call", {
    pluginId: "github",
    method: "github.notifications.markRead",
    params: {
      threadId: params.threadId || "",
      repo: params.repo || "",
      all: Boolean(params.all),
    },
  });
}

export async function callCronPlugin(method, params = {}) {
  return callHost("core.plugins.call", { pluginId: "cron", method, params });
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
    return { available: false, jobs: [], reason: err instanceof Error ? err.message : String(err) };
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
      let lastRun = null;
      try {
        const res = await callCronPlugin("cron.runs", { jobId: id, limit: 1 });
        lastRun = Array.isArray(res?.runs) ? res.runs[0] || null : null;
      } catch {
        lastRun = null;
      }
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
    dbPath: settings.dbPath,
    wikiRoot: settings.wikiRoot,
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
