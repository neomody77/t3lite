import readline from "node:readline";
import {
  deleteOverride,
  getLimits,
  getOverrides,
  getOverview,
  getSettings,
  refreshRates,
  setOverride,
} from "./usage-core.mjs";

const HANDLERS = {
  "usage.overview": (params) => getOverview(params || {}, getSettings()),
  "usage.limits": (params) => getLimits(params || {}),
  "usage.refreshRates": () => refreshRates(),
  "usage.getOverrides": () => {
    const settings = getSettings();
    return { overrides: getOverrides(settings), dataDir: settings.dataDir };
  },
  "usage.setOverride": (params) => setOverride(params || {}, getSettings()),
  "usage.deleteOverride": (params) => deleteOverride(params || {}, getSettings()),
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
