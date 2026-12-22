#!/usr/bin/env node
import fs from "node:fs";
import {
  emitCliAudit,
  getBoard,
  getSettings,
  listBoards,
  loadPluginContext,
  moveCard,
  pushWidgetData,
  upsertCard,
} from "./board-core.mjs";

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
    return fs.readFileSync(0, "utf8").trim();
  } catch {
    return "";
  }
}

function usage() {
  return [
    "Usage:",
    "  cli.mjs list [--data-dir <dir>]",
    "  cli.mjs get <boardId> [--data-dir <dir>]",
    "  cli.mjs push <boardId> <widgetId> [--type <type>] [--title <t>] [--value <v>] [--unit <u>] [--delta <d>] [--status ok|warn|error|info] [--subtitle <s>] [--series <name>] [--mode replace|append] [--append-point] [--source <label>] [--json '<json>'] [--stdin] [--data-dir <dir>]",
    "  cli.mjs card-upsert <boardId> <widgetId> --title <t> [--id <id>] [--column <col>] [--priority low|medium|high|urgent] [--tags a,b] [--description <d>] [--thread-id <tid>] [--data-dir <dir>]",
    "  cli.mjs card-move <boardId> <widgetId> <cardId> <columnId> [--data-dir <dir>]",
  ].join("\n");
}

function coerceValue(raw, preferNumber) {
  if (raw === undefined || raw === true) return undefined;
  const s = String(raw).trim();
  if (!preferNumber) return s;
  if (s !== "" && Number.isFinite(Number(s))) return Number(s);
  return s;
}

async function main() {
  const { positionals, flags } = parseArgs(process.argv.slice(2));
  const cmd = positionals[0];
  if (!cmd || cmd === "help" || flags.help) {
    process.stdout.write(usage() + "\n");
    return;
  }

  const settings = getSettings(loadPluginContext(), {
    dataDir: typeof flags["data-dir"] === "string" ? flags["data-dir"] : "",
  });

  if (cmd === "list") {
    const boards = listBoards({}, settings);
    process.stdout.write(JSON.stringify({ boards }, null, 2) + "\n");
    return;
  }

  if (cmd === "get") {
    const boardId = positionals[1];
    if (!boardId) throw new Error("boardId is required");
    const board = getBoard(boardId, settings);
    process.stdout.write(JSON.stringify({ board }, null, 2) + "\n");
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
      const raw = readStdinText();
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
      const preferNum =
        payload.type === "metric" ||
        payload.type === "timeseries" ||
        payload.appendPoint === true ||
        !payload.type;
      payload.value = coerceValue(flags.value, preferNum);
    }

    const res = pushWidgetData(boardId, widgetId, payload, settings);
    await emitCliAudit("cli.push", "ok", {
      params: { boardId, widgetId, type: res.widget.type, source: payload.source },
      result: { updatedAt: res.updatedAt },
    });
    process.stdout.write(
      JSON.stringify({ ok: true, boardId: res.boardId, widgetId: res.widgetId, updatedAt: res.updatedAt }) + "\n",
    );
    return;
  }

  if (cmd === "card-upsert") {
    const boardId = positionals[1];
    const widgetId = positionals[2];
    if (!boardId || !widgetId) throw new Error("boardId and widgetId are required");
    const tags =
      typeof flags.tags === "string"
        ? flags.tags
            .split(",")
            .map((t) => t.trim())
            .filter(Boolean)
        : undefined;
    const card = {
      id: typeof flags.id === "string" ? flags.id : undefined,
      title: typeof flags.title === "string" ? flags.title : undefined,
      columnId: typeof flags.column === "string" ? flags.column : undefined,
      priority: typeof flags.priority === "string" ? flags.priority : undefined,
      description: typeof flags.description === "string" ? flags.description : undefined,
      threadId: typeof flags["thread-id"] === "string" ? flags["thread-id"] : undefined,
      tags,
    };
    const res = upsertCard(boardId, widgetId, card, settings);
    await emitCliAudit("cli.card-upsert", "ok", {
      params: { boardId, widgetId, cardId: res.card.id },
    });
    process.stdout.write(
      JSON.stringify({ ok: true, boardId, widgetId, cardId: res.card.id, updatedAt: res.card.updatedAt }) + "\n",
    );
    return;
  }

  if (cmd === "card-move") {
    const [, boardId, widgetId, cardId, columnId] = positionals;
    if (!boardId || !widgetId || !cardId || !columnId) {
      throw new Error("boardId, widgetId, cardId, and columnId are required");
    }
    const res = moveCard(boardId, widgetId, cardId, columnId, undefined, settings);
    await emitCliAudit("cli.card-move", "ok", {
      params: { boardId, widgetId, cardId, columnId },
    });
    process.stdout.write(
      JSON.stringify({ ok: true, boardId, widgetId, cardId, columnId: res.card.columnId, updatedAt: res.card.updatedAt }) +
        "\n",
    );
    return;
  }

  throw new Error(`Unknown command: ${cmd}\n${usage()}`);
}

main().catch((err) => {
  process.stderr.write(`${err instanceof Error ? err.message : String(err)}\n`);
  process.exit(1);
});
