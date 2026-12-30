import { Editor, Extension, InputRule, Node, mergeAttributes } from "@tiptap/core";
import StarterKit from "@tiptap/starter-kit";
import TaskList from "@tiptap/extension-task-list";
import TaskItem from "@tiptap/extension-task-item";
import { EditorState, Plugin, PluginKey } from "@tiptap/pm/state";
import { Decoration, DecorationSet } from "@tiptap/pm/view";
import {
  addColumnAfter,
  addColumnBefore,
  addRowAfter,
  addRowBefore,
  deleteColumn,
  deleteRow,
  deleteTable,
  fixTables,
  goToNextCell,
  tableEditing,
} from "@tiptap/pm/tables";
import {
  extractHeadingsFromDoc,
  markdownToTiptap,
  safeUrl,
  slugifyHeading,
  tiptapToMarkdown,
} from "./markdown-codec.mjs";

const TABLE_ROLES = {
  table: "table",
  tableRow: "row",
  tableCell: "cell",
  tableHeader: "header_cell",
};

function parseColwidth(dom) {
  const raw = dom.getAttribute("colwidth");
  if (!raw) return null;
  const parsed = raw.split(",").map((part) => Number(part));
  return parsed.every((n) => Number.isFinite(n) && n > 0) ? parsed : null;
}

function parseAlign(dom) {
  const val = (dom.style?.textAlign || dom.getAttribute("align") || "").toLowerCase();
  return val === "left" || val === "center" || val === "right" ? val : null;
}

function makeCellAttributes() {
  return {
    colspan: {
      default: 1,
      parseHTML: (dom) => {
        const n = Number(dom.getAttribute("colspan") || 1);
        return Number.isFinite(n) && n > 0 ? n : 1;
      },
      renderHTML: (attrs) => (attrs.colspan && attrs.colspan !== 1 ? { colspan: String(attrs.colspan) } : {}),
    },
    rowspan: {
      default: 1,
      parseHTML: (dom) => {
        const n = Number(dom.getAttribute("rowspan") || 1);
        return Number.isFinite(n) && n > 0 ? n : 1;
      },
      renderHTML: (attrs) => (attrs.rowspan && attrs.rowspan !== 1 ? { rowspan: String(attrs.rowspan) } : {}),
    },
    colwidth: {
      default: null,
      parseHTML: parseColwidth,
      renderHTML: (attrs) =>
        Array.isArray(attrs.colwidth) && attrs.colwidth.length > 0
          ? { colwidth: attrs.colwidth.join(",") }
          : {},
    },
    align: {
      default: null,
      parseHTML: parseAlign,
      renderHTML: (attrs) =>
        attrs.align === "left" || attrs.align === "center" || attrs.align === "right"
          ? { style: `text-align: ${attrs.align}` }
          : {},
    },
  };
}

const WikiLink = Node.create({
  name: "wikiLink",
  group: "inline",
  inline: true,
  atom: true,
  selectable: true,

  addAttributes() {
    return {
      target: {
        default: "",
        parseHTML: (dom) => dom.getAttribute("data-wikilink") || "",
        renderHTML: (attrs) => ({ "data-wikilink": attrs.target || "" }),
      },
      label: {
        default: "",
        parseHTML: (dom) => dom.getAttribute("data-wikilink-label") || "",
        renderHTML: (attrs) => (attrs.label ? { "data-wikilink-label": attrs.label } : {}),
      },
    };
  },

  parseHTML() {
    return [{ tag: "span[data-wikilink]" }];
  },

  renderHTML({ node, HTMLAttributes }) {
    const target = String(node.attrs.target || "").trim();
    const label = String(node.attrs.label || "").trim();
    const displayText = label || target.split("#")[0] || target;
    return [
      "span",
      mergeAttributes({ class: "wikilink", contenteditable: "false" }, HTMLAttributes),
      displayText,
    ];
  },

  renderText({ node }) {
    const target = String(node.attrs.target || "").trim();
    const label = String(node.attrs.label || "").trim();
    return label && label !== target ? `[[${target}|${label}]]` : `[[${target}]]`;
  },

  addInputRules() {
    return [
      new InputRule({
        find: /\[\[([^\]|]+?)(?:\|([^\]]+?))?\]\]$/,
        handler: ({ state, range, match }) => {
          const $from = state.selection.$from;
          if ($from.parent.type.spec.code) return;
          if ($from.marks().some((m) => m.type.name === "code")) return;
          const target = (match[1] || "").trim();
          const label = (match[2] || "").trim();
          if (!target) return;
          state.tr.replaceWith(range.from, range.to, this.type.create({ target, label }));
        },
      }),
    ];
  },
});

