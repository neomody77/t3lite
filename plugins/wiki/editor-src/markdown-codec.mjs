import { unified } from "unified";
import remarkParse from "remark-parse";
import remarkGfm from "remark-gfm";
import remarkStringify from "remark-stringify";

const markdownParser = unified().use(remarkParse).use(remarkGfm);
const markdownStringifier = unified().use(remarkGfm).use(remarkStringify, {
  bullet: "-",
  emphasis: "*",
  strong: "*",
  fences: true,
  rule: "-",
  listItemIndent: "one",
});

const WIKILINK_RE = /\[\[([^\]|]+?)(?:\|([^\]]+?))?\]\]/g;
const ALLOWED_SCHEMES = new Set(["http:", "https:", "mailto:", "t3-wiki:", "t3-asset:"]);
const MARK_PRIORITY = ["link", "strike", "bold", "italic"];

export function slugifyHeading(text) {
  return String(text ?? "")
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]+/gu, "")
    .trim()
    .replace(/\s+/g, "-");
}

export function safeUrl(url, { allowRelative = true } = {}) {
  const trimmed = String(url ?? "").trim();
  if (!trimmed) return "";
  const compact = trimmed.replace(/[\u0000-\u0020]+/g, "");
  if (!compact) return "";
  if (compact.startsWith("#")) return trimmed;
  if (compact.startsWith("//")) return "";
  const schemeMatch = compact.match(/^([a-zA-Z][a-zA-Z0-9+.-]*:)/);
  if (schemeMatch) {
    return ALLOWED_SCHEMES.has(schemeMatch[1].toLowerCase()) ? trimmed : "";
  }
  return allowRelative ? trimmed : "";
}

function normalizeAlign(align) {
  return align === "left" || align === "center" || align === "right" ? align : null;
}

function cloneMarks(marks) {
  return marks.map((m) => (m.attrs ? { type: m.type, attrs: { ...m.attrs } } : { type: m.type }));
}

function makeTextNode(text, marks = []) {
  if (!text) return null;
  const node = { type: "text", text };
  if (marks.length > 0) {
    node.marks = cloneMarks(marks);
  }
  return node;
}

function parseTextWithWikiLinks(rawText, marks) {
  const out = [];
  const text = String(rawText ?? "");
  if (!text) return out;
  WIKILINK_RE.lastIndex = 0;
  let lastIndex = 0;
  let match;
  while ((match = WIKILINK_RE.exec(text)) !== null) {
    if (match.index > lastIndex) {
      const before = makeTextNode(text.slice(lastIndex, match.index), marks);
      if (before) out.push(before);
    }
    const target = (match[1] || "").trim();
    const label = (match[2] || "").trim();
    if (target) {
      const wikiNode = {
        type: "wikiLink",
        attrs: { target, label },
      };
      if (marks.length > 0) {
        wikiNode.marks = cloneMarks(marks);
      }
      out.push(wikiNode);
    } else {
      const literal = makeTextNode(match[0], marks);
      if (literal) out.push(literal);
    }
    lastIndex = match.index + match[0].length;
  }
  if (lastIndex < text.length) {
    const rest = makeTextNode(text.slice(lastIndex), marks);
    if (rest) out.push(rest);
  }
  return out;
}

function addMark(marks, nextMark) {
  if (marks.some((m) => m.type === nextMark.type)) {
    return marks;
  }
  return [...marks, nextMark];
}

