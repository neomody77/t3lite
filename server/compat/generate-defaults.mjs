import assert from "node:assert/strict";
import { readFile, mkdir, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { Contracts as C, decodeJson, encodeJson, repo } from "./runtime.mjs";

// Imported compile-time constant only. No settings files, database, or network access.
const defaults = encodeJson(C.ServerSettings, C.DEFAULT_SERVER_SETTINGS);
assert.deepEqual(defaults.providerInstances, {});
assert.deepEqual(defaults.cloudSpeechCredentials, { openai: "", xai: "", openrouter: "" });
assert.deepEqual(encodeJson(C.ServerSettings, decodeJson(C.ServerSettings, defaults)), defaults);
const target = resolve(repo, "server/internal/compat/default-settings.json");
const content = JSON.stringify(defaults, null, 2) + "\n";
if (process.argv.includes("--check")) {
  assert.equal(await readFile(target, "utf8"), content, "Embedded defaults drifted; regenerate with node ../server/compat/generate-defaults.mjs");
  console.log(`PASS default settings match @t3tools/contracts (${Object.keys(defaults).length} wire fields)`);
} else {
  await mkdir(resolve(target, ".."), { recursive: true });
  await writeFile(target, content);
  console.log(`Generated ${Object.keys(defaults).length} static default settings fields: ${target}`);
}
