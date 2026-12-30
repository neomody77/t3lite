import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const DEFAULT_PROJECT_SUBDIRS = ["docs", "wiki"];
const IGNORED_DIRS = new Set([".git", "node_modules", ".next", "dist", "build", ".t3lite"]);
const MAX_SCAN_FILES = 2000;
const MAX_FILE_BYTES = 2 * 1024 * 1024;

function expandHome(input) {
  if (!input || typeof input !== "string") return "";
  const trimmed = input.trim();
  if (trimmed === "~") return os.homedir();
  if (trimmed.startsWith("~/")) return path.join(os.homedir(), trimmed.slice(2));
  return trimmed;
}

export function loadContext(env = process.env) {
  let ctx = {};
  const ctxFile = env.T3LITE_PLUGIN_CONTEXT_WIKI || env.T3LITE_PLUGIN_CONTEXT_FILE;
  if (ctxFile) {
    try {
      const raw = fs.readFileSync(ctxFile, "utf8");
      const parsed = JSON.parse(raw);
      if (parsed && typeof parsed === "object") ctx = parsed;
    } catch {
      // Fall back to defaults when context file is missing or unreadable.
    }
  }
  const cfg = ctx.config && typeof ctx.config === "object" ? ctx.config : {};
  const rootDirRaw = env.T3LITE_WIKI_ROOT || (typeof cfg.rootDir === "string" ? cfg.rootDir : "");
  const rootDir = path.resolve(
    expandHome(rootDirRaw) || path.join(os.homedir(), ".local", "share", "t3lite", "wiki"),
  );
  const includeProjectDocs =
    typeof cfg.includeProjectDocs === "boolean" ? cfg.includeProjectDocs : true;
  const projectSubdirs = Array.isArray(cfg.projectSubdirs)
    ? cfg.projectSubdirs
        .map((s) => (typeof s === "string" ? s.trim().replace(/^\/+|\/+$/g, "") : ""))
        .filter((s) => s && !s.includes("..") && !s.includes("\0"))
    : DEFAULT_PROJECT_SUBDIRS;
  const projects = Array.isArray(ctx.projects) ? ctx.projects : [];
  return {
    rootDir,
    includeProjectDocs,
    projectSubdirs: projectSubdirs.length > 0 ? projectSubdirs : DEFAULT_PROJECT_SUBDIRS,
    projects,
    threadId: typeof env.T3LITE_THREAD_ID === "string" ? env.T3LITE_THREAD_ID.trim() : "",
  };
}

function ensureGlobalSeeded(rootDir) {
  fs.mkdirSync(rootDir, { recursive: true });
  const existing = fs.readdirSync(rootDir).filter((name) => !name.startsWith("."));
  if (existing.length > 0) return;
  const welcomePath = path.join(rootDir, "Welcome.md");
  const now = new Date().toISOString();
  const content = [
    "---",
    "title: Welcome to Wiki",
    "tags: [getting-started, wiki]",
    `updatedAt: ${now}`,
    "---",
    "",
    "# Welcome to t3lite Wiki",
    "",
    "This is your local Markdown knowledge base. Both **you** and **agents** can read and write pages here.",
    "",
    "## Saving conclusions from a session",
    "",
    "Whenever a conversation reaches a decision or you are about to archive a session, just ask the agent:",
    "",
    "> Summarize the final conclusion and key numbers from this session into Wiki under `notes/topic-name.md` with tags.",
    "",
    "The agent uses the injected `t3lite_wiki` MCP tools (`wiki_list`, `wiki_search`, `wiki_read`, `wiki_write`, `wiki_append`, `wiki_delete`) and automatically records `sourceThreadId` so you can jump back to the original session.",
    "",
    "## Useful tips",
    "",
    "- Link between pages using `[[Welcome]]` or `[[folder/page]]`.",
    "- Start a new thread directly from any page using **Start thread**.",
    "- Keep project-specific specs inside your project's `docs/` or `wiki/` folder to browse and search them here too.",
    "",
  ].join("\n");
  fs.writeFileSync(welcomePath, content, "utf8");
}