function convertInlineNodes(mdastNodes, marks = []) {
  const out = [];
  for (const node of mdastNodes || []) {
    if (!node) continue;
    switch (node.type) {
      case "text":
        out.push(...parseTextWithWikiLinks(node.value, marks));
        break;
      case "strong":
        out.push(...convertInlineNodes(node.children, addMark(marks, { type: "bold" })));
        break;
      case "emphasis":
        out.push(...convertInlineNodes(node.children, addMark(marks, { type: "italic" })));
        break;
      case "delete":
        out.push(...convertInlineNodes(node.children, addMark(marks, { type: "strike" })));
        break;
      case "link": {
        const href = safeUrl(node.url);
        const nextMarks = href ? addMark(marks, { type: "link", attrs: { href } }) : marks;
        out.push(...convertInlineNodes(node.children, nextMarks));
        break;
      }
      case "inlineCode": {
        // @tiptap/extension-code sets excludes: "_" so code mark must stand alone.
        const codeNode = makeTextNode(node.value, [{ type: "code" }]);
        if (codeNode) out.push(codeNode);
        break;
      }
      case "break":
        out.push({ type: "hardBreak" });
        break;
      case "image":
        out.push({
          type: "wikiImage",
          attrs: {
            src: safeUrl(node.url) || "",
            alt: node.alt || "",
            title: node.title || null,
          },
        });
        break;
      case "html": {
        const val = String(node.value ?? "");
        if (/^<br\s*\/?>$/i.test(val.trim())) {
          out.push({ type: "hardBreak" });
        } else {
          const textNode = makeTextNode(val, marks);
          if (textNode) out.push(textNode);
        }
        break;
      }
      default:
        if (Array.isArray(node.children)) {
          out.push(...convertInlineNodes(node.children, marks));
        } else if (typeof node.value === "string") {
          const textNode = makeTextNode(node.value, marks);
          if (textNode) out.push(textNode);
        }
        break;
    }
  }
  return out;
}

function makeParagraph(inlineContent) {
  if (inlineContent && inlineContent.length > 0) {
    return { type: "paragraph", content: inlineContent };
  }
  return { type: "paragraph" };
}

function extractMdastText(nodes) {
  let out = "";
  for (const node of nodes || []) {
    if (!node) continue;
    if (typeof node.value === "string") out += node.value;
    else if (Array.isArray(node.children)) out += extractMdastText(node.children);
  }
  return out;
}

function convertListItemChildren(mdastChildren) {
  const blocks = convertBlockNodes(mdastChildren || []);
  if (blocks.length === 0) {
    return [{ type: "paragraph" }];
  }
  if (blocks[0].type !== "paragraph") {
    return [{ type: "paragraph" }, ...blocks];
  }
  return blocks;
}

function convertListNode(node) {
  const items = node.children || [];
  if (node.ordered) {
    const orderedItems = items.map((item) => ({
      type: "listItem",
      content: convertListItemChildren(item.children),
    }));
    return [
      {
        type: "orderedList",
        attrs: { start: Number.isFinite(node.start) && node.start > 0 ? node.start : 1 },
        content: orderedItems.length > 0 ? orderedItems : [{ type: "listItem", content: [{ type: "paragraph" }] }],
      },
    ];
  }

  // Group contiguous task vs bullet items so every list node satisfies ProseMirror's schema.
  const groups = [];
  for (const item of items) {
    const isTask = typeof item.checked === "boolean";
    const last = groups[groups.length - 1];
    if (!last || last.isTask !== isTask) {
      groups.push({ isTask, items: [item] });
    } else {
      last.items.push(item);
    }
  }
  if (groups.length === 0) {
    return [{ type: "bulletList", content: [{ type: "listItem", content: [{ type: "paragraph" }] }] }];
  }
  return groups.map((group) => {
    if (group.isTask) {
      return {
        type: "taskList",
        content: group.items.map((item) => ({
          type: "taskItem",
          attrs: { checked: Boolean(item.checked) },
          content: convertListItemChildren(item.children),
        })),
      };
    }
    return {
      type: "bulletList",
      content: group.items.map((item) => ({
        type: "listItem",
        content: convertListItemChildren(item.children),
      })),
    };
  });
}

function convertTableNode(node) {
  const aligns = Array.isArray(node.align) ? node.align : [];
  const rawRows = Array.isArray(node.children) ? node.children : [];
  const colCount = Math.max(
    1,
    aligns.length,
    ...rawRows.map((row) => (Array.isArray(row.children) ? row.children.length : 0)),
  );
  const rows = rawRows.map((row, rowIdx) => {
    const cellType = rowIdx === 0 ? "tableHeader" : "tableCell";
    const rawCells = Array.isArray(row.children) ? row.children : [];
    const cells = [];
    for (let colIdx = 0; colIdx < colCount; colIdx++) {
      const cell = rawCells[colIdx];
      const inline = cell ? convertInlineNodes(cell.children || []) : [];
      cells.push({
        type: cellType,
        attrs: {
          colspan: 1,
          rowspan: 1,
          colwidth: null,
          align: normalizeAlign(aligns[colIdx]),
        },
        content: [makeParagraph(inline)],
      });
    }
    return { type: "tableRow", content: cells };
  });
  if (rows.length === 0) {
    rows.push({
      type: "tableRow",
      content: [
        {
          type: "tableHeader",
          attrs: { colspan: 1, rowspan: 1, colwidth: null, align: null },
          content: [{ type: "paragraph" }],
        },
      ],
    });
  }
  return { type: "table", content: rows };
}

