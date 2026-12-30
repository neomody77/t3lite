#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import path from "node:path";
import { fileURLToPath } from "node:url";

// Compatibility shim: forwards legacy board/cli.mjs calls to unified Workspace (wiki) SQLite CLI.
const __dirname = path.dirname(fileURLToPath(import.meta.url));
const workspaceCli = path.resolve(__dirname, "../wiki/cli.mjs");
const res = spawnSync(process.execPath, [workspaceCli, ...process.argv.slice(2)], {
  stdio: "inherit",
});
process.exit(res.status ?? 1);
