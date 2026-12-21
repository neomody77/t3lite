import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { Contracts as C, load, repo } from "./runtime.mjs";

// Pure module exports only: no services are built and no running server is contacted.
const { RPC_REQUIRED_SCOPES } = await import(pathToFileURL(resolve(repo, "apps/server/src/auth/RpcAuthorization.ts")).href);
const { isStreamSchema } = await load("effect/rpc/RpcSchema");
const sorted = (entries) => Object.fromEntries([...entries].sort(([a], [b]) => a.localeCompare(b, "en")));
const scopes = sorted(Object.entries(RPC_REQUIRED_SCOPES));
const methods = sorted([...C.WsRpcGroup.requests].map(([tag, rpc]) => {
  assert.equal(typeof scopes[tag], "string", `Missing static permission scope for ${tag}`);
  const stream = isStreamSchema(rpc.successSchema);
  return [tag, { kind: stream ? "stream" : "unary", stream }];
}));
for (const tag of Object.keys(scopes)) assert.ok(methods[tag], `Scope points to undeclared RPC ${tag}`);
const target = resolve(repo, "apps/server-go/internal/compat");
await mkdir(target, { recursive: true });
for (const [name, value] of [["rpc-scopes.json", scopes], ["rpc-methods.json", methods]]) {
  const file = resolve(target, name);
  const content = JSON.stringify(value, null, 2) + "\n";
  if (process.argv.includes("--check")) {
    assert.equal(await readFile(file, "utf8"), content, `${name} drifted; regenerate RPC metadata`);
  } else {
    await writeFile(file, content);
  }
}
const streams = Object.values(methods).filter((entry) => entry.stream).length;
console.log(`${process.argv.includes("--check") ? "PASS" : "Generated"} ${Object.keys(scopes).length} RPC scopes and ${Object.keys(methods).length} methods (${streams} streams)`);