function realOrAbs(p) {
  try {
    return fs.realpathSync(p);
  } catch {
    return path.resolve(p);
  }
}

function isInsideRoot(root, candidate) {
  const rel = path.relative(root, candidate);
  return rel === "" || (!rel.startsWith("..") && !path.isAbsolute(rel));
}

function normalizeDocPath(rawPath, { requireMarkdown = true } = {}) {
  if (typeof rawPath !== "string") {
    throw new Error("path must be a string");
  }
  const normalized = rawPath.replace(/\\/g, "/").trim().replace(/^\/+/, "");
  if (!normalized || normalized.includes("\0")) {
    throw new Error("invalid path");
  }
  const segments = normalized.split("/").filter(Boolean);
  if (segments.length === 0 || segments.some((s) => s === "." || s === "..")) {
    throw new Error("path must not contain '..' or '.' segments");
  }
  let clean = segments.join("/");
  if (requireMarkdown && !/\.(md|markdown)$/i.test(clean)) {
    clean += ".md";
  }
  return clean;
}

function resolveSafeFile(rootDir, relPath, { requireMarkdown = true, mustExist = false } = {}) {
  const cleanRel = normalizeDocPath(relPath, { requireMarkdown });
  const rootAbs = realOrAbs(rootDir);
  const full = path.resolve(rootAbs, cleanRel);
  if (!isInsideRoot(rootAbs, full)) {
    throw new Error("path escapes wiki root");
  }
  // Verify the deepest existing ancestor does not symlink outside root.
  let probe = full;
  while (!fs.existsSync(probe)) {
    const parent = path.dirname(probe);
    if (parent === probe) break;
    probe = parent;
  }
  if (fs.existsSync(probe)) {
    const realProbe = realOrAbs(probe);
    if (!isInsideRoot(rootAbs, realProbe)) {
      throw new Error("path escapes wiki root via symlink");
    }
  }
  if (mustExist && !fs.existsSync(full)) {
    throw new Error(`page not found: ${cleanRel}`);
  }
  return { relPath: cleanRel, fullPath: full };
}

export function listSpaces(env = process.env) {
  const ctx = loadContext(env);
  ensureGlobalSeeded(ctx.rootDir);
  const spaces = [
    {
      id: "global",
      label: "Global Wiki",
      kind: "global",
      rootDir: ctx.rootDir,
      writable: true,
    },
  ];
  if (ctx.includeProjectDocs) {
    for (const proj of ctx.projects) {
      if (!proj || !proj.id || !proj.workspaceRoot) continue;
      const wsRoot = path.resolve(proj.workspaceRoot);
      if (!fs.existsSync(wsRoot)) continue;
      for (const subdir of ctx.projectSubdirs) {
        const docDir = path.resolve(wsRoot, subdir);
        if (!isInsideRoot(realOrAbs(wsRoot), realOrAbs(docDir))) continue;
        try {
          const stat = fs.statSync(docDir);
          if (!stat.isDirectory()) continue;
        } catch {
          continue;
        }
        const title = proj.title || path.basename(wsRoot);
        spaces.push({
          id: `project:${proj.id}:${subdir}`,
          label: `${title} / ${subdir}`,
          kind: "project",
          projectId: proj.id,
          projectTitle: title,
          subdir,
          rootDir: docDir,
          writable: true,
        });
      }
    }
  }
  return spaces;
}

function getSpace(spaceId = "global", env = process.env) {
  const id = typeof spaceId === "string" && spaceId.trim() ? spaceId.trim() : "global";
  const spaces = listSpaces(env);
  const found = spaces.find((s) => s.id === id);
  if (!found) throw new Error(`unknown wiki space: ${id}`);
  return found;
}

