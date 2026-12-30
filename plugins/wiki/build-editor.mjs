import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, "../..");
const pnpmDir = path.join(repoRoot, "node_modules/.pnpm");

function findPnpmPackageDir(prefix, pkgName) {
  const matches = fs
    .readdirSync(pnpmDir)
    .filter((entry) => entry.startsWith(`${prefix}@`))
    .sort();
  if (matches.length === 0) {
    throw new Error(`Could not find ${prefix} in ${pnpmDir}`);
  }
  const latest = matches[matches.length - 1];
  return path.join(pnpmDir, latest, "node_modules", pkgName);
}

const esbuildDir = findPnpmPackageDir("esbuild", "esbuild");
const remarkStringifyDir = findPnpmPackageDir("remark-stringify", "remark-stringify");
const require = createRequire(import.meta.url);
const esbuild = require(esbuildDir);

const entryPoint = path.join(__dirname, "editor-src/index.mjs");
const outfile = path.join(__dirname, "ui/editor-bundle.js");
const maxBytes = 2 * 1024 * 1024;

await esbuild.build({
  entryPoints: [entryPoint],
  outfile,
  bundle: true,
  format: "iife",
  platform: "browser",
  target: ["es2020"],
  minify: true,
  sourcemap: false,
  nodePaths: [
    path.join(repoRoot, "clients/web/node_modules"),
    path.join(repoRoot, "packages/shared/node_modules"),
    path.dirname(remarkStringifyDir),
  ],
  logLevel: "info",
});

const stat = fs.statSync(outfile);
const kb = (stat.size / 1024).toFixed(1);
console.log(`Built ${path.relative(repoRoot, outfile)}: ${stat.size} bytes (${kb} KiB)`);
if (stat.size > maxBytes) {
  throw new Error(`Bundle exceeds 2 MiB limit: ${stat.size} bytes`);
}