function convertBlockNodes(mdastNodes) {
  const out = [];
  for (const node of mdastNodes || []) {
    if (!node) continue;
    switch (node.type) {
      case "heading": {
        const level = Math.min(6, Math.max(1, node.depth || 1));
        const inline = convertInlineNodes(node.children || []);
        const heading = { type: "heading", attrs: { level } };
        if (inline.length > 0) heading.content = inline;
        out.push(heading);
        break;
      }
      case "paragraph": {
        if (
          Array.isArray(node.children) &&
          node.children.length === 1 &&
          node.children[0]?.type === "link"
        ) {
          const href = safeUrl(node.children[0].url);
          if (href.startsWith("t3-asset://")) {
            out.push({
              type: "wikiAttachment",
              attrs: {
                src: href,
                label: extractMdastText(node.children[0].children) || "",
              },
            });
            break;
          }
        }
        out.push(makeParagraph(convertInlineNodes(node.children || [])));
        break;
      }
      case "blockquote": {
        const blocks = convertBlockNodes(node.children || []);
        out.push({
          type: "blockquote",
          content: blocks.length > 0 ? blocks : [{ type: "paragraph" }],
        });
        break;
      }
      case "list":
        out.push(...convertListNode(node));
        break;
      case "code": {
        const value = String(node.value ?? "");
        const lang = String(node.lang || "").trim().toLowerCase();
        if (lang === "t3-widget") {
          out.push({
            type: "t3Widget",
            attrs: { spec: value || "{}" },
          });
          break;
        }
        const block = {
          type: "codeBlock",
          attrs: { language: node.lang || null },
        };
        if (value) {
          block.content = [{ type: "text", text: value }];
        }
        out.push(block);
        break;
      }
      case "thematicBreak":
        out.push({ type: "horizontalRule" });
        break;
      case "table":
        out.push(convertTableNode(node));
        break;
      case "html": {
        const value = String(node.value ?? "");
        const block = { type: "htmlBlock" };
        if (value) {
          block.content = [{ type: "text", text: value }];
        }
        out.push(block);
        break;
      }
      default:
        if (Array.isArray(node.children)) {
          out.push(...convertBlockNodes(node.children));
        }
        break;
    }
  }
  return out;
}

export function markdownToTiptap(markdown) {
  const normalized = String(markdown ?? "").replace(/\r\n/g, "\n");
  if (!normalized.trim()) {
    return { type: "doc", content: [{ type: "paragraph" }] };
  }
  const tree = markdownParser.parse(normalized);
  const content = convertBlockNodes(tree.children || []);
  return {
    type: "doc",
    content: content.length > 0 ? content : [{ type: "paragraph" }],
  };
}

function makeWikiLinkSentinelFactory(docJson) {
  const serialized = JSON.stringify(docJson ?? {});
  let nonce = "9741";
  while (serialized.includes(`T3WIKILINK${nonce}`)) {
    nonce += "7";
  }
  const replacements = [];
  return {
    register(target, label) {
      const cleanTarget = String(target ?? "").trim();
      const cleanLabel = String(label ?? "").trim();
      const token = `T3WIKILINK${nonce}IDX${replacements.length}END`;
      const markdown =
        cleanLabel && cleanLabel !== cleanTarget
          ? `[[${cleanTarget}|${cleanLabel}]]`
          : `[[${cleanTarget}]]`;
      replacements.push([token, markdown]);
      return token;
    },
    restore(markdown) {
      let out = markdown;
      for (const [token, value] of replacements) {
        out = out.split(token).join(value);
      }
      return out;
    },
  };
}

function getMark(marks, type) {
  return (marks || []).find((m) => m.type === type) || null;
}

function markKey(marks, type) {
  const mark = getMark(marks, type);
  if (!mark) return null;
  if (type === "link") {
    const href = safeUrl(mark.attrs?.href || "");
    return href ? `link:${href}` : null;
  }
  return type;
}