export function parseFrontmatter(raw) {
  const text = typeof raw === "string" ? raw : "";
  const match = text.match(/^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/);
  if (!match) {
    return { frontmatter: {}, content: text };
  }
  const block = match[1];
  const content = text.slice(match[0].length);
  const frontmatter = {};
  const lines = block.split(/\r?\n/);
  let currentListKey = null;
  for (const line of lines) {
    const listItem = line.match(/^\s*-\s+(.*)$/);
    if (listItem && currentListKey) {
      if (!Array.isArray(frontmatter[currentListKey])) frontmatter[currentListKey] = [];
      frontmatter[currentListKey].push(unquoteYaml(listItem[1].trim()));
      continue;
    }
    const kv = line.match(/^([A-Za-z0-9_-]+):\s*(.*)$/);
    if (!kv) {
      currentListKey = null;
      continue;
    }
    const key = kv[1];
    const valueRaw = kv[2].trim();
    if (valueRaw === "") {
      frontmatter[key] = [];
      currentListKey = key;
    } else if (valueRaw.startsWith("[") && valueRaw.endsWith("]")) {
      const inner = valueRaw.slice(1, -1).trim();
      frontmatter[key] = inner
        ? inner
            .split(",")
            .map((part) => unquoteYaml(part.trim()))
            .filter(Boolean)
        : [];
      currentListKey = null;
    } else {
      frontmatter[key] = unquoteYaml(valueRaw);
      currentListKey = null;
    }
  }
  return { frontmatter, content };
}

function unquoteYaml(v) {
  if ((v.startsWith('"') && v.endsWith('"')) || (v.startsWith("'") && v.endsWith("'"))) {
    return v.slice(1, -1);
  }
  return v;
}

