import {
  appendPage,
  deletePage,
  listPages,
  readPage,
  searchPages,
  writePage,
} from "./wiki-core.mjs";

const TOOLS = [
  {
    name: "wiki_list",
    description:
      "List local Markdown Wiki spaces (Global Wiki plus connected project docs/wiki folders) and pages. Call this before writing so you reuse existing folder naming and avoid duplicate pages.",
    inputSchema: {
      type: "object",
      properties: {
        space: { type: "string", description: "Optional space id (e.g. 'global' or 'project:<id>:docs')." },
        prefix: { type: "string", description: "Optional path prefix filter (e.g. 'notes/')." },
        tag: { type: "string", description: "Optional tag filter." },
      },
    },
  },
  {
    name: "wiki_search",
    description:
      "Search across the local Markdown Wiki and connected project docs by title, tags, path, and body text.",
    inputSchema: {
      type: "object",
      properties: {
        query: { type: "string", description: "Search keywords." },
        space: { type: "string", description: "Optional space id to restrict search." },
        tag: { type: "string", description: "Optional tag filter." },
        limit: { type: "number", description: "Maximum number of hits (default 30)." },
      },
      required: ["query"],
    },
  },
  {
    name: "wiki_read",
    description: "Read a local Markdown Wiki page including its frontmatter metadata and body. Accepts either space + path or a t3-wiki://<space>/<path> URI passed as path.",
    inputSchema: {
      type: "object",
      properties: {
        space: { type: "string", description: "Space id (default 'global'). Optional if path is a t3-wiki:// URI." },
        path: { type: "string", description: "Relative Markdown path (e.g. 'notes/decision.md') or a t3-wiki://<encodedSpace>/<encodedPath> URI." },
      },
      required: ["path"],
    },
  },
  {
    name: "wiki_write",
    description:
      "Create or overwrite a local Markdown Wiki page. Ideal for saving final session conclusions, architecture decisions, or structured notes before archiving a thread. Automatically updates updatedAt and attaches the current session's sourceThreadId when available.",
    inputSchema: {
      type: "object",
      properties: {
        space: { type: "string", description: "Space id (default 'global')." },
        path: { type: "string", description: "Relative Markdown path (e.g. 'notes/topic.md')." },
        title: { type: "string", description: "Human-readable page title." },
        tags: { type: "array", items: { type: "string" }, description: "Topic tags for organization." },
        content: { type: "string", description: "Markdown body content (without needing YAML frontmatter)." },
        sourceThreadId: { type: "string", description: "Optional thread id to link back to." },
      },
      required: ["path", "content"],
    },
  },
  {
    name: "wiki_append",
    description:
      "Append a dated Markdown section to an existing or new Wiki page. Ideal for adding incremental session findings without overwriting earlier notes.",
    inputSchema: {
      type: "object",
      properties: {
        space: { type: "string", description: "Space id (default 'global')." },
        path: { type: "string", description: "Relative Markdown path." },
        sectionTitle: { type: "string", description: "Heading for the appended section." },
        title: { type: "string", description: "Page title if creating a new page." },
        tags: { type: "array", items: { type: "string" }, description: "Optional tags to add." },
        content: { type: "string", description: "Markdown content for the new section." },
        sourceThreadId: { type: "string", description: "Optional thread id to link back to." },
      },
      required: ["path", "content"],
    },
  },
  {
    name: "wiki_delete",
    description: "Delete a Markdown page from the local Wiki.",
    inputSchema: {
      type: "object",
      properties: {
        space: { type: "string", description: "Space id (default 'global')." },
        path: { type: "string", description: "Relative Markdown path." },
      },
      required: ["path"],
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

function handleRequest(msg) {
  if (!msg || typeof msg !== "object") return;
  const hasId = Object.prototype.hasOwnProperty.call(msg, "id") && msg.id !== null;
  const method = msg.method;
  const params = msg.params || {};

  if (method === "notifications/initialized" || method === "notifications/cancelled") {
    return;
  }
  if (method === "initialize") {
    if (hasId) {
      writeMessage({
        jsonrpc: "2.0",
        id: msg.id,
        result: {
          protocolVersion: params.protocolVersion || "2024-11-05",
          capabilities: { tools: {} },
          serverInfo: { name: "t3lite_wiki", version: "0.1.0" },
          instructions:
            "Local Markdown Wiki for this T3Lite host (Global Wiki plus connected project docs/wiki folders). Call wiki_list or wiki_search first to find existing notes, wiki_read to read pages, wiki_write/wiki_append to save conclusions, specs, and structured notes with tags (sourceThreadId is linked automatically), and wiki_delete to remove pages. When a user cites [Title](t3-wiki://<space>/<path>), call wiki_read with URL-decoded space/path or pass the t3-wiki:// URI directly as path; emit [Title](t3-wiki://<encodedSpace>/<encodedPath>) links when citing Wiki pages in your replies.",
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
    const name = params.name;
    const args = params.arguments || {};
    try {
      let result;
      switch (name) {
        case "wiki_list":
          result = listPages(args);
          break;
        case "wiki_search":
          result = searchPages(args);
          break;
        case "wiki_read":
          result = readPage(args);
          break;
        case "wiki_write":
          result = writePage(args);
          break;
        case "wiki_append":
          result = appendPage(args);
          break;
        case "wiki_delete":
          result = deletePage(args);
          break;
        default:
          throw new Error(`Unknown tool: ${name}`);
      }
      if (hasId) {
        writeMessage({
          jsonrpc: "2.0",
          id: msg.id,
          result: {
            content: [{ type: "text", text: JSON.stringify(result, null, 2) }],
          },
        });
      }
    } catch (err) {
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
    }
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
        process.stderr.write(`t3lite_wiki parse error: ${err}\n`);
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
        process.stderr.write(`t3lite_wiki parse error: ${err}\n`);
      }
    }
  }
});