const WikiImage = Node.create({
  name: "wikiImage",
  group: "inline",
  inline: true,
  atom: true,
  draggable: true,

  addOptions() {
    return {
      resolveAssetUrl: null,
      onPreviewImage: null,
    };
  },

  addAttributes() {
    return {
      src: {
        default: "",
        parseHTML: (dom) => safeUrl(dom.getAttribute("src") || ""),
        renderHTML: (attrs) => {
          const src = safeUrl(attrs.src || "");
          return src ? { src } : {};
        },
      },
      alt: {
        default: "",
        parseHTML: (dom) => dom.getAttribute("alt") || "",
        renderHTML: (attrs) => ({ alt: attrs.alt || "" }),
      },
      title: {
        default: null,
        parseHTML: (dom) => dom.getAttribute("title") || null,
        renderHTML: (attrs) => (attrs.title ? { title: attrs.title } : {}),
      },
    };
  },

  parseHTML() {
    return [{ tag: "img[src]" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["img", mergeAttributes({ class: "wiki-image" }, HTMLAttributes)];
  },

  addNodeView() {
    return ({ node }) => {
      const wrap = document.createElement("span");
      wrap.className = "wiki-image-wrap";
      wrap.contentEditable = "false";
      const img = document.createElement("img");
      img.className = "wiki-image";
      img.alt = String(node.attrs.alt || "");
      if (node.attrs.title) img.title = String(node.attrs.title);
      const rawSrc = safeUrl(node.attrs.src || "");
      let disposed = false;

      const applySrc = (url) => {
        if (disposed || !url) return;
        img.src = url;
        img.classList.remove("is-loading");
      };

      if (rawSrc.startsWith("t3-asset://")) {
        img.classList.add("is-loading");
        const resolver = this.options.resolveAssetUrl;
        if (typeof resolver === "function") {
          Promise.resolve(resolver(rawSrc))
            .then((resolved) => applySrc(resolved))
            .catch(() => {
              if (!disposed) {
                img.classList.remove("is-loading");
                img.classList.add("is-error");
                img.alt = img.alt || "Image failed to load";
              }
            });
        }
      } else if (rawSrc) {
        img.src = rawSrc;
      }

      img.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        if (typeof this.options.onPreviewImage === "function" && img.src) {
          this.options.onPreviewImage({ src: img.src, alt: img.alt || "" });
        }
      });

      wrap.appendChild(img);
      return {
        dom: wrap,
        destroy() {
          disposed = true;
        },
      };
    };
  },
});

