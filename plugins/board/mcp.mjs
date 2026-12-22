import {
  deleteBoard,
  deleteCard,
  deleteWidget,
  getBoard,
  getSettings,
  listBoards,
  moveCard,
  pushWidgetData,
  upsertBoard,
  upsertCard,
  upsertWidget,
} from "./board-core.mjs";
import {
  deleteOverride,
  getLimits,
  getOverview,
  getUsageSettings,
  refreshRates,
  setOverride,
} from "./usage-core.mjs";

const TOOLS = [
  {
    name: "board_list",
    description: "List all boards (dashboards and Kanban boards) on this host. Call before creating a board to avoid duplicates.",
    inputSchema: {
      type: "object",
      properties: {
        query: { type: "string", description: "Optional keyword search." },
      },
    },
  },
  {
    name: "board_get",
    description: "Get full details and all widgets/cards for a board by id.",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string", description: "Board id." },
      },
      required: ["boardId"],
    },
  },
  {
    name: "board_upsert",
    description: "Create or update a board. Optionally pass template='blank'|'monitor'|'kanban' when creating.",
    inputSchema: {
      type: "object",
      properties: {
        id: { type: "string", description: "Optional board id (slug)." },
        name: { type: "string", description: "Board display name." },
        description: { type: "string", description: "Optional description." },
        template: { type: "string", enum: ["blank", "monitor", "kanban"], description: "Starter template for new boards." },
        refreshSec: { type: "number", description: "UI auto-refresh interval in seconds (0 disables)." },
        cronJobIds: { type: "array", items: { type: "string" }, description: "Linked Crontab job ids." },
      },
      required: ["name"],
    },
  },
  {
    name: "board_delete",
    description: "Delete a board by id.",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string", description: "Board id." },
      },
      required: ["boardId"],
    },
  },
  {
    name: "board_upsert_widget",
    description: "Create or update a widget on a board.",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string" },
        id: { type: "string", description: "Optional widget id." },
        type: { type: "string", enum: ["metric", "timeseries", "table", "status", "kanban", "markdown"] },
        title: { type: "string" },
        span: { type: "number", enum: [1, 2], description: "Grid column span (1 or 2)." },
        cronJobId: { type: "string", description: "Optional linked Crontab job id." },
        sourceLabel: { type: "string" },
        data: { type: "object", description: "Initial widget payload matching widget type." },
      },
      required: ["boardId", "type", "title"],
    },
  },
  {
    name: "board_delete_widget",
    description: "Remove a widget from a board.",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string" },
        widgetId: { type: "string" },
      },
      required: ["boardId", "widgetId"],
    },
  },
  {
    name: "board_push_data",
    description:
      "Push updated data to a board widget (auto-creating the widget if it doesn't exist yet). Supports metric (value/unit/delta/status/subtitle + rolling sparkline), timeseries (series array or single seriesName+value point), table (columns/rows), status (items[]), markdown (content), and kanban (columns/cards).",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string" },
        widgetId: { type: "string" },
        type: { type: "string", enum: ["metric", "timeseries", "table", "status", "kanban", "markdown"] },
        title: { type: "string" },
        span: { type: "number", enum: [1, 2] },
        mode: { type: "string", enum: ["replace", "append"] },
        source: { type: "string", description: "Source label (default 'mcp')." },
        value: {},
        unit: { type: "string" },
        delta: { type: "string" },
        status: { type: "string", enum: ["ok", "warn", "error", "info"] },
        subtitle: { type: "string" },
        appendPoint: { type: "boolean" },
        seriesName: { type: "string" },
        chartType: { type: "string", enum: ["line", "bar"] },
        series: { type: "array", items: { type: "object" } },
        columns: { type: "array" },
        rows: { type: "array" },
        items: { type: "array", items: { type: "object" } },
        content: { type: "string" },
        cards: { type: "array", items: { type: "object" } },
      },
      required: ["boardId", "widgetId"],
    },
  },
  {
    name: "board_upsert_card",
    description: "Create or update a card inside a kanban widget.",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string" },
        widgetId: { type: "string" },
        id: { type: "string" },
        columnId: { type: "string" },
        title: { type: "string" },
        description: { type: "string" },
        priority: { type: "string", enum: ["low", "medium", "high", "urgent"] },
        tags: { type: "array", items: { type: "string" } },
        threadId: { type: "string" },
        assignee: { type: "string" },
      },
      required: ["boardId", "widgetId", "title"],
    },
  },
  {
    name: "board_move_card",
    description: "Move a kanban card to another column or index.",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string" },
        widgetId: { type: "string" },
        cardId: { type: "string" },
        columnId: { type: "string" },
        targetIndex: { type: "number" },
      },
      required: ["boardId", "widgetId", "cardId", "columnId"],
    },
  },
  {
    name: "board_delete_card",
    description: "Delete a card from a kanban widget.",
    inputSchema: {
      type: "object",
      properties: {
        boardId: { type: "string" },
        widgetId: { type: "string" },
        cardId: { type: "string" },
      },
      required: ["boardId", "widgetId", "cardId"],
    },
  },
  {
    name: "usage_summary",
    description:
      "Read token usage, estimated cost breakdown (with custom overrides applied), cache savings, and per-provider/model totals for a window.",
    inputSchema: {
      type: "object",
      properties: {
        period: { type: "string", enum: ["24h", "7d", "30d", "90d"], description: "Window preset." },
        sinceDay: { type: "string", description: "Optional explicit start day (YYYY-MM-DD)." },
        untilDay: { type: "string", description: "Optional explicit end day (YYYY-MM-DD)." },
        timeZone: { type: "string", description: "Optional IANA timezone (e.g. Asia/Shanghai)." },
        provider: { type: "string", description: "Optional provider filter." },
      },
    },
  },
  {
    name: "usage_limits",
    description: "Read live provider quota windows and reset credits.",
    inputSchema: {
      type: "object",
      properties: {
        refresh: { type: "boolean", description: "Probe providers freshly if true." },
      },
    },
  },
  {
    name: "usage_refresh_rates",
    description: "Refresh cached LiteLLM model pricing rates on the host.",
    inputSchema: {
      type: "object",
      properties: {},
    },
  },
  {
    name: "usage_set_price_override",
    description:
      "Set or remove a custom $/1M token pricing override for a model (e.g. 'local-qwen' or 'pi/qwen4'). Omit rates and set remove=true to delete.",
    inputSchema: {
      type: "object",
      properties: {
        modelKey: { type: "string", description: "Model id or provider/model key." },
        inputPer1M: { type: "number", description: "USD per 1M uncached input tokens." },
        outputPer1M: { type: "number", description: "USD per 1M output tokens." },
        cacheReadPer1M: { type: "number", description: "Optional USD per 1M cache read tokens." },
        cacheWritePer1M: { type: "number", description: "Optional USD per 1M cache write tokens." },
        remove: { type: "boolean", description: "Delete the override instead of setting it." },
      },
      required: ["modelKey"],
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
    case "board_list":
      return { boards: listBoards(args, settings) };
    case "board_get":
      return { board: getBoard(args.boardId, settings) };
    case "board_upsert":
      return { board: upsertBoard(args, settings) };
    case "board_delete":
      return deleteBoard(args.boardId, settings);
    case "board_upsert_widget": {
      const res = upsertWidget(args.boardId, args, settings);
      return { widget: res.widget, boardId: res.board.id };
    }
    case "board_delete_widget": {
      const res = deleteWidget(args.boardId, args.widgetId, settings);
      return { deleted: true, boardId: res.boardId, widgetId: res.widgetId };
    }
    case "board_push_data": {
      const res = pushWidgetData(args.boardId, args.widgetId, { source: "mcp", ...args }, settings);
      return { boardId: res.boardId, widgetId: res.widgetId, updatedAt: res.updatedAt, widget: res.widget };
    }
    case "board_upsert_card": {
      const res = upsertCard(args.boardId, args.widgetId, args, settings);
      return { card: res.card, boardId: res.board.id, widgetId: res.widget.id };
    }
    case "board_move_card": {
      const res = moveCard(args.boardId, args.widgetId, args.cardId, args.columnId, args.targetIndex, settings);
      return { card: res.card, boardId: res.board.id, widgetId: res.widget.id };
    }
    case "board_delete_card": {
      const res = deleteCard(args.boardId, args.widgetId, args.cardId, settings);
      return { deleted: true, cardId: res.cardId, boardId: res.board.id, widgetId: res.widget.id };
    }
    case "usage_summary":
      return getOverview(args, getUsageSettings());
    case "usage_limits":
      return getLimits(args);
    case "usage_refresh_rates":
      return refreshRates();
    case "usage_set_price_override":
      if (args.remove) return deleteOverride(args, getUsageSettings());
      return setOverride(args, getUsageSettings());
    default:
      throw new Error(`Unknown tool: ${name}`);
  }
}

