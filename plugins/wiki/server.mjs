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

const HANDLERS = {
  "wiki.spaces": () => ({ spaces: listSpaces() }),
  "wiki.tree": (params) => tree(params || {}),
  "wiki.read": (params) => readPage(params || {}),
  "wiki.write": (params) => writePage(params || {}),
  "wiki.append": (params) => appendPage(params || {}),
  "wiki.delete": (params) => deletePage(params || {}),
  "wiki.rename": (params) => renamePage(params || {}),
  "wiki.search": (params) => searchPages(params || {}),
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
  try {
    const result = handler(req.params);
    if (hasId) {
      process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result }) + "\n");
    }
  } catch (err) {
    if (hasId) {
      process.stdout.write(
        JSON.stringify({
          jsonrpc: "2.0",
          id: req.id,
          error: { code: -32000, message: err instanceof Error ? err.message : String(err) },
        }) + "\n",
      );
    }
  }
});
