import {
  deleteOverride,
  getLimits,
  getOverview,
  getSettings,
  refreshRates,
  setOverride,
} from "./usage-core.mjs";

const TOOLS = [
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

function send(msg) {
  const json = JSON.stringify(msg);
  if (useContentLength) {
    process.stdout.write(`Content-Length: ${Buffer.byteLength(json, "utf8")}\r\n\r\n${json}`);
  } else {
    process.stdout.write(json + "\n");
  }
}

async function runTool(name, args = {}) {
  const settings = getSettings();
  switch (name) {
    case "usage_summary":
      return getOverview(args, settings);
    case "usage_limits":
      return getLimits(args);
    case "usage_refresh_rates":
      return refreshRates();
    case "usage_set_price_override":
      if (args.remove) {
        return deleteOverride(args, settings);
      }
      return setOverride(args, settings);
    default:
      throw new Error(`Unknown tool: ${name}`);
  }
}

async function handleRequest(req) {
  const hasId = req && Object.prototype.hasOwnProperty.call(req, "id");
  if (!hasId) return;
  const { id, method, params } = req;
  if (method === "initialize") {
    send({
      jsonrpc: "2.0",
      id,
      result: {
        protocolVersion: params?.protocolVersion || "2024-11-05",
        capabilities: { tools: {} },
        serverInfo: { name: "t3lite_usage", version: "0.1.0" },
      },
    });
    return;
  }
  if (method === "ping") {
    send({ jsonrpc: "2.0", id, result: {} });
    return;
  }
  if (method === "tools/list") {
    send({ jsonrpc: "2.0", id, result: { tools: TOOLS } });
    return;
  }
  if (method === "tools/call") {
    try {
      const data = await runTool(params?.name, params?.arguments || {});
      send({
        jsonrpc: "2.0",
        id,
        result: {
          content: [{ type: "text", text: JSON.stringify(data, null, 2) }],
        },
      });
    } catch (err) {
      send({
        jsonrpc: "2.0",
        id,
        result: {
          content: [{ type: "text", text: err instanceof Error ? err.message : String(err) }],
          isError: true,
        },
      });
    }
    return;
  }
  send({
    jsonrpc: "2.0",
    id,
    error: { code: -32601, message: `Method not found: ${method}` },
  });
}

let buffer = Buffer.alloc(0);
process.stdin.on("data", (chunk) => {
  buffer = Buffer.concat([buffer, chunk]);
  while (buffer.length > 0) {
    const asText = buffer.toString("utf8");
    if (asText.toLowerCase().startsWith("content-length:")) {
      const sep = buffer.indexOf("\r\n\r\n");
      const sepLen = sep >= 0 ? 4 : 2;
      const headerEnd = sep >= 0 ? sep : buffer.indexOf("\n\n");
      if (headerEnd === -1) return;
      const header = buffer.slice(0, headerEnd).toString("utf8");
      const m = /content-length:\s*(\d+)/i.exec(header);
      if (!m) {
        buffer = buffer.slice(headerEnd + sepLen);
        continue;
      }
      const len = Number.parseInt(m[1], 10);
      if (buffer.length < headerEnd + sepLen + len) return;
      useContentLength = true;
      const body = buffer.slice(headerEnd + sepLen, headerEnd + sepLen + len).toString("utf8");
      buffer = buffer.slice(headerEnd + sepLen + len);
      try {
        void handleRequest(JSON.parse(body));
      } catch {
        // ignore malformed frame
      }
    } else {
      const nl = buffer.indexOf("\n");
      if (nl === -1) return;
      const line = buffer.slice(0, nl).toString("utf8").trim();
      buffer = buffer.slice(nl + 1);
      if (!line) continue;
      try {
        void handleRequest(JSON.parse(line));
      } catch {
        // ignore malformed line
      }
    }
  }
});
