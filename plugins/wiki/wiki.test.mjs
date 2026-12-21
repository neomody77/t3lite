import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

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

const __dirname = path.dirname(fileURLToPath(import.meta.url));

function makeTempEnv() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-wiki-test-"));
  const wikiRoot = path.join(dir, "wiki");
  const projRoot = path.join(dir, "proj");
  fs.mkdirSync(path.join(projRoot, "docs"), { recursive: true });
  fs.writeFileSync(path.join(projRoot, "docs", "arch.md"), "# Architecture\n\nLocal notes.\n");
  const ctxFile = path.join(dir, "context.json");
  fs.writeFileSync(
    ctxFile,
    JSON.stringify({
      pluginId: "wiki",
      config: { rootDir: wikiRoot, includeProjectDocs: true, projectSubdirs: ["docs", "wiki"] },
      projects: [{ id: "p1", title: "Demo", workspaceRoot: projRoot }],
    }),
  );
  return { dir, wikiRoot, env: { ...process.env, T3LITE_PLUGIN_CONTEXT_FILE: ctxFile, T3LITE_THREAD_ID: "thread-abc" } };
}

test("wiki-core CRUD, frontmatter, search, project docs, traversal guard", () => {
  const { dir, env } = makeTempEnv();
  try {
    const spaces = listSpaces(env);
    assert.equal(spaces.length, 2);
    assert.equal(spaces[0].id, "global");
    assert.equal(spaces[1].id, "project:p1:docs");

    const initial = tree({}, env);
    assert.ok(initial.pages.some((p) => p.path === "Welcome.md"));

    const written = writePage(
      {
        space: "global",
        path: "notes/decision",
        title: "Storage Decision",
        tags: ["ops", "storage"],
        content: "# Storage Decision\n\nUse plain Markdown with [[Welcome]].\n",
      },
      env,
    );
    assert.equal(written.path, "notes/decision.md");
    assert.equal(written.sourceThreadId, "thread-abc");
    assert.deepEqual(written.tags, ["ops", "storage"]);
    assert.equal(written.links[0].target, "Welcome");

    const appended = appendPage(
      {
        space: "global",
        path: "notes/decision.md",
        sectionTitle: "Follow-up",
        content: "Confirmed latency < 5ms.",
        tags: ["bench"],
      },
      env,
    );
    assert.match(appended.content, /## Follow-up \(/);
    assert.match(appended.content, /Confirmed latency < 5ms\./);
    assert.deepEqual(appended.tags, ["ops", "storage", "bench"]);

    const searchRes = searchPages({ query: "latency", tag: "bench" }, env);
    assert.equal(searchRes.results.length, 1);
    assert.equal(searchRes.results[0].path, "notes/decision.md");

    const projSearch = searchPages({ query: "Architecture" }, env);
    assert.equal(projSearch.results[0].space, "project:p1:docs");

    const bareWikiSearch = searchPages({ query: "wiki" }, env);
    assert.ok(bareWikiSearch.results.length >= 2);
    const prefixedWikiSearch = searchPages({ query: "wiki: arch" }, env);
    assert.equal(prefixedWikiSearch.results[0].path, "arch.md");
    assert.equal(prefixedWikiSearch.results[0].space, "project:p1:docs");
    const spaceLabelSearch = searchPages({ query: "Demo" }, env);
    assert.equal(spaceLabelSearch.results[0].space, "project:p1:docs");

    const uriRead = readPage({ path: "t3-wiki://project%3Ap1%3Adocs/arch.md" }, env);
    assert.equal(uriRead.space, "project:p1:docs");
    assert.equal(uriRead.path, "arch.md");
    assert.throws(() => readPage({ path: "t3-wiki://global/../escape.md" }, env));

    const renamed = renamePage({ space: "global", fromPath: "notes/decision.md", toPath: "archive/decision.md" }, env);
    assert.equal(renamed.path, "archive/decision.md");
    assert.throws(() => readPage({ space: "global", path: "notes/decision.md" }, env));
    assert.throws(() => writePage({ space: "global", path: "../escape.md", content: "nope" }, env));

    const del = deletePage({ space: "global", path: "archive/decision.md" }, env);
    assert.equal(del.deleted, true);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("mcp.mjs handles newline-delimited and Content-Length JSON-RPC end-to-end", async () => {
  const { dir, env } = makeTempEnv();
  try {
    // 1) Newline-delimited mode
    const child = spawn(process.execPath, [path.join(__dirname, "mcp.mjs")], { env });
    const responses = [];
    let buf = "";
    child.stdout.on("data", (chunk) => {
      buf += chunk.toString("utf8");
      let nl;
      while ((nl = buf.indexOf("\n")) >= 0) {
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (line) responses.push(JSON.parse(line));
      }
    });
    const send = (obj) => child.stdin.write(JSON.stringify(obj) + "\n");
    send({ jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2024-11-05" } });
    send({ jsonrpc: "2.0", id: 2, method: "tools/list" });
    send({
      jsonrpc: "2.0",
      id: 3,
      method: "tools/call",
      params: {
        name: "wiki_write",
        arguments: { path: "mcp/test.md", title: "MCP Note", tags: ["agent"], content: "Saved by agent." },
      },
    });
    send({
      jsonrpc: "2.0",
      id: 4,
      method: "tools/call",
      params: { name: "wiki_search", arguments: { query: "Saved by agent" } },
    });
    await new Promise((resolve) => setTimeout(resolve, 250));
    child.kill();

    assert.equal(responses.find((r) => r.id === 1)?.result?.serverInfo?.name, "t3lite_wiki");
    assert.match(responses.find((r) => r.id === 1)?.result?.instructions || "", /wiki_write/);
    const toolNames = responses.find((r) => r.id === 2)?.result?.tools?.map((t) => t.name) || [];
    assert.deepEqual(toolNames, ["wiki_list", "wiki_search", "wiki_read", "wiki_write", "wiki_append", "wiki_delete"]);
    const writeOut = JSON.parse(responses.find((r) => r.id === 3).result.content[0].text);
    assert.equal(writeOut.sourceThreadId, "thread-abc");
    const searchOut = JSON.parse(responses.find((r) => r.id === 4).result.content[0].text);
    assert.equal(searchOut.results[0].path, "mcp/test.md");

    // 2) Content-Length framed mode
    const child2 = spawn(process.execPath, [path.join(__dirname, "mcp.mjs")], { env });
    let framed = Buffer.alloc(0);
    child2.stdout.on("data", (chunk) => {
      framed = Buffer.concat([framed, chunk]);
    });
    const payload = JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" });
    child2.stdin.write(`Content-Length: ${Buffer.byteLength(payload)}\r\n\r\n${payload}`);
    await new Promise((resolve) => setTimeout(resolve, 200));
    child2.kill();
    const text = framed.toString("utf8");
    assert.match(text, /^Content-Length: \d+\r\n\r\n/);
    assert.match(text, /"wiki_write"/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