function convertInlineItemToLeaf(item, sentinels) {
  const node = item.node;
  if (node.type === "text") {
    if (getMark(node.marks, "code")) {
      return { type: "inlineCode", value: node.text || "" };
    }
    return { type: "text", value: node.text || "" };
  }
  if (node.type === "wikiLink") {
    return {
      type: "text",
      value: sentinels.register(node.attrs?.target || "", node.attrs?.label || ""),
    };
  }
  if (node.type === "hardBreak") {
    return { type: "break" };
  }
  if (node.type === "wikiImage") {
    const src = safeUrl(node.attrs?.src || "");
    if (!src) return { type: "text", value: node.attrs?.alt || "" };
    const img = {
      type: "image",
      url: src,
      alt: node.attrs?.alt || "",
    };
    if (node.attrs?.title) img.title = node.attrs.title;
    return img;
  }
  return { type: "text", value: node.text || "" };
}

function serializeInlineSlice(items, depth, sentinels) {
  if (items.length === 0) return [];
  if (depth >= MARK_PRIORITY.length) {
    return items.map((item) => convertInlineItemToLeaf(item, sentinels));
  }
  const markType = MARK_PRIORITY[depth];
  const out = [];
  let i = 0;
  while (i < items.length) {
    const key = items[i].isCode ? null : markKey(items[i].marks, markType);
    let j = i + 1;
    while (j < items.length) {
      const nextKey = items[j].isCode ? null : markKey(items[j].marks, markType);
      if (nextKey !== key) break;
      j++;
    }
    const slice = items.slice(i, j);
    if (!key) {
      out.push(...serializeInlineSlice(slice, depth + 1, sentinels));
    } else {
      const children = serializeInlineSlice(slice, depth + 1, sentinels);
      if (markType === "link") {
        const href = safeUrl(getMark(slice[0].marks, "link")?.attrs?.href || "");
        out.push({ type: "link", url: href, children });
      } else if (markType === "strike") {
        out.push({ type: "delete", children });
      } else if (markType === "bold") {
        out.push({ type: "strong", children });
      } else if (markType === "italic") {
        out.push({ type: "emphasis", children });
      }
    }
    i = j;
  }
  return out;
}

function serializeInlineNodes(nodes, sentinels) {
  const items = [];
  for (const node of nodes || []) {
    if (!node) continue;
    if (node.type === "text" && !node.text) continue;
    const marks = Array.isArray(node.marks) ? node.marks : [];
    const isCode = node.type === "text" && Boolean(getMark(marks, "code"));
    items.push({ node, marks, isCode });
  }
  return serializeInlineSlice(items, 0, sentinels);
}

function extractPlainText(nodes) {
  let out = "";
  for (const node of nodes || []) {
    if (!node) continue;
    if (node.type === "text") out += node.text || "";
    else if (node.type === "wikiLink") {
      const label = String(node.attrs?.label || "").trim();
      const target = String(node.attrs?.target || "").trim();
      out += label || target.split("#")[0] || target;
    } else if (node.type === "hardBreak") out += " ";
    else if (Array.isArray(node.content)) out += extractPlainText(node.content);
  }
  return out;
}

function serializeCellPhrasing(cellNode, sentinels) {
  const blocks = Array.isArray(cellNode?.content) ? cellNode.content : [];
  const out = [];
  blocks.forEach((block, idx) => {
    if (idx > 0 && out.length > 0) {
      out.push({ type: "break" });
    }
    if (block.type === "paragraph" || block.type === "heading") {
      out.push(...serializeInlineNodes(block.content || [], sentinels));
    } else if (block.type === "codeBlock") {
      out.push({ type: "inlineCode", value: extractPlainText(block.content || []) });
    } else {
      const text = extractPlainText(block.content || []);
      if (text) out.push({ type: "text", value: text });
    }
  });
  return out;
}

