#!/usr/bin/env node
import fs from "node:fs";
import path from "node:path";
import {
  appendPage,
  deletePage,
  listPages,
  readPage,
  renamePage,
  searchPages,
  writePage,
} from "./wiki-core.mjs";
import {
  deleteBoard,
  deleteCard,
  deleteWidget,
  getBoard,
  getDashboard,
  getSettings,
  getWidget,
  inferMimeType,
  listAssets,
  listBoards,
  loadPluginContext,
  moveCard,
  pushWidgetData,
  readAsset,
  saveAsset,
  setDashboard,
  upsertBoard,
  upsertCard,
  upsertWidget,
} from "./workspace-db.mjs";
import { getLimits, getOverview, getUsageSettings, refreshRates, setOverride } from "./usage-core.mjs";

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

function readStdinText() {
  try {
    return fs.readFileSync(0, "utf8");
  } catch {
    return "";
  }
}

function coerceValue(raw, preferNumber) {
  if (raw === undefined || raw === true) return undefined;
  const s = String(raw).trim();
  if (!preferNumber) return s;
  if (s !== "" && Number.isFinite(Number(s))) return Number(s);
  return s;
}

function out(obj) {
  process.stdout.write(JSON.stringify(obj, null, 2) + "\n");
}

function usage() {
  return [
    "Usage (Workspace CLI — SQLite widgets, Markdown pages, assets, usage):",
    "  cli.mjs list [--db <sqlite>] [--data-dir <legacyDir>]",
    "  cli.mjs get <boardId> [--db <sqlite>]",
    "  cli.mjs board-upsert --json '<json>' | --stdin",
    "  cli.mjs board-delete <boardId>",
    "  cli.mjs widget-get <boardId> <widgetId>",
    "  cli.mjs widget-upsert <boardId> --json '<json>'",
    "  cli.mjs widget-delete <boardId> <widgetId>",
    "  cli.mjs push <boardId> <widgetId> [--type <t>] [--title <t>] [--value <v>] [--unit <u>] [--delta <d>] [--status ok|warn|error|info] [--subtitle <s>] [--series <name>] [--mode replace|append] [--append-point] [--source <label>] [--json '<json>'] [--stdin]",
    "  cli.mjs card-upsert <boardId> <widgetId> --title <t> [--id <id>] [--column <col>] [--priority low|medium|high|urgent] [--tags a,b] [--description <d>] [--thread-id <tid>]",
    "  cli.mjs card-move <boardId> <widgetId> <cardId> <columnId>",
    "  cli.mjs card-delete <boardId> <widgetId> <cardId>",
    "  cli.mjs page list [--space <space>]",
    "  cli.mjs page search <query> [--space <space>]",
    "  cli.mjs page read <path> [--space <space>]",
    "  cli.mjs page write <path> [--space <space>] [--title <t>] [--tags a,b] [--content <md> | --stdin]",
    "  cli.mjs page append <path> [--space <space>] [--content <md> | --stdin]",
    "  cli.mjs page delete <path> [--space <space>]",
    "  cli.mjs page rename <from> <to> [--space <space>]",
    "  cli.mjs asset add <filePath> [--mime <mime>]",
    "  cli.mjs asset list",
    "  cli.mjs asset export <idOrUrl> <destPath>",
    "  cli.mjs dashboard get",
    "  cli.mjs dashboard set <path> [--space global]",
    "  cli.mjs dashboard clear",
    "  cli.mjs usage overview [--period 24h|7d|30d|90d] [--provider <id>]",
    "  cli.mjs usage limits",
    "  cli.mjs usage refresh-rates",
    "  cli.mjs usage set-override --json '<json>'",
  ].join("\n");
}

