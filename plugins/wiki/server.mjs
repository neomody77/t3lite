import readline from "node:readline";
import {
  appendPage,
  deletePage,
  listSpaces,
  readPage,
  renamePage,
  searchPages,
  tree,
  writePage,
} from "./wiki-core.mjs";
import {
  bindCronJob,
  callCronPlugin,
  deleteBoard,
  deleteCard,
  deleteWidget,
  enrichBoardWithCron,
  getBoard,
  getDashboard,
  getHostMeta,
  getOverviewGitHub,
  getOverviewSessions,
  getSettings,
  getWidget,
  listAssets,
  listBoards,
  listCronJobsSafe,
  markOverviewGitHubNotificationRead,
  moveCard,
  pushWidgetData,
  readAsset,
  readAssetMeta,
  saveAsset,
  setDashboard,
  USAGE_BOARD_ID,
  upsertBoard,
  upsertCard,
  upsertWidget,
} from "./workspace-db.mjs";
import {
  deleteOverride,
  getLimits,
  getOverrides,
  getOverview,
  getUsageSettings,
  refreshRates,
  setOverride,
} from "./usage-core.mjs";

const HANDLERS = {
  // Markdown pages
  "wiki.spaces": () => ({ spaces: listSpaces() }),
  "wiki.tree": (params) => tree(params || {}),
  "wiki.read": (params) => readPage(params || {}),
  "wiki.write": (params) => writePage(params || {}),
  "wiki.append": (params) => appendPage(params || {}),
  "wiki.delete": (params) => deletePage(params || {}),
  "wiki.rename": (params) => renamePage(params || {}),
  "wiki.search": (params) => searchPages(params || {}),

  // SQLite-backed live widgets & boards (aliased as workspace.* and board.*)
  "workspace.meta": async () => getHostMeta(getSettings()),
  "board.meta": async () => getHostMeta(getSettings()),
  "workspace.boards": (params) => ({ boards: listBoards(params || {}, getSettings()) }),
  "board.list": (params) => ({ boards: listBoards(params || {}, getSettings()) }),
  "board.get": async (params) => {
    const settings = getSettings();
    const board = getBoard(params?.boardId, settings);
    if (board.id === USAGE_BOARD_ID) return { board };
    return { board: await enrichBoardWithCron(board) };
  },
  "workspace.widgetGet": (params) => {
    const widget = getWidget(params?.boardId, params?.widgetId, getSettings());
    return { widget };
  },
  "workspace.dashboard.get": () => getDashboard(getSettings()),
  "workspace.dashboard.set": (params) => setDashboard(params?.pageRef ?? params?.path ?? "", getSettings()),
  "workspace.overview.sessions": (params) => getOverviewSessions(params || {}, getSettings()),
  "workspace.overview.github": (params) => getOverviewGitHub(params || {}),
  "workspace.overview.githubMarkRead": (params) => markOverviewGitHubNotificationRead(params || {}),
  "board.upsert": async (params) => {
    const settings = getSettings();
    const board = upsertBoard(params?.board || params || {}, settings);
    return { board: await enrichBoardWithCron(board) };
  },
  "board.delete": (params) => deleteBoard(params?.boardId, getSettings()),
  "board.upsertWidget": async (params) => {
    const res = upsertWidget(params?.boardId, params?.widget || params || {}, getSettings());
    return { widget: res.widget, board: await enrichBoardWithCron(res.board) };
  },
  "board.deleteWidget": async (params) => {
    const res = deleteWidget(params?.boardId, params?.widgetId, getSettings());
    return { deleted: true, boardId: res.boardId, widgetId: res.widgetId, board: await enrichBoardWithCron(res.board) };
  },
  "board.pushData": async (params) => {
    const res = pushWidgetData(params?.boardId, params?.widgetId, params?.payload || params || {}, getSettings());
    return { ...res, board: await enrichBoardWithCron(res.board) };
  },
  "board.upsertCard": async (params) => {
    const res = upsertCard(params?.boardId, params?.widgetId, params?.card || params || {}, getSettings());
    return { card: res.card, widget: res.widget, board: await enrichBoardWithCron(res.board) };
  },
  "board.moveCard": async (params) => {
    const res = moveCard(
      params?.boardId,
      params?.widgetId,
      params?.cardId,
      params?.columnId || params?.targetColumnId,
      params?.targetIndex,
      getSettings(),
    );
    return { card: res.card, widget: res.widget, board: await enrichBoardWithCron(res.board) };
  },
  "board.deleteCard": async (params) => {
    const res = deleteCard(params?.boardId, params?.widgetId, params?.cardId, getSettings());
    return { deleted: true, cardId: res.cardId, widget: res.widget, board: await enrichBoardWithCron(res.board) };
  },

  // SQLite-backed image and general file assets (pasted/dropped/uploaded, <= 10 MB)
  "workspace.assetUpload": (params) => {
    const asset = saveAsset(
      { base64: params?.base64, mimeType: params?.mimeType, filename: params?.filename || "" },
      getSettings(),
    );
    return { asset };
  },
  "workspace.assetMeta": (params) => ({ asset: readAssetMeta(params?.id || params?.assetId, getSettings()) }),
  "workspace.assetList": () => ({ assets: listAssets(getSettings()) }),
  "workspace.assetRead": (params) => ({ asset: readAsset(params?.id || params?.assetId, getSettings()) }),

  // Crontab integration
  "board.cronList": async () => listCronJobsSafe(),
  "board.cronBind": async (params) => {
    const board = bindCronJob(
      params?.boardId,
      {
        widgetId: params?.widgetId || "",
        jobId: params?.jobId || "",
        unbind: Boolean(params?.unbind),
      },
      getSettings(),
    );
    return { board: await enrichBoardWithCron(board) };
  },
  "board.cronCreate": async (params) => {
    const settings = getSettings();
    const boardId = String(params?.boardId || "").trim();
    const widgetId = String(params?.widgetId || "").trim();
    const board = getBoard(boardId, settings);
    const kind = params?.kind === "agent" ? "agent" : "script";
    const schedule = String(params?.schedule || "@every 5m").trim();
    const name =
      String(params?.name || "").trim() ||
      `[Workspace] ${board.name}${widgetId ? ` / ${widgetId}` : ""}`;
    const jobPayload = {
      name,
      description: String(params?.description || `Updates workspace board "${board.name}" (${boardId})`),
      kind,
      schedule,
      timezone: String(params?.timezone || "").trim(),
      enabled: params?.enabled !== false,
      concurrency: "skip",
    };
    if (kind === "script") {
      jobPayload.script = {
        command:
          String(params?.command || params?.script?.command || "").trim() ||
          `node "${settings.cliPath}" push ${boardId} ${widgetId || "heartbeat"} --type status --json '{"items":[{"id":"collector","name":"Collector","status":"ok","detail":"Ran successfully"}]}' --source cron`,
        cwd: String(params?.cwd || params?.script?.cwd || "").trim() || undefined,
        timeoutSec: Number(params?.timeoutSec) || 60,
        env: { T3LITE_WORKSPACE_DB: settings.dbPath },
      };
    } else {
      jobPayload.agent = {
        prompt:
          String(params?.prompt || params?.agent?.prompt || "").trim() ||
          `Refresh Workspace widget "${boardId}/${widgetId}". Gather live structured data and push it via node "${settings.cliPath}" push ${boardId} ${widgetId} ...`,
        projectId: String(params?.projectId || params?.agent?.projectId || "").trim() || undefined,
        providerInstanceId:
          String(params?.providerInstanceId || params?.agent?.providerInstanceId || "").trim() || undefined,
        model: String(params?.model || params?.agent?.model || "").trim() || undefined,
        runtimeMode: String(params?.runtimeMode || "full-access"),
        threadMode: params?.threadMode === "reuse" ? "reuse" : "new",
        threadId: String(params?.threadId || "").trim() || undefined,
      };
    }
    const res = await callCronPlugin("cron.upsert", { job: jobPayload });
    const createdJob = res?.job;
    if (!createdJob?.id) throw new Error("Crontab plugin did not return a created job id");
    const updatedBoard = bindCronJob(boardId, { widgetId, jobId: createdJob.id }, settings);
    return { job: createdJob, board: await enrichBoardWithCron(updatedBoard) };
  },
  "board.cronRunNow": async (params) => {
    const jobId = String(params?.jobId || "").trim();
    if (!jobId) throw new Error("jobId is required");
    const res = await callCronPlugin("cron.runNow", { jobId });
    const boardId = String(params?.boardId || "").trim();
    const board = boardId ? await enrichBoardWithCron(getBoard(boardId, getSettings())) : null;
    return { run: res?.run || null, board };
  },

  // Usage analytics
  "usage.overview": (params) => getOverview(params || {}, getUsageSettings()),
  "usage.limits": (params) => getLimits(params || {}),
  "usage.refreshRates": () => refreshRates(),
  "usage.getOverrides": () => {
    const s = getUsageSettings();
    return { overrides: getOverrides(s), dataDir: s.dataDir };
  },
  "usage.setOverride": (params) => setOverride(params || {}, getUsageSettings()),
  "usage.deleteOverride": (params) => deleteOverride(params || {}, getUsageSettings()),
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
