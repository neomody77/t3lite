import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const bundlePath = path.join(__dirname, "ui/editor-bundle.js");

function plain(value) {
  return JSON.parse(JSON.stringify(value));
}

function loadBundle(code) {
  const sandbox = {
    console,
    URL,
    setTimeout,
    clearTimeout,
    navigator: { userAgent: "" },
    document: {
      documentElement: { style: {} },
      createElement: () => ({ innerHTML: "", textContent: "" }),
    },
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  const script = new vm.Script(code, { filename: "editor-bundle.js" });
  vm.createContext(sandbox);
  script.runInContext(sandbox);
  return sandbox.window.t3WikiEditor;
}

function assertNoEmptyTextNodes(node, trail = "doc") {
  if (!node || typeof node !== "object") return;
  if (node.type === "text") {
    assert.ok(typeof node.text === "string" && node.text.length > 0, `Empty text node at ${trail}`);
    if (Array.isArray(node.marks) && node.marks.some((m) => m.type === "code")) {
      assert.equal(node.marks.length, 1, `Code mark must stand alone at ${trail}`);
    }
  }
  if (Array.isArray(node.content)) {
    node.content.forEach((child, idx) => assertNoEmptyTextNodes(child, `${trail}.content[${idx}]`));
  }
}

test("editor-bundle.js loads cleanly raw and after Go </script escaping", () => {
  const rawCode = fs.readFileSync(bundlePath, "utf8");
  const escapedCode = rawCode.replaceAll("</script", "<\\/script");
  for (const [label, code] of [
    ["raw", rawCode],
    ["escaped", escapedCode],
  ]) {
    const api = loadBundle(code);
    assert.ok(api, `${label}: window.t3WikiEditor missing`);
    assert.equal(typeof api.create, "function", `${label}: create missing`);
    assert.equal(typeof api.markdownToTiptap, "function", `${label}: markdownToTiptap missing`);
    assert.equal(typeof api.tiptapToMarkdown, "function", `${label}: tiptapToMarkdown missing`);
    assert.equal(typeof api.extractHeadings, "function", `${label}: extractHeadings missing`);
  }
});

test("markdown codec round-trips rich GFM, wikilinks, images, HTML blocks, and empty doc", () => {
  const api = loadBundle(fs.readFileSync(bundlePath, "utf8"));

  // Empty doc yields valid non-empty ProseMirror doc
  const emptyDoc = api.markdownToTiptap("");
  assert.deepEqual(plain(emptyDoc), { type: "doc", content: [{ type: "paragraph" }] });
  assertNoEmptyTextNodes(emptyDoc);
  assert.equal(api.tiptapToMarkdown(emptyDoc), "");

  const sample = [
    "# Main Title",
    "",
    "Paragraph with **bold**, *italic*, ~~strike~~, `inline code`, [link](https://example.com), and [bad](javascript:alert(1)).",
    "",
    "Wiki links: [[Welcome]], [[notes/arch|Architecture]], and [[notes/arch#Section]].",
    "",
    "Image: ![Logo](https://example.com/logo.png \"Site Logo\") and ![Bad](javascript:alert(1)).",
    "",
    "## 任务列表",
    "",
    "- [ ] Todo item",
    "- [x] Done item",
    "- Plain bullet",
    "  - Nested bullet",
    "",
    "1. First",
    "2. Second",
    "",
    "> Quote line 1",
    ">",
    "> Quote line 2",
    "",
    "---",
    "",
    "```ts",
    "const x: number = 42;",
    "```",
    "",
    "```",
    "```",
    "",
    "| Name | Score | Rank |",
    "| :--- | :---: | ---: |",
    "| **Alpha** | `100` | [[Welcome]] |",
    "| Beta | *90* | 2 |",
    "",
    "<details><summary>More</summary></details>",
    "",
    "### Sub Heading",
    "",
    "Line one  ",
    "Line two",
    "",
  ].join("\n");

  const doc = api.markdownToTiptap(sample);
  assertNoEmptyTextNodes(doc);

  const headings = api.extractHeadings(doc);
  assert.deepEqual(plain(headings), [
    { level: 1, text: "Main Title", slug: "main-title", index: 0 },
    { level: 2, text: "任务列表", slug: "任务列表", index: 1 },
    { level: 3, text: "Sub Heading", slug: "sub-heading", index: 2 },
  ]);

  const serialized = api.tiptapToMarkdown(doc);
  // WikiLinks preserved verbatim without escaping
  assert.ok(serialized.includes("[[Welcome]]"), `Missing [[Welcome]] in:\n${serialized}`);
  assert.ok(serialized.includes("[[notes/arch|Architecture]]"), `Missing [[notes/arch|Architecture]] in:\n${serialized}`);
  assert.ok(serialized.includes("[[notes/arch#Section]]"), `Missing [[notes/arch#Section]] in:\n${serialized}`);
  assert.ok(!serialized.includes("\\[\\["), `Found escaped wikilink brackets in:\n${serialized}`);

  // Unsafe URLs stripped
  assert.ok(serialized.includes("[link](https://example.com)"));
  assert.ok(!serialized.includes("javascript:"), `Found javascript: URL in:\n${serialized}`);

  // Images preserved (safe only)
  assert.ok(serialized.includes('![Logo](https://example.com/logo.png "Site Logo")'), `Missing image in:\n${serialized}`);

  // Rich formatting, lists, tasks, blockquote, hr, code blocks, table alignment, HTML block
  assert.ok(serialized.includes("**bold**"));
  assert.ok(serialized.includes("*italic*"));
  assert.ok(serialized.includes("~~strike~~"));
  assert.ok(serialized.includes("`inline code`"));
  assert.ok(serialized.includes("- [ ] Todo item"));
  assert.ok(serialized.includes("- [x] Done item"));
  assert.match(serialized, /^[-*] Plain bullet$/m);
  assert.ok(serialized.includes("  - Nested bullet"));
  assert.ok(serialized.includes("1. First"));
  assert.ok(serialized.includes("```ts\nconst x: number = 42;\n```"));
  assert.ok(serialized.includes(":---") && serialized.includes(":---:") && serialized.includes("---:"));
  assert.ok(serialized.includes("<details><summary>More</summary></details>"));

  // Re-parse stability check
  const reparsed = api.markdownToTiptap(serialized);
  assertNoEmptyTextNodes(reparsed);
  const reserialized = api.tiptapToMarkdown(reparsed);
  assert.equal(reserialized, serialized, "Second round-trip should be idempotent");
});

test("markdown codec handles nested marks, inline code inside bold, and sentinel collisions", () => {
  const api = loadBundle(fs.readFileSync(bundlePath, "utf8"));
  const md = [
    "**hello *world***",
    "",
    "**bold `code` end**",
    "",
    "Literal T3WIKILINK9741IDX0END next to [[RealPage|Real Page]].",
    "",
    "- [x] Checked",
    "- Bullet after task",
    "- [ ] Task after bullet",
    "",
  ].join("\n");

  const doc = api.markdownToTiptap(md);
  assertNoEmptyTextNodes(doc);
  // Mixed task + bullet items must split into taskList, bulletList, taskList
  const listTypes = doc.content.filter((n) => n.type.endsWith("List")).map((n) => n.type);
  assert.deepEqual(plain(listTypes), ["taskList", "bulletList", "taskList"]);

  const out = api.tiptapToMarkdown(doc);
  assert.ok(out.includes("T3WIKILINK9741IDX0END"), "Literal sentinel text was corrupted");
  assert.ok(out.includes("[[RealPage|Real Page]]"), "WikiLink missing after sentinel collision avoidance");
  assert.ok(!out.includes("\\[\\["), "Escaped wikilink found");
  assert.ok(out.includes("`code`"));
  assert.equal(api.tiptapToMarkdown(api.markdownToTiptap(out)), out);
});

test("markdown codec round-trips t3-widget blocks and t3-asset:// inline images", () => {
  const api = loadBundle(fs.readFileSync(bundlePath, "utf8"));
  const md = [
    "# Live Dashboard",
    "",
    "![Sensor photo](t3-asset://img-0123456789abcdef)",
    "",
    "```t3-widget",
    '{"boardId":"system-temperature","widgetId":"tower-temps"}',
    "```",
    "",
    "Trailing notes.",
    "",
  ].join("\n");

  const doc = api.markdownToTiptap(md);
  assertNoEmptyTextNodes(doc);
  const widgetNode = doc.content.find((n) => n.type === "t3Widget");
  assert.ok(widgetNode, "Expected t3Widget block node");
  assert.equal(widgetNode.attrs.spec, '{"boardId":"system-temperature","widgetId":"tower-temps"}');

  const out = api.tiptapToMarkdown(doc);
  assert.ok(out.includes("![Sensor photo](t3-asset://img-0123456789abcdef)"), `Missing t3-asset image in:\n${out}`);
  assert.ok(out.includes('```t3-widget\n{"boardId":"system-temperature","widgetId":"tower-temps"}\n```'), `Missing t3-widget block in:\n${out}`);
  assert.equal(api.tiptapToMarkdown(api.markdownToTiptap(out)), out);
});

test("markdown codec round-trips standalone t3-asset:// attachment blocks and inline attachment links", () => {
  const api = loadBundle(fs.readFileSync(bundlePath, "utf8"));
  const md = [
    "# Docs",
    "",
    "[quarterly-report.pdf](t3-asset://file-0123456789abcdef)",
    "",
    "See [data.csv](t3-asset://file-abcdef0123456789) here.",
    "",
  ].join("\n");

  const doc = api.markdownToTiptap(md);
  assertNoEmptyTextNodes(doc);
  const attachNode = doc.content.find((n) => n.type === "wikiAttachment");
  assert.ok(attachNode, "Expected standalone t3-asset link to parse as wikiAttachment block");
  assert.equal(attachNode.attrs.src, "t3-asset://file-0123456789abcdef");
  assert.equal(attachNode.attrs.label, "quarterly-report.pdf");

  const inlinePara = doc.content.find(
    (n) => n.type === "paragraph" && n.content?.some((c) => c.marks?.some((m) => m.type === "link")),
  );
  assert.ok(inlinePara, "Expected inline t3-asset link to stay a paragraph link");

  const out = api.tiptapToMarkdown(doc);
  assert.ok(out.includes("[quarterly-report.pdf](t3-asset://file-0123456789abcdef)"), `Missing attachment block in:\n${out}`);
  assert.ok(out.includes("See [data.csv](t3-asset://file-abcdef0123456789) here."), `Missing inline attachment link in:\n${out}`);
  assert.equal(api.tiptapToMarkdown(api.markdownToTiptap(out)), out);
});