async function main() {
  const { positionals, flags } = parseArgs(process.argv.slice(2));
  const cmd = positionals[0];
  if (!cmd || cmd === "help" || flags.help) {
    process.stdout.write(usage() + "\n");
    return;
  }

  const settings = getSettings(loadPluginContext(), {
    dbPath: typeof flags.db === "string" ? flags.db : "",
    dataDir: typeof flags["data-dir"] === "string" ? flags["data-dir"] : "",
    wikiRoot: typeof flags["wiki-root"] === "string" ? flags["wiki-root"] : "",
  });

  if (cmd === "page") {
    const sub = positionals[1];
    const space = typeof flags.space === "string" ? flags.space : "global";
    const env = { ...process.env };
    if (typeof flags["wiki-root"] === "string" && flags["wiki-root"]) {
      env.T3LITE_WIKI_ROOT = flags["wiki-root"];
    }
    switch (sub) {
      case "list":
        out(listPages({ space }, env));
        return;
      case "search":
        out(searchPages({ query: positionals[2] || String(flags.query || ""), space }, env));
        return;
      case "read":
        out(readPage({ path: positionals[2] || "", space }, env));
        return;
      case "write": {
        const content =
          typeof flags.content === "string" ? flags.content : flags.stdin || !process.stdin.isTTY ? readStdinText() : "";
        const tags =
          typeof flags.tags === "string"
            ? flags.tags
                .split(",")
                .map((s) => s.trim())
                .filter(Boolean)
            : undefined;
        out(
          writePage(
            {
              path: positionals[2] || "",
              space,
              title: typeof flags.title === "string" ? flags.title : undefined,
              tags,
              content,
            },
            env,
          ),
        );
        return;
      }
      case "append": {
        const content =
          typeof flags.content === "string" ? flags.content : flags.stdin || !process.stdin.isTTY ? readStdinText() : "";
        out(appendPage({ path: positionals[2] || "", space, content }, env));
        return;
      }
      case "delete":
        out(deletePage({ path: positionals[2] || "", space }, env));
        return;
      case "rename":
        out(renamePage({ from: positionals[2] || "", to: positionals[3] || "", space }, env));
        return;
      default:
        throw new Error(`Unknown page subcommand: ${sub}`);
    }
  }

  if (cmd === "asset") {
    const sub = positionals[1];
    if (sub === "add") {
      const filePath = positionals[2];
      if (!filePath) throw new Error("file path is required");
      const filename = path.basename(filePath);
      const mimeType = inferMimeType(filename, typeof flags.mime === "string" ? flags.mime : "");
      const bytes = fs.readFileSync(filePath);
      const asset = saveAsset({ bytes, mimeType, filename }, settings);
      const markdown =
        asset.kind === "image" ? `![${asset.filename || filename}](${asset.url})` : `[${asset.filename || filename}](${asset.url})`;
      out({ asset, markdown });
      return;
    }
    if (sub === "list") {
      out({ assets: listAssets(settings) });
      return;
    }
    if (sub === "export") {
      const idOrUrl = positionals[2];
      const destPath = positionals[3];
      if (!idOrUrl || !destPath) throw new Error("asset export requires <idOrUrl> <destPath>");
      const asset = readAsset(idOrUrl, settings);
      const resolvedDest = path.resolve(destPath);
      fs.mkdirSync(path.dirname(resolvedDest), { recursive: true });
      const buf = Buffer.from(asset.base64, "base64");
      fs.writeFileSync(resolvedDest, buf);
      out({
        ok: true,
        id: asset.id,
        path: resolvedDest,
        sizeBytes: buf.length,
        mimeType: asset.mimeType,
      });
      return;
    }
    throw new Error(`Unknown asset subcommand: ${sub}`);
  }

  if (cmd === "dashboard") {
    const sub = positionals[1] || "get";
    if (sub === "get") {
      out(getDashboard(settings));
      return;
    }
    if (sub === "clear" || sub === "unset") {
      out(setDashboard("", settings));
      return;
    }
    if (sub === "set") {
      const target = positionals[2] || String(flags.path || "");
      const space = typeof flags.space === "string" && flags.space.trim() ? flags.space.trim() : "global";
      const pageRef = target.includes(":") ? target : target ? `${space}:${target}` : "";
      out(setDashboard(pageRef, settings));
      return;
    }
    throw new Error(`Unknown dashboard subcommand: ${sub}`);
  }

  if (cmd === "usage") {
    const sub = positionals[1];
    const uSettings = getUsageSettings();
    switch (sub) {
      case "overview":
        out(
          await getOverview(
            {
              period: typeof flags.period === "string" ? flags.period : undefined,
              provider: typeof flags.provider === "string" ? flags.provider : undefined,
            },
            uSettings,
          ),
        );
        return;
      case "limits":
        out(await getLimits({}));
        return;
      case "refresh-rates":
        out(await refreshRates());
        return;
      case "set-override": {
        const payload = typeof flags.json === "string" ? JSON.parse(flags.json) : JSON.parse(readStdinText() || "{}");
        out(setOverride(payload, uSettings));
        return;
      }
      default:
        throw new Error(`Unknown usage subcommand: ${sub}`);
    }
  }

  if (cmd === "list") {
    out({ boards: listBoards({}, settings) });
    return;
  }
  if (cmd === "get") {
    if (!positionals[1]) throw new Error("boardId is required");
    out({ board: getBoard(positionals[1], settings) });
    return;
  }
  if (cmd === "board-upsert") {
    const raw = typeof flags.json === "string" ? flags.json : readStdinText();
    out({ board: upsertBoard(JSON.parse(raw || "{}"), settings) });
    return;
  }
  if (cmd === "board-delete") {
    if (!positionals[1]) throw new Error("boardId is required");
    out(deleteBoard(positionals[1], settings));
    return;
  }
  if (cmd === "widget-get") {
    if (!positionals[1] || !positionals[2]) throw new Error("boardId and widgetId are required");
    out({ widget: getWidget(positionals[1], positionals[2], settings) });
    return;
  }
  if (cmd === "widget-upsert") {
    if (!positionals[1]) throw new Error("boardId is required");
    const raw = typeof flags.json === "string" ? flags.json : readStdinText();
    const res = upsertWidget(positionals[1], JSON.parse(raw || "{}"), settings);
    out({ widget: res.widget });
    return;
  }
  if (cmd === "widget-delete") {
    if (!positionals[1] || !positionals[2]) throw new Error("boardId and widgetId are required");
    out(deleteWidget(positionals[1], positionals[2], settings));
    return;
  }
  if (cmd === "push") {
    const boardId = positionals[1];
    const widgetId = positionals[2];
    if (!boardId || !widgetId) throw new Error("boardId and widgetId are required");
    let payload = {};
    if (typeof flags.json === "string") {
      payload = JSON.parse(flags.json);
    } else if (flags.stdin || (!process.stdin.isTTY && flags.value === undefined)) {
      const raw = readStdinText().trim();
      if (raw) payload = JSON.parse(raw);
    }
    if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
      throw new Error("Push payload must be a JSON object");
    }
    if (typeof flags.type === "string") payload.type = flags.type;
    if (typeof flags.title === "string") payload.title = flags.title;
    if (typeof flags.unit === "string") payload.unit = flags.unit;
    if (typeof flags.delta === "string") payload.delta = flags.delta;
    if (typeof flags.status === "string") payload.status = flags.status;
    if (typeof flags.subtitle === "string") payload.subtitle = flags.subtitle;
    if (typeof flags.series === "string") payload.seriesName = flags.series;
    if (typeof flags.mode === "string") payload.mode = flags.mode;
    if (flags["append-point"] === true) payload.appendPoint = true;
    payload.source = typeof flags.source === "string" ? flags.source : payload.source || "cli";
    if (flags.value !== undefined) {
      payload.value = coerceValue(flags.value, payload.type === "metric" || payload.type === "timeseries" || !payload.type);
    }
    const res = pushWidgetData(boardId, widgetId, payload, settings);
    out({ ok: true, boardId: res.board.id, widgetId: res.widget.id, updatedAt: res.widget.updatedAt });
    return;
  }
  if (cmd === "card-upsert") {
    const boardId = positionals[1];
    const widgetId = positionals[2];
    if (!boardId || !widgetId) throw new Error("boardId and widgetId are required");
    const card = {
      id: typeof flags.id === "string" ? flags.id : undefined,
      title: typeof flags.title === "string" ? flags.title : undefined,
      columnId: typeof flags.column === "string" ? flags.column : undefined,
      priority: typeof flags.priority === "string" ? flags.priority : undefined,
      description: typeof flags.description === "string" ? flags.description : undefined,
      threadId: typeof flags["thread-id"] === "string" ? flags["thread-id"] : undefined,
      tags:
        typeof flags.tags === "string"
          ? flags.tags
              .split(",")
              .map((s) => s.trim())
              .filter(Boolean)
          : undefined,
    };
    const res = upsertCard(boardId, widgetId, card, settings);
    out({ card: res.card });
    return;
  }
  if (cmd === "card-move") {
    const [_, boardId, widgetId, cardId, columnId] = positionals;
    if (!boardId || !widgetId || !cardId || !columnId) {
      throw new Error("card-move requires <boardId> <widgetId> <cardId> <columnId>");
    }
    const res = moveCard(boardId, widgetId, cardId, columnId, undefined, settings);
    out({ card: res.card });
    return;
  }
  if (cmd === "card-delete") {
    const [_, boardId, widgetId, cardId] = positionals;
    if (!boardId || !widgetId || !cardId) {
      throw new Error("card-delete requires <boardId> <widgetId> <cardId>");
    }
    out(deleteCard(boardId, widgetId, cardId, settings));
    return;
  }
  throw new Error(`Unknown command: ${cmd}\n${usage()}`);
}

main().catch((err) => {
  process.stderr.write((err instanceof Error ? err.message : String(err)) + "\n");
  process.exit(1);
});
