import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { resolve, join } from "node:path";
import { once } from "node:events";
import { createInterface } from "node:readline";
import { parseArgs } from "node:util";
import { Contracts as C, repo } from "./runtime.mjs";

const { values } = parseArgs({ options: {
  binary: { type: "string" }, evidence: { type: "string" }, through: { type: "string", default: "reconnect" },
} });
assert.ok(values.binary, "Pass the already-built Go CLI with --binary /absolute/path/to/t3lite");
const binary = resolve(values.binary);
const root = resolve(values.evidence ?? process.env.T3_COMPAT_EVIDENCE ??
  join(tmpdir(), "t3lite-compat"));
assert.ok(!root.startsWith(resolve(repo) + "/"), "Evidence/data must remain outside source repository");
await mkdir(root, { recursive: true });
const isolated = await mkdtemp(join(root, "isolated-"));
const baseDir = join(isolated, "host");
const cwd = join(isolated, "cwd");
await mkdir(cwd);

async function capture(args) {
  const child = spawn(binary, args, { stdio: ["ignore", "pipe", "pipe"] });
  let stdout = "";
  let stderr = "";
  child.stdout.on("data", (value) => { stdout += value; });
  child.stderr.on("data", (value) => { stderr += value; });
  const [code] = await once(child, "exit");
  assert.equal(code, 0, `Isolated CLI command failed: ${stderr}`);
  return JSON.parse(stdout);
}

// Only the new test installation is opened. Do not copy or reuse any user data.
const pairing = await capture(["auth", "pairing", "create", "--base-dir", baseDir, "--label", "compat-fixture", "--ttl", "5m", "--json"]);
const field = Object.keys(C.AuthBrowserSessionRequest.fields)[0];
assert.equal(typeof pairing[field], "string", "Go pairing CLI must return the bootstrap credential");
const server = spawn(binary, ["server", "--base-dir", baseDir, "--host", "127.0.0.1", "--port", "0", "--cwd", cwd, "--json"], {
  stdio: ["ignore", "pipe", "pipe"],
});
const serverExited = once(server, "exit");
let logs = "";
let stopping = false;
const ready = Promise.withResolvers();
const lines = createInterface({ input: server.stdout, crlfDelay: Infinity });
lines.on("line", (line) => {
  logs += line + "\n";
  try {
    const event = JSON.parse(line);
    if (event.event === "listening") ready.resolve(event);
  } catch { /* Non-JSON diagnostics stay in the isolated log. */ }
});
server.stderr.on("data", (value) => { logs += value; });
server.once("error", ready.reject);
serverExited.then(([code, signal]) => {
  if (!stopping) ready.reject(new Error(`Go server exited before handoff: ${code ?? signal}\n${logs}`));
});
const startupDeadline = setTimeout(() => ready.reject(new Error("Isolated Go CLI did not emit its listening event")), 30_000);
try {
  const listening = await ready.promise;
  clearTimeout(startupDeadline);
  assert.equal(new URL(listening.url).hostname, "127.0.0.1");
  console.log(`Isolated Go fixture: ${listening.url}; data ${baseDir}`);
  const child = spawn(process.execPath, [resolve(repo, "server/compat/run.mjs"), "--url", listening.url, "--isolated", "--evidence", isolated, "--through", values.through], {
    cwd: resolve(repo, "clients/web"),
    env: { ...process.env, COMPAT_BEARER_TOKEN: "", COMPAT_BOOTSTRAP_TOKEN: pairing[field] },
    stdio: ["ignore", "inherit", "inherit"],
  });
  const [code] = await once(child, "exit");
  process.exitCode = code ?? 1;
} catch (error) {
  console.error(String(error));
  process.exitCode = 1;
} finally {
  clearTimeout(startupDeadline);
  stopping = true;
  if (server.exitCode === null && server.signalCode === null) {
    server.kill("SIGTERM");
    const deadline = setTimeout(() => server.kill("SIGKILL"), 5_000);
    await serverExited;
    clearTimeout(deadline);
  }
  await writeFile(join(isolated, "server.log"), logs);
  console.log(`Stopped owned Go fixture PID ${server.pid}; evidence ${isolated}`);
}