const WikiAttachment = Node.create({
  name: "wikiAttachment",
  group: "block",
  atom: true,
  draggable: true,
  selectable: true,

  addOptions() {
    return {
      mountAttachmentBlock: null,
    };
  },

  addAttributes() {
    return {
      src: {
        default: "",
        parseHTML: (dom) => safeUrl(dom.getAttribute("data-t3-attachment") || ""),
        renderHTML: (attrs) => {
          const src = safeUrl(attrs.src || "");
          return src ? { "data-t3-attachment": src } : {};
        },
      },
      label: {
        default: "",
        parseHTML: (dom) => dom.getAttribute("data-label") || "",
        renderHTML: (attrs) => ({ "data-label": attrs.label || "" }),
      },
    };
  },

  parseHTML() {
    return [{ tag: "div[data-t3-attachment]" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["div", mergeAttributes({ class: "t3-attachment-block", contenteditable: "false" }, HTMLAttributes)];
  },

  addNodeView() {
    return ({ node, editor, getPos }) => {
      const dom = document.createElement("div");
      dom.className = "t3-attachment-block";
      dom.contentEditable = "false";
      let cleanup = null;

      const mount = (currentNode) => {
        if (typeof cleanup === "function") {
          try {
            cleanup();
          } catch {}
          cleanup = null;
        }
        dom.innerHTML = "";
        const mounter = this.options.mountAttachmentBlock;
        const attrs = {
          src: safeUrl(currentNode.attrs.src || ""),
          label: String(currentNode.attrs.label || ""),
        };
        if (typeof mounter === "function") {
          cleanup = mounter(dom, attrs, {
            deleteBlock() {
              if (typeof getPos !== "function") return;
              const pos = getPos();
              if (typeof pos !== "number") return;
              editor.view.dispatch(editor.state.tr.delete(pos, pos + currentNode.nodeSize));
            },
          });
        } else {
          dom.textContent = `[Attachment: ${attrs.label || attrs.src}]`;
        }
      };

      mount(node);
      return {
        dom,
        update(updatedNode) {
          if (updatedNode.type.name !== "wikiAttachment") return false;
          if (
            updatedNode.attrs.src !== node.attrs.src ||
            updatedNode.attrs.label !== node.attrs.label
          ) {
            node = updatedNode;
            mount(updatedNode);
          }
          return true;
        },
        stopEvent(event) {
          const target = event.target instanceof Element ? event.target : null;
          if (!target) return false;
          return Boolean(target.closest("button, a, input, [data-attachment-interactive]"));
        },
        ignoreMutation() {
          return true;
        },
        destroy() {
          if (typeof cleanup === "function") {
            try {
              cleanup();
            } catch {}
          }
        },
      };
    };
  },
});

const T3Widget = Node.create({
  name: "t3Widget",
  group: "block",
  atom: true,
  draggable: true,
  selectable: true,

  addOptions() {
    return {
      mountWidgetBlock: null,
    };
  },

  addAttributes() {
    return {
      spec: {
        default: "{}",
        parseHTML: (dom) => dom.getAttribute("data-t3-widget") || "{}",
        renderHTML: (attrs) => ({ "data-t3-widget": attrs.spec || "{}" }),
      },
    };
  },

  parseHTML() {
    return [{ tag: "div[data-t3-widget]" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["div", mergeAttributes({ class: "t3-widget-block", contenteditable: "false" }, HTMLAttributes)];
  },

  addNodeView() {
    return ({ node, editor, getPos }) => {
      const dom = document.createElement("div");
      dom.className = "t3-widget-block";
      dom.contentEditable = "false";
      let cleanup = null;

      const mount = (currentNode) => {
        if (typeof cleanup === "function") {
          try {
            cleanup();
          } catch {}
          cleanup = null;
        }
        dom.innerHTML = "";
        let parsed = {};
        try {
          parsed = JSON.parse(currentNode.attrs.spec || "{}");
        } catch {
          parsed = {};
        }
        const mounter = this.options.mountWidgetBlock;
        if (typeof mounter === "function") {
          cleanup = mounter(dom, parsed, {
            rawSpec: currentNode.attrs.spec || "{}",
            updateSpec(nextSpec) {
              if (typeof getPos !== "function") return;
              const pos = getPos();
              if (typeof pos !== "number") return;
              const nextStr = typeof nextSpec === "string" ? nextSpec : JSON.stringify(nextSpec);
              editor.view.dispatch(
                editor.state.tr.setNodeMarkup(pos, undefined, { spec: nextStr }),
              );
            },
            deleteBlock() {
              if (typeof getPos !== "function") return;
              const pos = getPos();
              if (typeof pos !== "number") return;
              editor.view.dispatch(editor.state.tr.delete(pos, pos + currentNode.nodeSize));
            },
          });
        } else {
          dom.textContent = `[Widget: ${currentNode.attrs.spec || "{}"}]`;
        }
      };

      mount(node);
      return {
        dom,
        update(updatedNode) {
          if (updatedNode.type.name !== "t3Widget") return false;
          if (updatedNode.attrs.spec !== node.attrs.spec) {
            node = updatedNode;
            mount(updatedNode);
          }
          return true;
        },
        stopEvent(event) {
          const target = event.target instanceof Element ? event.target : null;
          if (!target) return false;
          return Boolean(target.closest("button, input, textarea, select, a, [data-widget-interactive]"));
        },
        ignoreMutation() {
          return true;
        },
        destroy() {
          if (typeof cleanup === "function") {
            try {
              cleanup();
            } catch {}
          }
        },
      };
    };
  },
});

const HtmlBlock = Node.create({
  name: "htmlBlock",
  group: "block",
  content: "text*",
  marks: "",
  code: true,
  defining: true,

  parseHTML() {
    return [{ tag: "pre[data-html-block]" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["pre", mergeAttributes({ class: "html-block", "data-html-block": "1" }, HTMLAttributes), ["code", 0]];
  },
});

const WikiTable = Node.create({
  name: "table",
  group: "block",
  content: "tableRow+",
  isolating: true,

  extendNodeSchema(extension) {
    return TABLE_ROLES[extension.name] ? { tableRole: TABLE_ROLES[extension.name] } : {};
  },

  parseHTML() {
    return [{ tag: "table" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["table", HTMLAttributes, ["tbody", 0]];
  },

  addProseMirrorPlugins() {
    return [tableEditing()];
  },

  addKeyboardShortcuts() {
    return {
      Tab: () => goToNextCell(1)(this.editor.state, this.editor.view.dispatch),
      "Shift-Tab": () => goToNextCell(-1)(this.editor.state, this.editor.view.dispatch),
    };
  },
});

const WikiTableRow = Node.create({
  name: "tableRow",
  content: "(tableCell | tableHeader)+",

  parseHTML() {
    return [{ tag: "tr" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["tr", HTMLAttributes, 0];
  },
});

const WikiTableHeader = Node.create({
  name: "tableHeader",
  content: "block+",
  isolating: true,

  addAttributes() {
    return makeCellAttributes();
  },

  parseHTML() {
    return [{ tag: "th" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["th", HTMLAttributes, 0];
  },
});

const WikiTableCell = Node.create({
  name: "tableCell",
  content: "block+",
  isolating: true,

  addAttributes() {
    return makeCellAttributes();
  },

  parseHTML() {
    return [{ tag: "td" }];
  },

  renderHTML({ HTMLAttributes }) {
    return ["td", HTMLAttributes, 0];
  },
});

const codeBadgePluginKey = new PluginKey("codeBlockLanguageBadge");

const CodeBlockLanguageBadge = Extension.create({
  name: "codeBlockLanguageBadge",
  addProseMirrorPlugins() {
    return [
      new Plugin({
        key: codeBadgePluginKey,
        props: {
          decorations(state) {
            const decorations = [];
            state.doc.descendants((node, pos) => {
              if (node.type.name === "codeBlock") {
                decorations.push(
                  Decoration.node(pos, pos + node.nodeSize, {
                    "data-language": node.attrs?.language || "",
                  }),
                );
              }
            });
            return DecorationSet.create(state.doc, decorations);
          },
        },
      }),
    ];
  },
});

function findEnclosingTablePos(selection) {
  const $from = selection.$from;
  for (let d = $from.depth; d > 0; d--) {
    if ($from.node(d).type.name === "table") {
      return $from.before(d);
    }
  }
  return null;
}

function getSelectionRect(view, selection) {
  try {
    if (typeof window !== "undefined") {
      const domSel = window.getSelection();
      if (domSel && domSel.rangeCount > 0 && !domSel.isCollapsed) {
        const rect = domSel.getRangeAt(0).getBoundingClientRect();
        if (rect && (rect.width > 0 || rect.height > 0)) {
          return {
            top: rect.top,
            bottom: rect.bottom,
            left: rect.left,
            right: rect.right,
            width: rect.width,
            height: rect.height,
          };
        }
      }
    }
    const start = view.coordsAtPos(selection.from);
    const end = view.coordsAtPos(selection.to);
    return {
      top: Math.min(start.top, end.top),
      bottom: Math.max(start.bottom, end.bottom),
      left: Math.min(start.left, end.left),
      right: Math.max(start.right, end.right),
      width: Math.abs(end.right - start.left),
      height: Math.abs(end.bottom - start.top),
    };
  } catch {
    return null;
  }
}

function getTableRect(view, tablePos) {
  if (tablePos == null) return null;
  try {
    const dom = view.nodeDOM(tablePos);
    if (!dom || typeof dom.getBoundingClientRect !== "function") return null;
    const rect = dom.getBoundingClientRect();
    return {
      top: rect.top,
      bottom: rect.bottom,
      left: rect.left,
      right: rect.right,
      width: rect.width,
      height: rect.height,
    };
  } catch {
    return null;
  }
}

function computeActiveState(editor) {
  return {
    bold: editor.isActive("bold"),
    italic: editor.isActive("italic"),
    strike: editor.isActive("strike"),
    code: editor.isActive("code"),
    h2: editor.isActive("heading", { level: 2 }),
    h3: editor.isActive("heading", { level: 3 }),
    bulletList: editor.isActive("bulletList"),
    taskList: editor.isActive("taskList"),
    blockquote: editor.isActive("blockquote"),
    link: editor.isActive("link"),
    linkHref: editor.getAttributes("link")?.href || "",
  };
}

function buildEmptySelectionInfo(editor) {
  return {
    hasSelection: false,
    isEmpty: true,
    inCodeBlock: false,
    inTable: false,
    selectionRect: null,
    tableRect: null,
    active: computeActiveState(editor),
  };
}

function create(options = {}) {
  const {
    element,
    markdown = "",
    onChange,
    onSelectionChange,
    onOpenWikiLink,
    onSaveShortcut,
    onToggleSourceShortcut,
    onUploadImage,
    onUploadFile,
    resolveAssetUrl,
    onPreviewImage,
    mountWidgetBlock,
    mountAttachmentBlock,
    onOpenAttachment,
    onSlashMenuChange,
  } = options;

  let suppressChange = true;
  let destroyed = false;
  let slashOpen = false;

  function detectSlashTrigger(ed) {
    if (typeof onSlashMenuChange !== "function") return;
    const { selection } = ed.state;
    if (!selection.empty || selection.$from.parent.type.name !== "paragraph") {
      if (slashOpen) {
        slashOpen = false;
        onSlashMenuChange({ open: false, query: "", rect: null, range: null });
      }
      return;
    }
    const textBefore = selection.$from.parent.textBetween(0, selection.$from.parentOffset, "\n", "\ufffc");
    const match = textBefore.match(/(?:^|\s)\/([a-zA-Z0-9_-]*)$/);
    if (!match) {
      if (slashOpen) {
        slashOpen = false;
        onSlashMenuChange({ open: false, query: "", rect: null, range: null });
      }
      return;
    }
    const query = match[1] || "";
    const from = selection.from - query.length - 1;
    const to = selection.from;
    let rect = null;
    try {
      const coords = ed.view.coordsAtPos(selection.from);
      rect = { top: coords.top, bottom: coords.bottom, left: coords.left, right: coords.right };
    } catch {}
    slashOpen = true;
    onSlashMenuChange({ open: true, query, rect, range: { from, to } });
  }

  function handleDroppedOrPastedFiles(files, view, pos = null) {
    const uploader = typeof onUploadFile === "function" ? onUploadFile : onUploadImage;
    if (typeof uploader !== "function") return false;
    const allowAny = typeof onUploadFile === "function";
    const accepted = [...(files || [])].filter((f) => {
      if (!f) return false;
      if (allowAny) return true;
      return Boolean(f.type && f.type.startsWith("image/"));
    });
    if (accepted.length === 0) return false;
    accepted.forEach((file) => {
      Promise.resolve(uploader(file))
        .then((asset) => {
          if (destroyed || !asset?.url) return;
          const isImg =
            asset.kind === "image" ||
            /^image\/(png|jpeg|webp|gif)$/i.test(asset.mimeType || file.type || "");
          const node = isImg
            ? view.state.schema.nodes.wikiImage.create({
                src: asset.url,
                alt: asset.filename || file.name || "image",
              })
            : view.state.schema.nodes.wikiAttachment.create({
                src: asset.url,
                label: asset.filename || file.name || "attachment",
              });
          const insertAt = typeof pos === "number" ? pos : view.state.selection.from;
          const tr = view.state.tr.insert(insertAt, node).scrollIntoView();
          view.dispatch(tr);
        })
        .catch(() => {});
    });
    return true;
  }

  const editor = new Editor({
    element,
    content: markdownToTiptap(markdown),
    extensions: [
      StarterKit.configure({
        heading: { levels: [1, 2, 3, 4, 5, 6] },
        link: {
          openOnClick: false,
          autolink: true,
          linkOnPaste: true,
          HTMLAttributes: {
            rel: "noopener noreferrer",
            target: "_blank",
          },
        },
      }),
      TaskList,
      TaskItem.configure({ nested: true }),
      WikiLink,
      WikiImage.configure({ resolveAssetUrl, onPreviewImage }),
      WikiAttachment.configure({ mountAttachmentBlock }),
      T3Widget.configure({ mountWidgetBlock }),
      HtmlBlock,
      WikiTable,
      WikiTableRow,
      WikiTableHeader,
      WikiTableCell,
      CodeBlockLanguageBadge,
    ],
    editorProps: {
      attributes: {
        spellcheck: "false",
      },
      handlePaste(view, event) {
        const files = event.clipboardData?.files;
        if (files && files.length > 0 && handleDroppedOrPastedFiles(files, view)) {
          event.preventDefault();
          return true;
        }
        return false;
      },
      handleDrop(view, event) {
        const files = event.dataTransfer?.files;
        if (files && files.length > 0) {
          const coords = view.posAtCoords({ left: event.clientX, top: event.clientY });
          if (handleDroppedOrPastedFiles(files, view, coords ? coords.pos : null)) {
            event.preventDefault();
            return true;
          }
        }
        return false;
      },
      handleKeyDown(_view, event) {
        if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "s") {
          event.preventDefault();
          if (typeof onSaveShortcut === "function") onSaveShortcut();
          return true;
        }
        if ((event.metaKey || event.ctrlKey) && event.key === "/") {
          event.preventDefault();
          if (typeof onToggleSourceShortcut === "function") onToggleSourceShortcut();
          return true;
        }
        return false;
      },
      handleDOMEvents: {
        click(_view, event) {
          const targetEl = event.target instanceof Element ? event.target : null;
          if (!targetEl) return false;
          const wikiEl = targetEl.closest(".wikilink[data-wikilink]");
          if (wikiEl) {
            event.preventDefault();
            const linkTarget = wikiEl.getAttribute("data-wikilink") || "";
            if (linkTarget && typeof onOpenWikiLink === "function") {
              onOpenWikiLink(linkTarget);
            }
            return true;
          }
          const anchorEl = targetEl.closest("a[href]");
          if (anchorEl) {
            const rawHref = safeUrl(anchorEl.getAttribute("href") || "");
            if (rawHref.startsWith("t3-asset://")) {
              event.preventDefault();
              if (typeof onOpenAttachment === "function") {
                onOpenAttachment({ src: rawHref, label: anchorEl.textContent || "" });
              }
              return true;
            }
            if (rawHref && (event.metaKey || event.ctrlKey)) {
              event.preventDefault();
              window.open(rawHref, "_blank", "noopener,noreferrer");
              return true;
            }
          }
          return false;
        },
      },
    },
    onUpdate({ editor: ed, transaction }) {
      if (destroyed || suppressChange || !transaction.docChanged) return;
      if (typeof onChange === "function") {
        const json = ed.getJSON();
        onChange({
          markdown: tiptapToMarkdown(json),
          headings: extractHeadingsFromDoc(json),
        });
      }
      emitSelection();
      detectSlashTrigger(ed);
    },
    onSelectionUpdate({ editor: ed }) {
      emitSelection();
      detectSlashTrigger(ed);
    },
    onFocus() {
      emitSelection();
    },
  });

  // Ensure initial tables (if any) are normalized cleanly.
  const initialFix = fixTables(editor.state);
  if (initialFix) {
    editor.view.dispatch(initialFix);
  }
  suppressChange = false;

  function emitSelection() {
    if (destroyed || typeof onSelectionChange !== "function") return;
    const { selection } = editor.state;
    const inCodeBlock = selection.$from.parent.type.name === "codeBlock";
    const tablePos = findEnclosingTablePos(selection);
    const inTable = tablePos !== null;
    const hasSelection = !selection.empty && !inCodeBlock;
    onSelectionChange({
      hasSelection,
      isEmpty: selection.empty,
      inCodeBlock,
      inTable,
      selectionRect: hasSelection ? getSelectionRect(editor.view, selection) : null,
      tableRect: inTable ? getTableRect(editor.view, tablePos) : null,
      active: computeActiveState(editor),
    });
  }

  function runTableCommand(fn) {
    if (destroyed) return false;
    const ok = fn(editor.state, editor.view.dispatch);
    if (ok) {
      editor.view.focus();
      emitSelection();
    }
    return ok;
  }

  function insertTable(rows = 3, cols = 3) {
    if (destroyed) return false;
    const schema = editor.schema;
    const rowNodes = [];
    for (let r = 0; r < rows; r++) {
      const cellType = r === 0 ? schema.nodes.tableHeader : schema.nodes.tableCell;
      const cells = [];
      for (let c = 0; c < cols; c++) {
        cells.push(cellType.create(null, schema.nodes.paragraph.create()));
      }
      rowNodes.push(schema.nodes.tableRow.create(null, cells));
    }
    const tableNode = schema.nodes.table.create(null, rowNodes);
    const tr = editor.state.tr.replaceSelectionWith(tableNode).scrollIntoView();
    editor.view.dispatch(tr);
    editor.view.focus();
    emitSelection();
    return true;
  }

  const commands = {
    toggleBold: () => editor.chain().focus().toggleBold().run(),
    toggleItalic: () => editor.chain().focus().toggleItalic().run(),
    toggleStrike: () => editor.chain().focus().toggleStrike().run(),
    toggleCode: () => editor.chain().focus().toggleCode().run(),
    toggleHeading: (level) => editor.chain().focus().toggleHeading({ level }).run(),
    toggleBulletList: () => editor.chain().focus().toggleBulletList().run(),
    toggleTaskList: () => editor.chain().focus().toggleTaskList().run(),
    toggleBlockquote: () => editor.chain().focus().toggleBlockquote().run(),
    setLink: (href) => {
      const safe = safeUrl(href || "");
      if (!safe) {
        return editor.chain().focus().unsetLink().run();
      }
      return editor.chain().focus().extendMarkRange("link").setLink({ href: safe }).run();
    },
    unsetLink: () => editor.chain().focus().extendMarkRange("link").unsetLink().run(),
    insertTable,
    addRowAfter: () => runTableCommand(addRowAfter),
    addRowBefore: () => runTableCommand(addRowBefore),
    addColumnAfter: () => runTableCommand(addColumnAfter),
    addColumnBefore: () => runTableCommand(addColumnBefore),
    deleteRow: () => runTableCommand(deleteRow),
    deleteColumn: () => runTableCommand(deleteColumn),
    deleteTable: () => runTableCommand(deleteTable),
    deleteRange: (range) => {
      if (destroyed || !range) return false;
      editor.chain().focus().deleteRange(range).run();
      return true;
    },
    insertWidgetBlock: (spec, replaceRange = null) => {
      if (destroyed) return false;
      const specStr = typeof spec === "string" ? spec : JSON.stringify(spec || {});
      const chain = editor.chain().focus();
      if (replaceRange) chain.deleteRange(replaceRange);
      const node = editor.schema.nodes.t3Widget.create({ spec: specStr });
      let tr = editor.state.tr;
      if (replaceRange) tr = tr.delete(replaceRange.from, replaceRange.to);
      const pos = tr.selection.from;
      tr = tr.insert(pos, node).scrollIntoView();
      editor.view.dispatch(tr);
      editor.view.focus();
      return true;
    },
    insertImage: ({ src, alt = "" }, replaceRange = null) => {
      if (destroyed || !src) return false;
      const safe = safeUrl(src);
      if (!safe) return false;
      const node = editor.schema.nodes.wikiImage.create({ src: safe, alt });
      let tr = editor.state.tr;
      if (replaceRange) tr = tr.delete(replaceRange.from, replaceRange.to);
      tr = tr.replaceSelectionWith(node).scrollIntoView();
      editor.view.dispatch(tr);
      editor.view.focus();
      return true;
    },
    insertAttachment: ({ src, label = "" }, replaceRange = null) => {
      if (destroyed || !src) return false;
      const safe = safeUrl(src);
      if (!safe) return false;
      const node = editor.schema.nodes.wikiAttachment.create({ src: safe, label });
      let tr = editor.state.tr;
      if (replaceRange) tr = tr.delete(replaceRange.from, replaceRange.to);
      tr = tr.insert(tr.selection.from, node).scrollIntoView();
      editor.view.dispatch(tr);
      editor.view.focus();
      return true;
    },
    insertDivider: (replaceRange = null) => {
      const chain = editor.chain().focus();
      if (replaceRange) chain.deleteRange(replaceRange);
      return chain.setHorizontalRule().run();
    },
    insertCodeBlock: (replaceRange = null) => {
      const chain = editor.chain().focus();
      if (replaceRange) chain.deleteRange(replaceRange);
      return chain.toggleCodeBlock().run();
    },
    applySlashBlock: (kind, replaceRange = null) => {
      if (destroyed) return false;
      if (slashOpen && typeof onSlashMenuChange === "function") {
        slashOpen = false;
        onSlashMenuChange({ open: false, query: "", rect: null, range: null });
      }
      if (kind === "h2") {
        const c = editor.chain().focus();
        if (replaceRange) c.deleteRange(replaceRange);
        return c.toggleHeading({ level: 2 }).run();
      }
      if (kind === "h3") {
        const c = editor.chain().focus();
        if (replaceRange) c.deleteRange(replaceRange);
        return c.toggleHeading({ level: 3 }).run();
      }
      if (kind === "todo") {
        const c = editor.chain().focus();
        if (replaceRange) c.deleteRange(replaceRange);
        return c.toggleTaskList().run();
      }
      if (kind === "bullet") {
        const c = editor.chain().focus();
        if (replaceRange) c.deleteRange(replaceRange);
        return c.toggleBulletList().run();
      }
      if (kind === "quote") {
        const c = editor.chain().focus();
        if (replaceRange) c.deleteRange(replaceRange);
        return c.toggleBlockquote().run();
      }
      if (kind === "code") return commands.insertCodeBlock(replaceRange);
      if (kind === "divider") return commands.insertDivider(replaceRange);
      if (kind === "table") {
        if (replaceRange) editor.view.dispatch(editor.state.tr.delete(replaceRange.from, replaceRange.to));
        return insertTable(3, 3);
      }
      return false;
    },
  };

  return {
    setMarkdown(nextMd) {
      if (destroyed) return;
      suppressChange = true;
      try {
        const docJson = markdownToTiptap(nextMd);
        const doc = editor.schema.nodeFromJSON(docJson);
        let nextState = EditorState.create({
          doc,
          schema: editor.schema,
          plugins: editor.state.plugins,
        });
        const fixed = fixTables(nextState);
        if (fixed) {
          nextState = nextState.apply(fixed);
        }
        editor.view.updateState(nextState);
      } finally {
        suppressChange = false;
      }
      if (typeof onSelectionChange === "function") {
        onSelectionChange(buildEmptySelectionInfo(editor));
      }
    },
    getMarkdown() {
      if (destroyed) return "";
      return tiptapToMarkdown(editor.getJSON());
    },
    getHeadings() {
      if (destroyed) return [];
      return extractHeadingsFromDoc(editor.getJSON());
    },
    getActiveState() {
      if (destroyed) return {};
      return computeActiveState(editor);
    },
    scrollToHeading(index) {
      if (destroyed) return;
      const headings = editor.view.dom.querySelectorAll("h1, h2, h3, h4, h5, h6");
      const target = headings[index];
      if (target && typeof target.scrollIntoView === "function") {
        target.scrollIntoView({ behavior: "smooth", block: "start" });
      }
    },
    focus(position = "end") {
      if (destroyed) return;
      editor.commands.focus(position);
    },
    commands,
    destroy() {
      if (destroyed) return;
      destroyed = true;
      editor.destroy();
    },
  };
}

const api = {
  create,
  markdownToTiptap,
  tiptapToMarkdown,
  extractHeadings: extractHeadingsFromDoc,
  slugifyHeading,
};

globalThis.t3WikiEditor = api;
if (typeof window !== "undefined") {
  window.t3WikiEditor = api;
}