function formatYamlScalar(v) {
  const s = String(v);
  if (/[:#\[\]{},&*!|>'"%@`]|^\s|\s$/.test(s) || s === "") {
    return JSON.stringify(s);
  }
  return s;
}

export function serializeFrontmatter(frontmatter, content) {
  const entries = Object.entries(frontmatter || {}).filter(
    ([, v]) => v !== undefined && v !== null && !(Array.isArray(v) && v.length === 0) && v !== "",
  );
  if (entries.length === 0) {
    return content;
  }
  const lines = ["---"];
  for (const [k, v] of entries) {
    if (Array.isArray(v)) {
      lines.push(`${k}: [${v.map(formatYamlScalar).join(", ")}]`);
    } else {
      lines.push(`${k}: ${formatYamlScalar(v)}`);
    }
  }
  lines.push("---", "");
  return lines.join("\n") + content.replace(/^\r?\n/, "");
}

function extractTitle(relPath, frontmatter, content) {
  if (typeof frontmatter.title === "string" && frontmatter.title.trim()) {
    return frontmatter.title.trim();
  }
  const h1 = content.match(/^#\s+(.+?)\s*$/m);
  if (h1) return h1[1].trim();
  return path.basename(relPath).replace(/\.(md|markdown)$/i, "");
}

function extractTags(frontmatter) {
  const raw = frontmatter.tags;
  if (Array.isArray(raw)) {
    return [...new Set(raw.map((t) => String(t).trim()).filter(Boolean))];
  }
  if (typeof raw === "string" && raw.trim()) {
    return [
      ...new Set(
        raw
          .split(",")
          .map((t) => t.trim())
          .filter(Boolean),
      ),
    ];
  }
  return [];
}

function extractHeadings(content) {
  const headings = [];
  let inCode = false;
  for (const line of content.split(/\r?\n/)) {
    if (/^```/.test(line.trim())) {
      inCode = !inCode;
      continue;
    }
    if (inCode) continue;
    const m = line.match(/^(#{1,6})\s+(.+?)\s*$/);
    if (!m) continue;
    const text = m[2].trim();
    const slug = text
      .toLowerCase()
      .replace(/[^\p{L}\p{N}\s_-]+/gu, "")
      .trim()
      .replace(/\s+/g, "-");
    headings.push({ level: m[1].length, text, slug });
  }
  return headings;
}

function extractWikiLinks(content) {
  const links = [];
  const seen = new Set();
  const re = /\[\[([^\]|#]+)(?:#[^\]|]*)?(?:\|([^\]]+))?\]\]/g;
  let m;
  while ((m = re.exec(content)) !== null) {
    const target = m[1].trim();
    if (!target || seen.has(target)) continue;
    seen.add(target);
    links.push({ target, label: (m[2] || target).trim() });
  }
  return links;
}

function walkMarkdownFiles(rootDir) {
  const results = [];
  const rootReal = realOrAbs(rootDir);
  const visit = (dir) => {
    if (results.length >= MAX_SCAN_FILES) return;
    let entries;
    try {
      entries = fs.readdirSync(dir, { withFileTypes: true });
    } catch {
      return;
    }
    entries.sort((a, b) => a.name.localeCompare(b.name));
    for (const entry of entries) {
      if (results.length >= MAX_SCAN_FILES) return;
      if (entry.name.startsWith(".")) continue;
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        if (IGNORED_DIRS.has(entry.name)) continue;
        visit(full);
      } else if (entry.isFile() && /\.(md|markdown)$/i.test(entry.name)) {
        const real = realOrAbs(full);
        if (!isInsideRoot(rootReal, real)) continue;
        let stat;
        try {
          stat = fs.statSync(full);
        } catch {
          continue;
        }
        if (stat.size > MAX_FILE_BYTES) continue;
        const rel = path.relative(rootReal, real).replace(/\\/g, "/");
        results.push({ relPath: rel, fullPath: real, mtimeMs: stat.mtimeMs, size: stat.size });
      }
    }
  };
  visit(rootReal);
  return results;
}

function readPageMeta(space, file) {
  let raw = "";
  try {
    raw = fs.readFileSync(file.fullPath, "utf8");
  } catch {
    return null;
  }
  const { frontmatter, content } = parseFrontmatter(raw);
  const title = extractTitle(file.relPath, frontmatter, content);
  const tags = extractTags(frontmatter);
  const updatedAt =
    typeof frontmatter.updatedAt === "string" && frontmatter.updatedAt.trim()
      ? frontmatter.updatedAt.trim()
      : new Date(file.mtimeMs).toISOString();
  return {
    space: space.id,
    spaceLabel: space.label,
    path: file.relPath,
    title,
    tags,
    updatedAt,
    sourceThreadId:
      typeof frontmatter.sourceThreadId === "string" ? frontmatter.sourceThreadId.trim() : undefined,
    sourceProject:
      typeof frontmatter.sourceProject === "string" ? frontmatter.sourceProject.trim() : undefined,
    size: file.size,
  };
}

function buildTree(pages) {
  const root = { type: "folder", name: "", path: "", children: [] };
  const folderMap = new Map([["", root]]);
  const ensureFolder = (folderPath) => {
    if (folderMap.has(folderPath)) return folderMap.get(folderPath);
    const parts = folderPath.split("/");
    const name = parts[parts.length - 1];
    const parentPath = parts.slice(0, -1).join("/");
    const parent = ensureFolder(parentPath);
    const node = { type: "folder", name, path: folderPath, children: [] };
    parent.children.push(node);
    folderMap.set(folderPath, node);
    return node;
  };
  for (const page of pages) {
    const parts = page.path.split("/");
    const folderPath = parts.slice(0, -1).join("/");
    const parent = ensureFolder(folderPath);
    parent.children.push({
      type: "page",
      name: parts[parts.length - 1],
      ...page,
    });
  }
  const sortNode = (node) => {
    if (node.type !== "folder") return;
    node.children.sort((a, b) => {
      if (a.type !== b.type) return a.type === "folder" ? -1 : 1;
      return (a.title || a.name).localeCompare(b.title || b.name);
    });
    for (const child of node.children) sortNode(child);
  };
  sortNode(root);
  return root.children;
}

export function tree(params = {}, env = process.env) {
  const spaces = listSpaces(env);
  const targetSpace = params.space ? getSpace(params.space, env) : spaces[0];
  const files = walkMarkdownFiles(targetSpace.rootDir);
  const pages = files.map((f) => readPageMeta(targetSpace, f)).filter(Boolean);
  const tags = new Map();
  for (const page of pages) {
    for (const tag of page.tags) {
      tags.set(tag, (tags.get(tag) || 0) + 1);
    }
  }
  return {
    spaces: spaces.map(({ id, label, kind, projectId, projectTitle, subdir, writable }) => ({
      id,
      label,
      kind,
      projectId,
      projectTitle,
      subdir,
      writable,
    })),
    activeSpace: targetSpace.id,
    pages,
    tree: buildTree(pages),
    tags: [...tags.entries()]
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .map(([tag, count]) => ({ tag, count })),
  };
}

export function listPages(params = {}, env = process.env) {
  const spaces = params.space ? [getSpace(params.space, env)] : listSpaces(env);
  const prefix = typeof params.prefix === "string" ? params.prefix.replace(/^\/+/, "") : "";
  const tagFilter = typeof params.tag === "string" ? params.tag.trim().toLowerCase() : "";
  const pages = [];
  for (const space of spaces) {
    const files = walkMarkdownFiles(space.rootDir);
    for (const f of files) {
      if (prefix && !f.relPath.startsWith(prefix)) continue;
      const meta = readPageMeta(space, f);
      if (!meta) continue;
      if (tagFilter && !meta.tags.some((t) => t.toLowerCase() === tagFilter)) continue;
      pages.push(meta);
    }
  }
  pages.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
  return { spaces: spaces.map((s) => ({ id: s.id, label: s.label, kind: s.kind })), pages };
}

function parseWikiUri(input) {
  if (typeof input !== "string") return null;
  let candidate = input.trim();
  if (candidate.startsWith("<") && candidate.endsWith(">")) {
    candidate = candidate.slice(1, -1).trim();
  }
  const prefix = "t3-wiki://";
  if (!candidate.startsWith(prefix)) return null;
  const rest = candidate.slice(prefix.length);
  const slash = rest.indexOf("/");
  if (slash <= 0 || slash === rest.length - 1) return null;
  let space;
  try {
    space = decodeURIComponent(rest.slice(0, slash));
  } catch {
    return null;
  }
  if (!space || space.includes("\0") || space.includes("/") || space.includes("\\")) return null;
  const segments = [];
  for (const raw of rest.slice(slash + 1).split("/")) {
    if (!raw) return null;
    let decoded;
    try {
      decoded = decodeURIComponent(raw);
    } catch {
      return null;
    }
    if (!decoded || decoded === "." || decoded === ".." || decoded.includes("\0") || decoded.includes("/") || decoded.includes("\\")) {
      return null;
    }
    segments.push(decoded);
  }
  return segments.length > 0 ? { space, path: segments.join("/") } : null;
}

export function readPage(params = {}, env = process.env) {
  const rawPath = typeof params.path === "string" ? params.path.trim() : params.path;
  const parsedUri = typeof rawPath === "string" && rawPath.startsWith("t3-wiki://") ? parseWikiUri(rawPath) : null;
  const space = getSpace(parsedUri ? parsedUri.space : params.space, env);
  const { relPath, fullPath } = resolveSafeFile(space.rootDir, parsedUri ? parsedUri.path : params.path, {
    requireMarkdown: true,
    mustExist: true,
  });
  const stat = fs.statSync(fullPath);
  if (stat.size > MAX_FILE_BYTES) {
    throw new Error("file is too large to display");
  }
  const raw = fs.readFileSync(fullPath, "utf8");
  const { frontmatter, content } = parseFrontmatter(raw);
  return {
    space: space.id,
    spaceLabel: space.label,
    path: relPath,
    title: extractTitle(relPath, frontmatter, content),
    tags: extractTags(frontmatter),
    updatedAt:
      typeof frontmatter.updatedAt === "string" && frontmatter.updatedAt.trim()
        ? frontmatter.updatedAt.trim()
        : new Date(stat.mtimeMs).toISOString(),
    sourceThreadId:
      typeof frontmatter.sourceThreadId === "string" ? frontmatter.sourceThreadId.trim() : undefined,
    sourceProject:
      typeof frontmatter.sourceProject === "string" ? frontmatter.sourceProject.trim() : undefined,
    frontmatter,
    content,
    raw,
    headings: extractHeadings(content),
    links: extractWikiLinks(content),
  };
}

function atomicWrite(fullPath, data) {
  fs.mkdirSync(path.dirname(fullPath), { recursive: true });
  const tmp = path.join(
    path.dirname(fullPath),
    `.${path.basename(fullPath)}.${process.pid}.${Date.now()}.tmp`,
  );
  fs.writeFileSync(tmp, data, "utf8");
  fs.renameSync(tmp, fullPath);
}

export function writePage(params = {}, env = process.env) {
  const ctx = loadContext(env);
  const space = getSpace(params.space, env);
  const { relPath, fullPath } = resolveSafeFile(space.rootDir, params.path, {
    requireMarkdown: true,
  });
  const rawContent = typeof params.content === "string" ? params.content : "";
  const parsedExisting = fs.existsSync(fullPath)
    ? parseFrontmatter(fs.readFileSync(fullPath, "utf8")).frontmatter
    : {};
  const parsedIncoming = parseFrontmatter(rawContent);
  const body = parsedIncoming.content;
  const fm = {
    ...(params.preserveFrontmatter !== false ? parsedExisting : {}),
    ...parsedIncoming.frontmatter,
  };
  if (typeof params.title === "string" && params.title.trim()) {
    fm.title = params.title.trim();
  }
  if (Array.isArray(params.tags)) {
    fm.tags = [...new Set(params.tags.map((t) => String(t).trim()).filter(Boolean))];
  } else if (typeof params.tags === "string") {
    fm.tags = [
      ...new Set(
        params.tags
          .split(",")
          .map((t) => t.trim())
          .filter(Boolean),
      ),
    ];
  }
  const sourceThreadId =
    typeof params.sourceThreadId === "string" && params.sourceThreadId.trim()
      ? params.sourceThreadId.trim()
      : ctx.threadId;
  if (sourceThreadId) {
    fm.sourceThreadId = sourceThreadId;
  }
  if (typeof params.sourceProject === "string" && params.sourceProject.trim()) {
    fm.sourceProject = params.sourceProject.trim();
  } else if (space.projectId && !fm.sourceProject) {
    fm.sourceProject = space.projectId;
  }
  fm.updatedAt = new Date().toISOString();
  const output = serializeFrontmatter(fm, body);
  atomicWrite(fullPath, output);
  return readPage({ space: space.id, path: relPath }, env);
}

export function appendPage(params = {}, env = process.env) {
  const space = getSpace(params.space, env);
  const { relPath, fullPath } = resolveSafeFile(space.rootDir, params.path, {
    requireMarkdown: true,
  });
  const sectionText = typeof params.content === "string" ? params.content.trim() : "";
  if (!sectionText) {
    throw new Error("content must not be empty");
  }
  const dateLabel = new Date().toISOString().slice(0, 10);
  const heading =
    typeof params.sectionTitle === "string" && params.sectionTitle.trim()
      ? `## ${params.sectionTitle.trim()} (${dateLabel})`
      : `## Note (${dateLabel})`;
  const exists = fs.existsSync(fullPath);
  const existing = exists ? parseFrontmatter(fs.readFileSync(fullPath, "utf8")) : null;
  const baseBody = existing ? existing.content.trimEnd() : `# ${params.title || path.basename(relPath, path.extname(relPath))}`;
  const nextBody = `${baseBody}\n\n${heading}\n\n${sectionText}\n`;
  const existingTags = existing ? extractTags(existing.frontmatter) : [];
  const incomingTags = Array.isArray(params.tags)
    ? params.tags.map((t) => String(t).trim()).filter(Boolean)
    : [];
  const mergedTags =
    incomingTags.length > 0 ? [...new Set([...existingTags, ...incomingTags])] : existingTags;
  return writePage(
    {
      space: space.id,
      path: relPath,
      title: params.title || existing?.frontmatter?.title,
      tags: mergedTags.length > 0 ? mergedTags : undefined,
      sourceThreadId: params.sourceThreadId,
      content: nextBody,
      preserveFrontmatter: true,
    },
    env,
  );
}

export function deletePage(params = {}, env = process.env) {
  const space = getSpace(params.space, env);
  const { relPath, fullPath } = resolveSafeFile(space.rootDir, params.path, {
    requireMarkdown: true,
    mustExist: true,
  });
  fs.unlinkSync(fullPath);
  return { deleted: true, space: space.id, path: relPath };
}

export function renamePage(params = {}, env = process.env) {
  const space = getSpace(params.space, env);
  const from = resolveSafeFile(space.rootDir, params.fromPath, {
    requireMarkdown: true,
    mustExist: true,
  });
  const to = resolveSafeFile(space.rootDir, params.toPath, { requireMarkdown: true });
  if (fs.existsSync(to.fullPath) && from.fullPath !== to.fullPath) {
    throw new Error(`target page already exists: ${to.relPath}`);
  }
  fs.mkdirSync(path.dirname(to.fullPath), { recursive: true });
  fs.renameSync(from.fullPath, to.fullPath);
  return readPage({ space: space.id, path: to.relPath }, env);
}

export function searchPages(params = {}, env = process.env) {
  let query = typeof params.query === "string" ? params.query.trim().toLowerCase() : "";
  if (/^wiki(?:$|\s|:|\/)/i.test(query)) {
    query = query.replace(/^wiki(?:\s*[:/]\s*|\s+|$)/i, "").trim();
  }
  const tagFilter = typeof params.tag === "string" ? params.tag.trim().toLowerCase() : "";
  const limit = Number.isFinite(params.limit) ? Math.max(1, Math.min(100, params.limit)) : 30;
  const spaces = params.space ? [getSpace(params.space, env)] : listSpaces(env);
  const terms = query.split(/\s+/).filter(Boolean);
  const hits = [];
  for (const space of spaces) {
    const spaceLabelLower = space.label.toLowerCase();
    for (const file of walkMarkdownFiles(space.rootDir)) {
      let raw;
      try {
        raw = fs.readFileSync(file.fullPath, "utf8");
      } catch {
        continue;
      }
      const { frontmatter, content } = parseFrontmatter(raw);
      const title = extractTitle(file.relPath, frontmatter, content);
      const tags = extractTags(frontmatter);
      if (tagFilter && !tags.some((t) => t.toLowerCase() === tagFilter)) continue;
      const titleLower = title.toLowerCase();
      const pathLower = file.relPath.toLowerCase();
      const tagsLower = tags.map((t) => t.toLowerCase());
      const bodyLower = content.toLowerCase();
      let score = 0;
      let matched = true;
      for (const term of terms) {
        let termScore = 0;
        if (titleLower.includes(term)) termScore += 10;
        if (tagsLower.some((t) => t.includes(term))) termScore += 6;
        if (pathLower.includes(term)) termScore += 4;
        if (spaceLabelLower.includes(term)) termScore += 3;
        if (bodyLower.includes(term)) termScore += 2;
        if (termScore === 0) {
          matched = false;
          break;
        }
        score += termScore;
      }
      if (!matched) continue;
      let snippet = "";
      const plain = content.replace(/\s+/g, " ").trim();
      if (terms.length > 0) {
        const idx = plain.toLowerCase().indexOf(terms[0]);
        if (idx >= 0) {
          const start = Math.max(0, idx - 50);
          const end = Math.min(plain.length, idx + 110);
          snippet = (start > 0 ? "…" : "") + plain.slice(start, end) + (end < plain.length ? "…" : "");
        } else {
          snippet = plain.slice(0, 140);
        }
      } else {
        snippet = plain.slice(0, 140);
      }
      const updatedAt =
        typeof frontmatter.updatedAt === "string" && frontmatter.updatedAt.trim()
          ? frontmatter.updatedAt.trim()
          : new Date(file.mtimeMs).toISOString();
      hits.push({
        space: space.id,
        spaceLabel: space.label,
        path: file.relPath,
        title,
        tags,
        updatedAt,
        snippet,
        score,
      });
    }
  }
  hits.sort((a, b) => b.score - a.score || b.updatedAt.localeCompare(a.updatedAt));
  return { results: hits.slice(0, limit) };
}