function serializeBlockNodes(nodes, sentinels) {
  const out = [];
  for (const node of nodes || []) {
    if (!node) continue;
    switch (node.type) {
      case "heading":
        out.push({
          type: "heading",
          depth: Math.min(6, Math.max(1, node.attrs?.level || 1)),
          children: serializeInlineNodes(node.content || [], sentinels),
        });
        break;
      case "paragraph":
        out.push({
          type: "paragraph",
          children: serializeInlineNodes(node.content || [], sentinels),
        });
        break;
      case "blockquote":
        out.push({
          type: "blockquote",
          children: serializeBlockNodes(node.content || [], sentinels),
        });
        break;
      case "bulletList":
        out.push({
          type: "list",
          ordered: false,
          spread: false,
          children: (node.content || []).map((item) => ({
            type: "listItem",
            spread: false,
            children: serializeBlockNodes(item.content || [], sentinels),
          })),
        });
        break;
      case "taskList":
        out.push({
          type: "list",
          ordered: false,
          spread: false,
          children: (node.content || []).map((item) => ({
            type: "listItem",
            spread: false,
            checked: Boolean(item.attrs?.checked),
            children: serializeBlockNodes(item.content || [], sentinels),
          })),
        });
        break;
      case "orderedList":
        out.push({
          type: "list",
          ordered: true,
          start: Number.isFinite(node.attrs?.start) && node.attrs.start > 0 ? node.attrs.start : 1,
          spread: false,
          children: (node.content || []).map((item) => ({
            type: "listItem",
            spread: false,
            children: serializeBlockNodes(item.content || [], sentinels),
          })),
        });
        break;
      case "wikiAttachment": {
        const src = safeUrl(node.attrs?.src || "");
        if (!src) break;
        const label = String(node.attrs?.label || "").trim() || src.replace(/^t3-asset:\/\//, "");
        out.push({
          type: "paragraph",
          children: [{ type: "link", url: src, children: [{ type: "text", value: label }] }],
        });
        break;
      }
      case "t3Widget":
        out.push({
          type: "code",
          lang: "t3-widget",
          value: String(node.attrs?.spec ?? "{}"),
        });
        break;
      case "codeBlock":
        out.push({
          type: "code",
          lang: node.attrs?.language || null,
          value: extractPlainText(node.content || []),
        });
        break;
      case "horizontalRule":
        out.push({ type: "thematicBreak" });
        break;
      case "table": {
        const rawRows = Array.isArray(node.content) ? node.content : [];
        const colCount = Math.max(
          1,
          ...rawRows.map((row) => (Array.isArray(row.content) ? row.content.length : 0)),
        );
        const firstRowCells = Array.isArray(rawRows[0]?.content) ? rawRows[0].content : [];
        const align = Array.from({ length: colCount }, (_, colIdx) =>
          normalizeAlign(firstRowCells[colIdx]?.attrs?.align),
        );
        const children = rawRows.map((row) => {
          const rawCells = Array.isArray(row.content) ? row.content : [];
          return {
            type: "tableRow",
            children: Array.from({ length: colCount }, (_, colIdx) => ({
              type: "tableCell",
              children: rawCells[colIdx] ? serializeCellPhrasing(rawCells[colIdx], sentinels) : [],
            })),
          };
        });
        out.push({ type: "table", align, children });
        break;
      }
      case "htmlBlock":
        out.push({
          type: "html",
          value: extractPlainText(node.content || []),
        });
        break;
      default:
        break;
    }
  }
  return out;
}

export function tiptapToMarkdown(docJson) {
  const sentinels = makeWikiLinkSentinelFactory(docJson);
  const children = serializeBlockNodes(docJson?.content || [], sentinels);
  const root = { type: "root", children };
  const raw = markdownStringifier.stringify(root);
  const restored = sentinels.restore(raw);
  const trimmedEnd = restored.replace(/\n{2,}$/, "\n").replace(/[ \t]+$/, "");
  if (!trimmedEnd.trim()) return "";
  return trimmedEnd.endsWith("\n") ? trimmedEnd : `${trimmedEnd}\n`;
}

export function extractHeadingsFromDoc(docJson) {
  const headings = [];
  function walk(node) {
    if (!node) return;
    if (node.type === "heading") {
      const level = Math.min(6, Math.max(1, node.attrs?.level || 1));
      const text = extractPlainText(node.content || []).trim();
      headings.push({
        level,
        text,
        slug: slugifyHeading(text),
        index: headings.length,
      });
      return;
    }
    if (Array.isArray(node.content)) {
      for (const child of node.content) {
        walk(child);
      }
    }
  }
  walk(docJson);
  return headings;
}