function handleRequest(msg) {
  if (!msg || typeof msg !== "object") return;
  const hasId = Object.prototype.hasOwnProperty.call(msg, "id") && msg.id !== null;
  const method = msg.method;
  const params = msg.params || {};

  if (method === "notifications/initialized" || method === "notifications/cancelled") return;
  if (method === "initialize") {
    if (hasId) {
      writeMessage({
        jsonrpc: "2.0",
        id: msg.id,
        result: {
          protocolVersion: params.protocolVersion || "2024-11-05",
          capabilities: { tools: {} },
          serverInfo: { name: "t3lite_board", version: "0.1.0" },
          instructions:
            "Manage local T3Lite monitoring dashboards, Kanban boards, and built-in Usage & provider quotas. Call board_list first, board_upsert to create boards, board_push_data to update widgets, board_upsert_card / board_move_card for Kanban workflows, and usage_summary / usage_limits / usage_refresh_rates / usage_set_price_override for token usage and pricing.",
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
    handleTool(params.name, params.arguments || {})
      .then((result) => {
        if (hasId) {
          writeMessage({
            jsonrpc: "2.0",
            id: msg.id,
            result: { content: [{ type: "text", text: JSON.stringify(result, null, 2) }] },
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
        process.stderr.write(`t3lite_board parse error: ${err}\n`);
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
        process.stderr.write(`t3lite_board parse error: ${err}\n`);
      }
    }
  }
});
