(function () {
  const api = window.t3Plugin;
  const hasNativeHeaderApi = Boolean(
    api &&
      typeof api.onHeaderAction === "function" &&
      api.host &&
      typeof api.host.setHeader === "function",
  );
  const hasWebViewHeaderBridge = Boolean(
    window.__t3PluginNativeHeader &&
      window.ReactNativeWebView &&
      typeof window.ReactNativeWebView.postMessage === "function",
  );
  const canUseNativeHeader = hasNativeHeaderApi || hasWebViewHeaderBridge;
  const hasRouteApi = Boolean(
    api &&
      typeof api.onRouteChange === "function" &&
      api.host &&
      typeof api.host.setRoute === "function",
  );
  const canPostRouteFallback = Boolean(
    (window.ReactNativeWebView && typeof window.ReactNativeWebView.postMessage === "function") ||
      (window.parent && window.parent !== window),
  );
  let headerSeq = 0;
  let routeSeq = 0;
  let headerReceiveWrapped = false;
  let routeReceiveWrapped = false;
  let backReceiveWrapped = false;
  let initialized = false;
  const fallbackHeaderActionListeners = [];
  const fallbackRouteListeners = [];
  const fallbackBackListeners = [];

  function sendRouteToHost(payload) {
    if (hasRouteApi) {
      return api.host.setRoute(payload).catch(() => {});
    }
    if (!canPostRouteFallback) return Promise.resolve();
    const message = {
      __t3Plugin: 1,
      type: "hostAction",
      id: "rte_" + ++routeSeq,
      pluginId: api?.pluginId || "wiki",
      pageId: api?.pageId || "wiki",
      action: "setRoute",
      payload: payload || {},
    };
    if (window.ReactNativeWebView && typeof window.ReactNativeWebView.postMessage === "function") {
      window.ReactNativeWebView.postMessage(JSON.stringify(message));
    } else if (window.parent && window.parent !== window) {
      window.parent.postMessage(message, "*");
    }
    return Promise.resolve();
  }

  function subscribeRouteChange(handler) {
    if (typeof handler !== "function") return function () {};
    if (hasRouteApi) {
      return api.onRouteChange(handler);
    }
    if (!canPostRouteFallback) return function () {};
    fallbackRouteListeners.push(handler);
    if (!routeReceiveWrapped) {
      routeReceiveWrapped = true;
      const prevReceive = window.__t3PluginReceive;
      window.__t3PluginReceive = function (msg) {
        if (typeof prevReceive === "function") {
          prevReceive(msg);
        }
        if (msg && msg.__t3Plugin === 1 && msg.type === "route") {
          const nextRoute = msg.route || { path: "", params: {} };
          for (const fn of fallbackRouteListeners) {
            try {
              fn(nextRoute);
            } catch (_) {}
          }
        }
      };
      window.addEventListener("message", function (ev) {
        if (window.parent && ev.source !== window.parent) return;
        const msg = ev.data;
        if (msg && msg.__t3Plugin === 1 && msg.type === "route") {
          const nextRoute = msg.route || { path: "", params: {} };
          for (const fn of fallbackRouteListeners) {
            try {
              fn(nextRoute);
            } catch (_) {}
          }
        }
      });
    }
    return function () {
      const idx = fallbackRouteListeners.indexOf(handler);
      if (idx >= 0) fallbackRouteListeners.splice(idx, 1);
    };
  }

  function sendBackStateToHost(hasOverlay) {
    if (api && api.host && typeof api.host.setBackState === "function") {
      return api.host.setBackState({ hasOverlay: Boolean(hasOverlay) }).catch(() => {});
    }
    if (window.ReactNativeWebView && typeof window.ReactNativeWebView.postMessage === "function") {
      window.ReactNativeWebView.postMessage(
        JSON.stringify({
          __t3Plugin: 1,
          type: "hostAction",
          id: "back_" + ++headerSeq,
          pluginId: api?.pluginId || "wiki",
          pageId: api?.pageId || "wiki",
          action: "setBackState",
          payload: { hasOverlay: Boolean(hasOverlay) },
        }),
      );
    }
    return Promise.resolve();
  }

  function syncBackOverlayState() {
    const lb = document.getElementById("lightbox");
    const fp = document.getElementById("file-preview-backdrop");
    const hasOverlay = Boolean(
      (lb && !lb.classList.contains("hidden")) ||
        (fp && !fp.classList.contains("hidden")) ||
        (els.modalBackdrop && !els.modalBackdrop.classList.contains("hidden")) ||
        state.sidebarOpen ||
        state.editing,
    );
    void sendBackStateToHost(hasOverlay);
  }
  window.t3WorkspaceSyncBack = syncBackOverlayState;

  function subscribeBack(handler) {
    if (typeof handler !== "function") return function () {};
    if (api && typeof api.onBack === "function") {
      return api.onBack(handler);
    }
    fallbackBackListeners.push(handler);
    if (!backReceiveWrapped) {
      backReceiveWrapped = true;
      const prevReceive = window.__t3PluginReceive;
      window.__t3PluginReceive = function (msg) {
        if (typeof prevReceive === "function") {
          prevReceive(msg);
        }
        if (msg && msg.__t3Plugin === 1 && msg.type === "back") {
          for (const fn of fallbackBackListeners) {
            try {
              fn();
            } catch (_) {}
          }
        }
      };
      window.addEventListener("message", function (ev) {
        if (window.parent && ev.source !== window.parent) return;
        const msg = ev.data;
        if (msg && msg.__t3Plugin === 1 && msg.type === "back") {
          for (const fn of fallbackBackListeners) {
            try {
              fn();
            } catch (_) {}
          }
        }
      });
    }
    return function () {
      const idx = fallbackBackListeners.indexOf(handler);
      if (idx >= 0) fallbackBackListeners.splice(idx, 1);
    };
  }

  function expandParentFolders(pagePath) {
    if (!pagePath || typeof pagePath !== "string") return;
    const parts = pagePath.split("/").filter(Boolean);
    for (let i = 1; i < parts.length; i++) {
      state.expandedFolders.add(parts.slice(0, i).join("/"));
    }
  }

  function syncRoute(page, { replace = false } = {}) {
    const space = page ? page.space : state.activeSpace;
    const params = space && space !== "global" ? { space } : {};
    return sendRouteToHost({
      path: page ? page.path : "",
      params,
      title: page ? page.title || page.path : "Wiki",
      replace: Boolean(replace),
    });
  }

  function sendHeaderToHost(payload) {
    if (hasNativeHeaderApi) {
      return api.host.setHeader(payload).catch(() => {});
    }
    if (hasWebViewHeaderBridge) {
      window.ReactNativeWebView.postMessage(
        JSON.stringify({
          __t3Plugin: 1,
          type: "hostAction",
          id: "hdr_" + ++headerSeq,
          pluginId: api?.pluginId || "wiki",
          pageId: api?.pageId || "wiki",
          action: "setHeader",
          payload: payload || {},
        }),
      );
    }
    return Promise.resolve();
  }

  function subscribeHeaderAction(handler) {
    if (typeof handler !== "function") return function () {};
    if (hasNativeHeaderApi) {
      return api.onHeaderAction(handler);
    }
    if (!hasWebViewHeaderBridge) return function () {};
    fallbackHeaderActionListeners.push(handler);
    if (!headerReceiveWrapped) {
      headerReceiveWrapped = true;
      const prevReceive = window.__t3PluginReceive;
      window.__t3PluginReceive = function (msg) {
        if (typeof prevReceive === "function") {
          prevReceive(msg);
        }
        if (
          msg &&
          msg.__t3Plugin === 1 &&
          msg.type === "headerAction" &&
          typeof msg.actionId === "string" &&
          msg.actionId
        ) {
          for (const fn of fallbackHeaderActionListeners) {
            try {
              fn(msg.actionId);
            } catch (_) {}
          }
        }
      };
    }
    return function () {
      const idx = fallbackHeaderActionListeners.indexOf(handler);
      if (idx >= 0) fallbackHeaderActionListeners.splice(idx, 1);
    };
  }
  const state = {
    spaces: [],
    activeSpace: "global",
    tree: [],
    pages: [],
    tags: [],
    activeTag: "",
    searchQuery: "",
    searchResults: null,
    currentPage: null,
    editing: false,
    dirty: false,
    nativeHeader: canUseNativeHeader && Boolean(window.__t3PluginNativeHeader),
    sidebarOpen: false,
    expandedFolders: new Set(),
    liveEditor: null,
    livePageKey: "",
    sourceMode: false,
    liveDraftTitle: "",
    liveDraftTags: [],
    liveDraftMarkdown: "",
    editVersion: 0,
    saveState: "idle",
    autoSaveTimer: null,
    inFlightSave: null,
    tocTimer: null,
    addingTag: false,
    lastActiveLinkHref: "",
    dashboard: { active: false, pageRef: "", space: "global", path: "" },
  };
  const isDashboardSurface = api?.pageId === "dashboard";
  document.body.classList.toggle("is-dashboard-mode", isDashboardSurface);

  async function applyDashboardPageRef(pageRef) {
    const res = await api.call("workspace.dashboard.set", { pageRef });
    state.dashboard = res;
    if (api?.host && typeof api.host.setDashboard === "function") {
      await api.host.setDashboard({ dashboardPage: res.pageRef || "" }).catch(() => {});
    } else if (canPostRouteFallback) {
      const msg = {
        __t3Plugin: 1,
        type: "hostAction",
        id: "dash_" + ++routeSeq,
        pluginId: api?.pluginId || "wiki",
        pageId: api?.pageId || "wiki",
        action: "setDashboard",
        payload: { dashboardPage: res.pageRef || "" },
      };
      if (window.ReactNativeWebView?.postMessage) {
        window.ReactNativeWebView.postMessage(JSON.stringify(msg));
      } else if (window.parent && window.parent !== window) {
        window.parent.postMessage(msg, "*");
      }
    }
    renderSidebar();
    renderMain();
    return res;
  }

  function openPluginTarget(payload) {
    if (api?.host && typeof api.host.openPlugin === "function") {
      return api.host.openPlugin(payload).catch(() => {});
    }
    if (!canPostRouteFallback) return Promise.resolve();
    const msg = {
      __t3Plugin: 1,
      type: "hostAction",
      id: "opl_" + ++routeSeq,
      pluginId: api?.pluginId || "wiki",
      pageId: api?.pageId || "wiki",
      action: "openPlugin",
      payload: payload || {},
    };
    if (window.ReactNativeWebView?.postMessage) {
      window.ReactNativeWebView.postMessage(JSON.stringify(msg));
    } else if (window.parent && window.parent !== window) {
      window.parent.postMessage(msg, "*");
    }
    return Promise.resolve();
  }

  function openDashboardBoardPickerModal() {
    const body = document.createElement("div");
    const list = document.createElement("div");
    list.className = "ws-dash-picker-list";
    const candidates = [
      { space: "global", path: "boards/dashboard.md", title: "Dashboard (Default Overview)" },
      ...state.pages
        .filter((p) => !(p.space === "global" && p.path === "boards/dashboard.md"))
        .map((p) => ({ space: p.space, path: p.path, title: p.title || p.path })),
    ];
    for (const item of candidates) {
      const ref = `${item.space}:${item.path}`;
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "ws-dash-picker-item";
      btn.innerHTML = `<span>${escapeHtml(item.title)}</span><span class="muted">${state.dashboard?.pageRef === ref ? "★ Active" : escapeHtml(item.path)}</span>`;
      btn.addEventListener("click", async () => {
        closeModal();
        try {
          const res = await applyDashboardPageRef(ref);
          await loadTree(res.space);
          await openPage(res.space, res.path, { syncRoute: false });
          notify(`Dashboard set to ${item.title}`, "success");
        } catch (err) {
          notify(err?.message || String(err), "error");
        }
      });
      list.appendChild(btn);
    }
    body.appendChild(list);
    openModal({
      title: "Select Dashboard board",
      bodyEl: body,
      actions: [
        ...(state.dashboard?.active
          ? [
              {
                label: "Unset Dashboard",
                danger: true,
                onClick: async () => {
                  closeModal();
                  await applyDashboardPageRef("");
                  state.currentPage = null;
                  renderMain();
                  notify("Dashboard disabled", "info");
                },
              },
            ]
          : []),
        { label: "Cancel", onClick: closeModal },
      ],
    });
  }

  const els = {
    sidebar: document.getElementById("sidebar"),
    sidebarBackdrop: document.getElementById("sidebar-backdrop"),
    spaceSelect: document.getElementById("space-select"),
    searchInput: document.getElementById("search-input"),
    tagFilterBar: document.getElementById("tag-filter-bar"),
    sidebarList: document.getElementById("sidebar-list"),
    docPath: document.getElementById("doc-path"),
    docTitle: document.getElementById("doc-title"),
    docTitleInput: document.getElementById("doc-title-input"),
    docActions: document.getElementById("doc-actions"),
    docMeta: document.getElementById("doc-meta"),
    previewPane: document.getElementById("preview-pane"),
    previewContent: document.getElementById("preview-content"),
    liveEditorHost: document.getElementById("live-editor-host"),
    tocPanel: document.getElementById("toc-panel"),
    editorPane: document.getElementById("editor-pane"),
    editorTitle: document.getElementById("editor-title"),
    editorTags: document.getElementById("editor-tags"),
    editorTextarea: document.getElementById("editor-textarea"),
    editorStatus: document.getElementById("editor-status"),
    emptyState: document.getElementById("empty-state"),
    selectionToolbar: document.getElementById("selection-toolbar"),
    tableToolbar: document.getElementById("table-toolbar"),
    btnRefresh: document.getElementById("btn-refresh"),
    btnNew: document.getElementById("btn-new"),
    btnEmptyNew: document.getElementById("btn-empty-new"),
    btnToggleSidebar: document.getElementById("btn-toggle-sidebar"),
    btnCancelEdit: document.getElementById("btn-cancel-edit"),
    btnSave: document.getElementById("btn-save"),
    modalBackdrop: document.getElementById("modal-backdrop"),
    modalTitle: document.getElementById("modal-title"),
    modalBody: document.getElementById("modal-body"),
    modalFooter: document.getElementById("modal-footer"),
  };

  function isWebLiveMode() {
    return !state.nativeHeader && Boolean(window.t3WikiEditor && typeof window.t3WikiEditor.create === "function");
  }

  function pageKey(page) {
    return page ? `${page.space}:${page.path}` : "";
  }

  function syncDraftsFromPage(page) {
    state.liveDraftTitle = page ? page.title || "" : "";
    state.liveDraftTags = page && Array.isArray(page.tags) ? [...page.tags] : [];
    state.liveDraftMarkdown = page ? page.content || "" : "";
  }

  function arraysEqual(a, b) {
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) {
      if (a[i] !== b[i]) return false;
    }
    return true;
  }

  const saveStatusEl = document.createElement("span");
  saveStatusEl.id = "live-save-status";
  saveStatusEl.className = "save-status-pill";

  function updateSaveStatusEl() {
    const labels = {
      idle: "",
      dirty: "Unsaved",
      saving: "Saving…",
      saved: "Saved",
      error: "Save failed",
    };
    const label = labels[state.saveState] || "";
    saveStatusEl.textContent = label;
    saveStatusEl.className = `save-status-pill${state.saveState !== "idle" ? ` is-${state.saveState}` : ""}`;
    saveStatusEl.classList.toggle("hidden", !label);
    if (isWebLiveMode() && state.sourceMode) {
      if (state.saveState === "saving") els.editorStatus.textContent = "Saving…";
      else if (state.saveState === "dirty") els.editorStatus.textContent = "Unsaved changes · Cmd/Ctrl+/ for Live";
      else if (state.saveState === "saved") els.editorStatus.textContent = "Saved · Cmd/Ctrl+/ for Live";
      else if (state.saveState === "error") els.editorStatus.textContent = "Save failed";
      else els.editorStatus.textContent = "Cmd/Ctrl+S to save · Cmd/Ctrl+/ for Live";
    }
  }

  function hideFloatingToolbars() {
    if (els.selectionToolbar) els.selectionToolbar.classList.add("hidden");
    if (els.tableToolbar) els.tableToolbar.classList.add("hidden");
  }

  function positionFloatingToolbar(el, rect, offset = 8) {
    if (!el || !rect) return;
    el.classList.remove("hidden");
    const box = el.getBoundingClientRect();
    const width = box.width || 240;
    const height = box.height || 34;
    const maxLeft = Math.max(8, window.innerWidth - width - 8);
    const desiredLeft = rect.left + rect.width / 2 - width / 2;
    const left = Math.min(maxLeft, Math.max(8, desiredLeft));
    let top = rect.top - height - offset;
    if (top < 8) {
      top = Math.min(window.innerHeight - height - 8, rect.bottom + offset);
    }
    el.style.left = `${Math.round(left)}px`;
    el.style.top = `${Math.round(Math.max(8, top))}px`;
  }

  let selectionButtons = null;
  let toolbarsBuilt = false;

  function openLinkModal() {
    const editor = state.liveEditor;
    if (!editor) return;
    const initialHref = state.lastActiveLinkHref || editor.getActiveState?.().linkHref || "";
    hideFloatingToolbars();
    const body = document.createElement("div");
    const input = document.createElement("input");
    input.className = "input";
    input.type = "url";
    input.placeholder = "https://example.com";
    input.value = initialHref;
    body.appendChild(input);
    const actions = [{ label: "Cancel", onClick: closeModal }];
    if (initialHref) {
      actions.push({
        label: "Remove link",
        danger: true,
        onClick: () => {
          closeModal();
          editor.commands.unsetLink();
        },
      });
    }
    actions.push({
      label: "Apply",
      primary: true,
      onClick: () => {
        const val = input.value.trim();
        closeModal();
        if (val) editor.commands.setLink(val);
        else editor.commands.unsetLink();
      },
    });
    openModal({ title: initialHref ? "Edit link" : "Add link", bodyEl: body, actions });
    setTimeout(() => {
      input.focus();
      input.select();
    }, 10);
  }

  function makeToolbarButton({ label, title, danger, onClick }) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = `toolbar-btn${danger ? " danger" : ""}`;
    btn.textContent = label;
    btn.title = title;
    btn.addEventListener("mousedown", (ev) => {
      ev.preventDefault();
    });
    btn.addEventListener("click", (ev) => {
      ev.preventDefault();
      onClick();
    });
    return btn;
  }

  function makeToolbarSep() {
    const sep = document.createElement("span");
    sep.className = "toolbar-sep";
    return sep;
  }

  function ensureToolbarsBuilt() {
    if (toolbarsBuilt) return;
    toolbarsBuilt = true;
    selectionButtons = {
      bold: makeToolbarButton({ label: "B", title: "Bold", onClick: () => state.liveEditor?.commands.toggleBold() }),
      italic: makeToolbarButton({ label: "I", title: "Italic", onClick: () => state.liveEditor?.commands.toggleItalic() }),
      strike: makeToolbarButton({ label: "S", title: "Strikethrough", onClick: () => state.liveEditor?.commands.toggleStrike() }),
      code: makeToolbarButton({ label: "<>", title: "Inline code", onClick: () => state.liveEditor?.commands.toggleCode() }),
      h2: makeToolbarButton({ label: "H2", title: "Heading 2", onClick: () => state.liveEditor?.commands.toggleHeading(2) }),
      h3: makeToolbarButton({ label: "H3", title: "Heading 3", onClick: () => state.liveEditor?.commands.toggleHeading(3) }),
      bulletList: makeToolbarButton({ label: "•", title: "Bullet list", onClick: () => state.liveEditor?.commands.toggleBulletList() }),
      taskList: makeToolbarButton({ label: "☑", title: "Task list", onClick: () => state.liveEditor?.commands.toggleTaskList() }),
      blockquote: makeToolbarButton({ label: "”", title: "Blockquote", onClick: () => state.liveEditor?.commands.toggleBlockquote() }),
      link: makeToolbarButton({ label: "Link", title: "Link", onClick: openLinkModal }),
      table: makeToolbarButton({ label: "Tbl", title: "Insert table", onClick: () => state.liveEditor?.commands.insertTable() }),
    };
    selectionButtons.bold.style.fontWeight = "700";
    selectionButtons.italic.style.fontStyle = "italic";
    selectionButtons.strike.style.textDecoration = "line-through";
    els.selectionToolbar.append(
      selectionButtons.bold,
      selectionButtons.italic,
      selectionButtons.strike,
      selectionButtons.code,
      makeToolbarSep(),
      selectionButtons.h2,
      selectionButtons.h3,
      makeToolbarSep(),
      selectionButtons.bulletList,
      selectionButtons.taskList,
      selectionButtons.blockquote,
      selectionButtons.link,
      selectionButtons.table,
    );

    els.tableToolbar.append(
      makeToolbarButton({ label: "+ Row", title: "Add row below", onClick: () => state.liveEditor?.commands.addRowAfter() }),
      makeToolbarButton({ label: "+ Col", title: "Add column right", onClick: () => state.liveEditor?.commands.addColumnAfter() }),
      makeToolbarButton({ label: "− Row", title: "Delete row", onClick: () => state.liveEditor?.commands.deleteRow() }),
      makeToolbarButton({ label: "− Col", title: "Delete column", onClick: () => state.liveEditor?.commands.deleteColumn() }),
      makeToolbarSep(),
      makeToolbarButton({
        label: "Delete table",
        title: "Delete table",
        danger: true,
        onClick: () => state.liveEditor?.commands.deleteTable(),
      }),
    );
  }

  function handleLiveSelectionChange(info) {
    if (!isWebLiveMode() || state.sourceMode || !state.currentPage || !info) {
      hideFloatingToolbars();
      return;
    }
    ensureToolbarsBuilt();
    const active = info.active || {};
    state.lastActiveLinkHref = active.linkHref || "";
    for (const key of ["bold", "italic", "strike", "code", "h2", "h3", "bulletList", "taskList", "blockquote", "link"]) {
      if (selectionButtons[key]) {
        selectionButtons[key].classList.toggle("active", Boolean(active[key]));
      }
    }
    if (info.hasSelection && info.selectionRect) {
      positionFloatingToolbar(els.selectionToolbar, info.selectionRect, 8);
    } else {
      els.selectionToolbar.classList.add("hidden");
    }
    if (info.inTable && info.tableRect) {
      positionFloatingToolbar(els.tableToolbar, info.tableRect, info.hasSelection ? 44 : 8);
    } else {
      els.tableToolbar.classList.add("hidden");
    }
  }

  function markLiveDirty() {
    state.editVersion += 1;
    state.dirty = true;
    state.saveState = "dirty";
    updateSaveStatusEl();
    clearTimeout(state.autoSaveTimer);
    state.autoSaveTimer = setTimeout(() => {
      void saveLivePage({ silent: true });
    }, 1200);
  }

  function destroyLiveEditor() {
    clearTimeout(state.tocTimer);
    state.tocTimer = null;
    if (state.liveEditor) {
      state.liveEditor.destroy();
      state.liveEditor = null;
    }
    state.livePageKey = "";
    hideFloatingToolbars();
  }

  function ensureLiveEditor() {
    if (state.liveEditor) return state.liveEditor;
    ensureToolbarsBuilt();
    state.liveEditor = window.t3WikiEditor.create({
      element: els.liveEditorHost,
      markdown: "",
      onChange({ markdown, headings }) {
        state.liveDraftMarkdown = markdown;
        markLiveDirty();
        clearTimeout(state.tocTimer);
        state.tocTimer = setTimeout(() => {
          if (isWebLiveMode() && !state.sourceMode && state.currentPage) {
            renderToc(headings, { live: true });
          }
        }, 250);
      },
      onSelectionChange: handleLiveSelectionChange,
      onOpenWikiLink(target) {
        void resolveWikiLink(target);
      },
      onSaveShortcut() {
        void saveLivePage({ silent: false });
      },
      onToggleSourceShortcut() {
        void toggleSourceMode();
      },
      resolveAssetUrl: (src) => window.t3WorkspaceAddons?.resolveAssetUrl(src),
      onUploadImage: (file) => window.t3WorkspaceAddons?.uploadImageFile(file),
      onUploadFile: (file) => window.t3WorkspaceAddons?.uploadAttachmentFile(file),
      onPreviewImage: (info) => window.t3WorkspaceAddons?.openLightbox(info),
      mountWidgetBlock: (dom, spec, ctrl) => window.t3WorkspaceAddons?.mountWidgetBlock(dom, spec, ctrl),
      mountAttachmentBlock: (dom, attrs, ctrl) => window.t3WorkspaceAddons?.mountAttachmentBlock(dom, attrs, ctrl),
      onOpenAttachment: (info) => window.t3WorkspaceAddons?.openAttachment(info?.src, info?.label),
      onSlashMenuChange: (info) => window.t3WorkspaceAddons?.updateSlashMenu(info, state.liveEditor),
    });
    return state.liveEditor;
  }

  function escapeHtml(text) {
    return String(text ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function slugify(text) {
    return String(text ?? "")
      .toLowerCase()
      .replace(/[^\p{L}\p{N}\s_-]+/gu, "")
      .trim()
      .replace(/\s+/g, "-");
  }

  function safeHref(url) {
    const trimmed = String(url ?? "").trim();
    if (/^(https?:|mailto:|#)/i.test(trimmed)) return trimmed;
    return "";
  }

  function renderInline(raw) {
    let out = escapeHtml(raw);
    const codeTokens = [];
    out = out.replace(/`([^`]+)`/g, (_, code) => {
      const idx = codeTokens.length;
      codeTokens.push(`<code>${code}</code>`);
      return `\u0000CODE${idx}\u0000`;
    });
    out = out.replace(/\[\[([^\]|#]+)(?:#[^\]|]*)?(?:\|([^\]]+))?\]\]/g, (_, target, label) => {
      const cleanTarget = target.trim();
      const text = (label || cleanTarget).trim();
      return `<a href="#" class="wikilink" data-wikilink="${escapeHtml(cleanTarget)}">${escapeHtml(text)}</a>`;
    });
    out = out.replace(/!\[([^\]]*)\]\((t3-asset:\/\/[^)\s]+)\)/g, (_, alt, src) => {
      return `<img class="wiki-image is-loading" data-t3-asset="${escapeHtml(src)}" alt="${escapeHtml(alt)}" />`;
    });
    out = out.replace(/\[([^\]]+)\]\((t3-asset:\/\/[^)\s]+)\)/g, (_, label, src) => {
      return `<a href="#" class="ws-attachment-inline" data-t3-attachment="${escapeHtml(src)}" data-label="${escapeHtml(label)}">📎 ${label}</a>`;
    });
    out = out.replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_, label, href) => {
      const safe = safeHref(href.replace(/&amp;/g, "&"));
      if (!safe) return `${label} (${href})`;
      return `<a href="${escapeHtml(safe)}" target="_blank" rel="noopener noreferrer">${label}</a>`;
    });
    out = out.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
    out = out.replace(/(^|[^*])\*([^*\n]+)\*/g, "$1<em>$2</em>");
    out = out.replace(/~~([^~]+)~~/g, "<del>$1</del>");
    out = out.replace(/\u0000CODE(\d+)\u0000/g, (_, idx) => codeTokens[Number(idx)] || "");
    return out;
  }

  function renderMarkdown(md) {
    const lines = String(md ?? "").replace(/\r\n/g, "\n").split("\n");
    const blocks = [];
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      if (!line.trim()) {
        i++;
        continue;
      }
      if (/^```/.test(line.trim())) {
        const lang = line.trim().slice(3).trim();
        const buf = [];
        i++;
        while (i < lines.length && !/^```/.test(lines[i].trim())) {
          buf.push(lines[i]);
          i++;
        }
        i++;
        if (lang.toLowerCase() === "t3-widget") {
          blocks.push(`<div class="t3-widget-block" data-t3-widget-preview="${escapeHtml(buf.join("\n"))}"></div>`);
          continue;
        }
        blocks.push(
          `<div class="code-block"><button class="copy-code-btn" type="button" data-copy-code="1">Copy</button><pre><code${lang ? ` data-lang="${escapeHtml(lang)}"` : ""}>${escapeHtml(buf.join("\n"))}</code></pre></div>`,
        );
        continue;
      }
      const h = line.match(/^(#{1,6})\s+(.+?)\s*$/);
      if (h) {
        const lvl = h[1].length;
        const slug = slugify(h[2]);
        blocks.push(`<h${lvl} id="${escapeHtml(slug)}">${renderInline(h[2])}</h${lvl}>`);
        i++;
        continue;
      }
      if (/^(?:---|\*\*\*|___)\s*$/.test(line.trim())) {
        blocks.push("<hr />");
        i++;
        continue;
      }
      if (line.startsWith(">")) {
        const buf = [];
        while (i < lines.length && lines[i].startsWith(">")) {
          buf.push(lines[i].replace(/^>\s?/, ""));
          i++;
        }
        blocks.push(`<blockquote>${buf.map(renderInline).join("<br />")}</blockquote>`);
        continue;
      }
      if (
        line.includes("|") &&
        i + 1 < lines.length &&
        /^\s*\|?(?:\s*:?-+:?\s*\|)+\s*:?-+:?\s*\|?\s*$/.test(lines[i + 1])
      ) {
        const splitRow = (r) =>
          r
            .trim()
            .replace(/^\|/, "")
            .replace(/\|$/, "")
            .split("|")
            .map((c) => c.trim());
        const head = splitRow(line);
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].includes("|") && lines[i].trim()) {
          rows.push(splitRow(lines[i]));
          i++;
        }
        blocks.push(
          `<table><thead><tr>${head.map((c) => `<th>${renderInline(c)}</th>`).join("")}</tr></thead><tbody>${rows.map((r) => `<tr>${r.map((c) => `<td>${renderInline(c)}</td>`).join("")}</tr>`).join("")}</tbody></table>`,
        );
        continue;
      }
      if (/^\s*[-*+]\s+/.test(line)) {
        const items = [];
        while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i])) {
          const itemText = lines[i].replace(/^\s*[-*+]\s+/, "");
          const task = itemText.match(/^\[([ xX])\]\s+(.*)$/);
          if (task) {
            const checked = task[1].toLowerCase() === "x" ? " checked" : "";
            items.push(`<li class="task-item"><input type="checkbox" disabled${checked} /> ${renderInline(task[2])}</li>`);
          } else {
            items.push(`<li>${renderInline(itemText)}</li>`);
          }
          i++;
        }
        blocks.push(`<ul>${items.join("")}</ul>`);
        continue;
      }
      if (/^\s*\d+\.\s+/.test(line)) {
        const items = [];
        while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
          items.push(`<li>${renderInline(lines[i].replace(/^\s*\d+\.\s+/, ""))}</li>`);
          i++;
        }
        blocks.push(`<ol>${items.join("")}</ol>`);
        continue;
      }
      const para = [];
      while (
        i < lines.length &&
        lines[i].trim() &&
        !/^(?:```|#{1,6}\s|>|\s*[-*+]\s+|\s*\d+\.\s+)/.test(lines[i])
      ) {
        para.push(lines[i]);
        i++;
      }
      if (para.length === 1) {
        const attMatch = para[0].trim().match(/^\[([^\]]+)\]\((t3-asset:\/\/[^)\s]+)\)$/);
        if (attMatch) {
          blocks.push(
            `<div class="t3-attachment-block" data-t3-attachment-block="${escapeHtml(attMatch[2])}" data-label="${escapeHtml(attMatch[1])}"></div>`,
          );
          continue;
        }
      }
      blocks.push(`<p>${para.map(renderInline).join("<br />")}</p>`);
    }
    return blocks.join("\n");
  }

  function formatDate(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString(undefined, {
      year: "numeric",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
    });
  }

  function notify(message, tone = "info") {
    api?.host?.notify?.({ message, tone }).catch?.(() => {});
  }

  document.body.classList.toggle("has-native-header", state.nativeHeader);

  function setSidebarOpen(open) {
    state.sidebarOpen = Boolean(open);
    els.sidebar.classList.toggle("open", state.sidebarOpen);
    if (els.sidebarBackdrop) {
      els.sidebarBackdrop.classList.toggle("hidden", !state.sidebarOpen);
    }
    syncNativeHeader();
    syncBackOverlayState();
  }

  async function startThreadFromCurrentPage() {
    if (isWebLiveMode() && state.dirty) {
      await flushLiveSave();
    }
    const page = state.currentPage;
    if (!page) return;
    const space = state.spaces.find((s) => s.id === page.space);
    const content = isWebLiveMode()
      ? state.sourceMode
        ? els.editorTextarea.value
        : state.liveEditor
          ? state.liveEditor.getMarkdown()
          : page.content || ""
      : page.content || "";
    const excerpt = content.slice(0, 6000);
    const prompt = `Context from Wiki page "${page.title}" (${page.spaceLabel || page.space} / ${page.path}):\n\n${excerpt}\n\n---\nWhat would you like to do with this?`;
    api.host.startThread({ projectId: space?.projectId, prompt }).catch((err) => {
      notify(err.message || String(err), "error");
    });
  }

  function syncNativeHeader() {
    if (!state.nativeHeader || !canUseNativeHeader) return;
    const page = state.currentPage;
    let payload;
    if (state.showingUsage) {
      payload = {
        title: "Usage & Quotas",
        subtitle: "Workspace / Telemetry",
        actions: [
          { id: "toggle-sidebar", label: "Pages", icon: "menu", selected: state.sidebarOpen },
        ],
      };
    } else if (!page) {
      payload = {
        title: "Wiki",
        subtitle: `${state.pages.length} pages`,
        actions: [
          { id: "new-page", label: "New page", icon: "plus" },
          { id: "refresh", label: "Refresh", icon: "refresh" },
        ],
      };
    } else if (state.editing) {
      payload = {
        title: page.title || "Wiki",
        subtitle: state.dirty ? "Editing · Unsaved changes" : "Editing",
        actions: [
          { id: "cancel-edit", label: "Cancel", icon: "cancel" },
          { id: "save", label: "Save", icon: "save" },
          { id: "toggle-sidebar", label: "Pages", icon: "menu", selected: state.sidebarOpen, overflow: true },
          { id: "preview", label: "Preview", icon: "preview", overflow: true },
        ],
      };
    } else {
      payload = {
        title: page.title || "Wiki",
        subtitle: `${page.spaceLabel || page.space} / ${page.path}`,
        actions: [
          { id: "toggle-sidebar", label: "Pages", icon: "menu", selected: state.sidebarOpen },
          { id: "edit", label: "Edit", icon: "edit" },
          { id: "start-thread", label: "Start thread", icon: "thread", overflow: true },
          { id: "new-page", label: "New page", icon: "plus", overflow: true },
          { id: "rename", label: "Rename", icon: "rename", overflow: true },
          { id: "refresh", label: "Refresh", icon: "refresh", overflow: true },
          { id: "delete", label: "Delete", icon: "delete", overflow: true, destructive: true },
        ],
      };
    }
    sendHeaderToHost(payload);
  }

  function openModal({ title, bodyEl, actions }) {
    els.modalTitle.textContent = title;
    els.modalBody.innerHTML = "";
    els.modalBody.appendChild(bodyEl);
    els.modalFooter.innerHTML = "";
    for (const action of actions) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = `btn btn-sm ${action.primary ? "btn-primary" : ""} ${action.danger ? "btn-danger" : ""}`;
      btn.textContent = action.label;
      btn.addEventListener("click", action.onClick);
      els.modalFooter.appendChild(btn);
    }
    els.modalBackdrop.classList.remove("hidden");
    syncBackOverlayState();
  }

  function closeModal() {
    els.modalBackdrop.classList.add("hidden");
    syncBackOverlayState();
  }

  function promptNewPage() {
    const body = document.createElement("div");
    const pathInput = document.createElement("input");
    pathInput.className = "input";
    pathInput.placeholder = "notes/my-note.md";
    const titleInput = document.createElement("input");
    titleInput.className = "input";
    titleInput.placeholder = "Page title (optional)";
    const hint = document.createElement("div");
    hint.className = "muted";
    hint.textContent = `Space: ${state.spaces.find((s) => s.id === state.activeSpace)?.label || state.activeSpace}`;
    body.append(hint, pathInput, titleInput);
    openModal({
      title: "New Wiki page",
      bodyEl: body,
      actions: [
        { label: "Cancel", onClick: closeModal },
        {
          label: "Create",
          primary: true,
          onClick: async () => {
            const p = pathInput.value.trim();
            if (!p) return;
            closeModal();
            try {
              if (isWebLiveMode() && state.dirty) {
                await flushLiveSave();
              }
              const title = titleInput.value.trim() || p.split("/").pop().replace(/\.md$/i, "");
              const page = await api.call("wiki.write", {
                space: state.activeSpace,
                path: p,
                title,
                content: `# ${title}\n\n`,
              });
              await loadTree(state.activeSpace);
              expandParentFolders(page.path);
              clearTimeout(state.autoSaveTimer);
              state.currentPage = page;
              state.dirty = false;
              state.saveState = "idle";
              state.sourceMode = false;
              state.addingTag = false;
              state.livePageKey = "";
              syncDraftsFromPage(page);
              if (isWebLiveMode()) {
                state.editing = false;
                renderSidebar();
                renderMain();
                state.liveEditor?.focus("end");
              } else {
                setEditing(true);
                renderSidebar();
                renderMain();
              }
              void syncRoute(page, { replace: false });
            } catch (err) {
              notify(err.message || String(err), "error");
            }
          },
        },
      ],
    });
    setTimeout(() => pathInput.focus(), 10);
  }

  function promptRenamePage() {
    if (!state.currentPage) return;
    const body = document.createElement("div");
    const input = document.createElement("input");
    input.className = "input";
    input.value = state.currentPage.path;
    body.appendChild(input);
    openModal({
      title: "Rename / move page",
      bodyEl: body,
      actions: [
        { label: "Cancel", onClick: closeModal },
        {
          label: "Move",
          primary: true,
          onClick: async () => {
            const nextPath = input.value.trim();
            if (!nextPath || nextPath === state.currentPage.path) {
              closeModal();
              return;
            }
            closeModal();
            try {
              if (isWebLiveMode() && state.dirty) {
                await flushLiveSave();
              }
              const moved = await api.call("wiki.rename", {
                space: state.currentPage.space,
                fromPath: state.currentPage.path,
                toPath: nextPath,
              });
              state.currentPage = moved;
              if (isWebLiveMode()) {
                state.livePageKey = pageKey(moved);
              }
              expandParentFolders(moved.path);
              await loadTree(state.activeSpace);
              renderMain();
              void syncRoute(moved, { replace: true });
            } catch (err) {
              notify(err.message || String(err), "error");
            }
          },
        },
      ],
    });
    setTimeout(() => input.focus(), 10);
  }

  function confirmDeletePage() {
    if (!state.currentPage) return;
    const body = document.createElement("div");
    body.textContent = `Delete "${state.currentPage.path}" from disk?`;
    openModal({
      title: "Delete page",
      bodyEl: body,
      actions: [
        { label: "Cancel", onClick: closeModal },
        {
          label: "Delete",
          danger: true,
          onClick: async () => {
            closeModal();
            try {
              clearTimeout(state.autoSaveTimer);
              await api.call("wiki.delete", {
                space: state.currentPage.space,
                path: state.currentPage.path,
              });
              state.currentPage = null;
              state.editing = false;
              state.dirty = false;
              state.sourceMode = false;
              state.saveState = "idle";
              state.livePageKey = "";
              state.addingTag = false;
              syncDraftsFromPage(null);
              hideFloatingToolbars();
              await loadTree(state.activeSpace);
              renderMain();
              void syncRoute(null, { replace: true });
            } catch (err) {
              notify(err.message || String(err), "error");
            }
          },
        },
      ],
    });
  }

  function setEditing(editing) {
    state.editing = editing;
    if (editing && state.currentPage) {
      els.editorTitle.value = state.currentPage.title || "";
      els.editorTags.value = (state.currentPage.tags || []).join(", ");
      els.editorTextarea.value = state.currentPage.content || "";
      state.dirty = false;
      els.editorStatus.textContent = "Cmd/Ctrl+S to save";
    }
    syncBackOverlayState();
  }

  async function saveLivePage({ silent = true } = {}) {
    if (!state.currentPage || !isWebLiveMode()) return true;
    if (state.inFlightSave) {
      await state.inFlightSave;
      if (!state.dirty) return true;
    }
    const targetPage = state.currentPage;
    const targetKey = pageKey(targetPage);
    const version = state.editVersion;
    const title = state.sourceMode ? els.editorTitle.value.trim() : state.liveDraftTitle.trim();
    const tags = state.sourceMode
      ? els.editorTags.value
          .split(",")
          .map((t) => t.trim())
          .filter(Boolean)
      : [...state.liveDraftTags];
    const content = state.sourceMode
      ? els.editorTextarea.value
      : state.liveEditor
        ? state.liveEditor.getMarkdown()
        : state.liveDraftMarkdown;

    state.saveState = "saving";
    updateSaveStatusEl();

    const task = (async () => {
      try {
        const updated = await api.call("wiki.write", {
          space: targetPage.space,
          path: targetPage.path,
          title,
          tags,
          content,
          preserveFrontmatter: true,
        });
        if (pageKey(state.currentPage) === targetKey) {
          state.currentPage = { ...state.currentPage, ...updated };
          if (state.editVersion === version) {
            state.dirty = false;
            state.saveState = "saved";
            if (document.activeElement !== els.docTitleInput) {
              state.liveDraftTitle = updated.title || "";
              els.docTitleInput.value = state.liveDraftTitle;
            }
            state.liveDraftTags = Array.isArray(updated.tags) ? [...updated.tags] : [];
            state.liveDraftMarkdown = updated.content || "";
          } else {
            state.dirty = true;
            state.saveState = "dirty";
            clearTimeout(state.autoSaveTimer);
            state.autoSaveTimer = setTimeout(() => {
              void saveLivePage({ silent: true });
            }, 1200);
          }
          if (!state.addingTag) {
            renderDocMeta(state.currentPage);
          } else {
            const tsEl = els.docMeta.querySelector("[data-updated-at]");
            if (tsEl && updated.updatedAt) {
              tsEl.textContent = `Updated ${formatDate(updated.updatedAt)}`;
            }
          }
          updateSaveStatusEl();
          await loadTree(state.activeSpace).catch(() => {});
          if (!silent) notify("Saved to Wiki", "success");
        }
        return true;
      } catch (err) {
        state.saveState = "error";
        updateSaveStatusEl();
        if (state.sourceMode) els.editorStatus.textContent = err.message || "Save failed";
        notify(err.message || String(err), "error");
        return false;
      }
    })();

    state.inFlightSave = task;
    try {
      return await task;
    } finally {
      if (state.inFlightSave === task) {
        state.inFlightSave = null;
      }
    }
  }

  async function flushLiveSave() {
    clearTimeout(state.autoSaveTimer);
    state.autoSaveTimer = null;
    if (state.inFlightSave) {
      await state.inFlightSave;
    }
    while (isWebLiveMode() && state.dirty && state.currentPage) {
      const ok = await saveLivePage({ silent: true });
      if (!ok) return false;
    }
    return true;
  }

  async function toggleSourceMode() {
    if (!isWebLiveMode() || !state.currentPage) return;
    if (!state.sourceMode) {
      const currentMd = state.liveEditor ? state.liveEditor.getMarkdown() : state.liveDraftMarkdown;
      state.liveDraftMarkdown = currentMd;
      els.editorTitle.value = state.liveDraftTitle;
      els.editorTags.value = state.liveDraftTags.join(", ");
      els.editorTextarea.value = currentMd;
      state.sourceMode = true;
      state.editing = false;
      hideFloatingToolbars();
      updateSaveStatusEl();
      renderMain();
      els.editorTextarea.focus();
      return;
    }
    const nextTitle = els.editorTitle.value;
    const nextTags = els.editorTags.value
      .split(",")
      .map((t) => t.trim())
      .filter(Boolean);
    const nextContent = els.editorTextarea.value;
    const changed =
      nextTitle !== state.liveDraftTitle ||
      !arraysEqual(nextTags, state.liveDraftTags) ||
      nextContent !== state.liveDraftMarkdown;
    state.liveDraftTitle = nextTitle;
    state.liveDraftTags = nextTags;
    state.liveDraftMarkdown = nextContent;
    state.sourceMode = false;
    const editor = ensureLiveEditor();
    editor.setMarkdown(nextContent);
    state.livePageKey = pageKey(state.currentPage);
    if (changed) {
      markLiveDirty();
    }
    updateSaveStatusEl();
    renderMain();
    editor.focus("start");
  }

  async function saveCurrentPage() {
    if (!state.currentPage) return;
    els.editorStatus.textContent = "Saving…";
    try {
      const tags = els.editorTags.value
        .split(",")
        .map((t) => t.trim())
        .filter(Boolean);
      const updated = await api.call("wiki.write", {
        space: state.currentPage.space,
        path: state.currentPage.path,
        title: els.editorTitle.value.trim(),
        tags,
        content: els.editorTextarea.value,
        preserveFrontmatter: true,
      });
      state.currentPage = updated;
      state.dirty = false;
      state.editing = false;
      syncBackOverlayState();
      await loadTree(state.activeSpace);
      renderMain();
      notify("Saved to Wiki", "success");
    } catch (err) {
      els.editorStatus.textContent = err.message || "Save failed";
      notify(err.message || String(err), "error");
    }
  }

  async function openPage(space, pagePath, options = {}) {
    const shouldSyncRoute = options.syncRoute !== false;
    const replaceRoute = Boolean(options.replaceRoute);
    const throwOnError = Boolean(options.throwOnError);
    try {
      if (isWebLiveMode() && state.dirty && state.currentPage) {
        const currentKey = pageKey(state.currentPage);
        if (currentKey !== `${space}:${pagePath}`) {
          await flushLiveSave();
        }
      }
      const page = await api.call("wiki.read", { space, path: pagePath });
      clearTimeout(state.autoSaveTimer);
      state.showingUsage = false;
      state.currentPage = page;
      state.editing = false;
      state.dirty = false;
      state.sourceMode = false;
      state.saveState = "idle";
      state.addingTag = false;
      state.livePageKey = "";
      syncDraftsFromPage(page);
      hideFloatingToolbars();
      expandParentFolders(page.path);
      setSidebarOpen(false);
      renderSidebar();
      renderMain();
      if (shouldSyncRoute) {
        void syncRoute(page, { replace: replaceRoute });
      }
      return page;
    } catch (err) {
      if (throwOnError) throw err;
      notify(err.message || String(err), "error");
      return null;
    }
  }

  async function applyExternalRoute(route) {
    const targetSpace = (route && route.params && route.params.space) || "global";
    const targetPath = (route && (route.path || (route.params && route.params.doc))) || "";
    if (targetPath === "__usage__") {
      if (state.showingUsage) return;
      state.showingUsage = true;
      setSidebarOpen(false);
      renderSidebar();
      renderMain();
      return;
    }
    if (
      !state.showingUsage &&
      ((targetPath === "" && !state.currentPage && targetSpace === state.activeSpace) ||
        (state.currentPage &&
          state.currentPage.space === targetSpace &&
          state.currentPage.path === targetPath))
    ) {
      return;
    }
    state.showingUsage = false;
    if (isWebLiveMode() && state.dirty) {
      await flushLiveSave();
    }
    if (targetSpace !== state.activeSpace) {
      try {
        await loadTree(targetSpace);
      } catch {
        await loadTree("global");
      }
    }
    if (targetPath) {
      await openPage(state.activeSpace, targetPath, { syncRoute: false });
    } else {
      state.showingUsage = false;
      state.currentPage = null;
      state.editing = false;
      state.dirty = false;
      state.sourceMode = false;
      state.saveState = "idle";
      state.livePageKey = "";
      syncDraftsFromPage(null);
      hideFloatingToolbars();
      setSidebarOpen(false);
      renderSidebar();
      renderMain();
      syncBackOverlayState();
    }
  }

  function resolveWikiLink(target) {
    const baseTarget = String(target ?? "").split("#")[0].trim();
    if (!baseTarget) return;
    const clean = baseTarget.toLowerCase().replace(/\.md$/i, "");
    const match = state.pages.find((p) => {
      const noExt = p.path.toLowerCase().replace(/\.(md|markdown)$/i, "");
      const base = noExt.split("/").pop();
      return noExt === clean || base === clean || p.title.toLowerCase() === clean;
    });
    if (match) {
      void openPage(match.space, match.path);
    } else {
      notify(`Page not found: ${baseTarget}`, "warning");
    }
  }

  function renderSpaces() {
    els.spaceSelect.innerHTML = "";
    for (const space of state.spaces) {
      const opt = document.createElement("option");
      opt.value = space.id;
      opt.textContent = space.label;
      if (space.id === state.activeSpace) opt.selected = true;
      els.spaceSelect.appendChild(opt);
    }
  }

  function renderTags() {
    if (!state.tags.length) {
      els.tagFilterBar.classList.add("hidden");
      return;
    }
    els.tagFilterBar.classList.remove("hidden");
    els.tagFilterBar.innerHTML = "";
    for (const item of state.tags.slice(0, 12)) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = `tag-pill ${state.activeTag === item.tag ? "active" : ""}`;
      btn.textContent = `#${item.tag} (${item.count})`;
      btn.addEventListener("click", () => {
        state.activeTag = state.activeTag === item.tag ? "" : item.tag;
        runSearch();
      });
      els.tagFilterBar.appendChild(btn);
    }
  }

  function renderTreeNodes(nodes, container) {
    for (const node of nodes) {
      if (node.type === "folder") {
        const expanded = state.expandedFolders.has(node.path) || nodes.length <= 4;
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "tree-folder-btn";
        btn.textContent = `${expanded ? "▾" : "▸"} ${node.name}`;
        btn.addEventListener("click", () => {
          if (state.expandedFolders.has(node.path)) state.expandedFolders.delete(node.path);
          else state.expandedFolders.add(node.path);
          renderSidebar();
        });
        container.appendChild(btn);
        if (expanded) {
          const children = document.createElement("div");
          children.className = "tree-children";
          renderTreeNodes(node.children, children);
          container.appendChild(children);
        }
      } else {
        const btn = document.createElement("button");
        btn.type = "button";
        const active =
          state.currentPage &&
          state.currentPage.space === node.space &&
          state.currentPage.path === node.path;
        btn.className = `tree-page-btn ${active ? "active" : ""}`;
        const label = document.createElement("span");
        label.className = "tree-page-title";
        const isDash = state.dashboard?.active && state.dashboard.pageRef === `${node.space}:${node.path}`;
        label.textContent = `${isDash ? "★ " : ""}${node.title || node.name}`;
        btn.appendChild(label);
        btn.addEventListener("click", () => openPage(node.space, node.path));
        container.appendChild(btn);
      }
    }
  }

  function renderSidebar() {
    renderTags();
    els.sidebarList.innerHTML = "";
    if (state.searchResults !== null) {
      if (state.searchResults.length === 0) {
        const empty = document.createElement("div");
        empty.className = "muted";
        empty.style.padding = "12px";
        empty.textContent = "No matching pages.";
        els.sidebarList.appendChild(empty);
        return;
      }
      for (const hit of state.searchResults) {
        const btn = document.createElement("button");
        btn.type = "button";
        const active =
          state.currentPage &&
          state.currentPage.space === hit.space &&
          state.currentPage.path === hit.path;
        btn.className = `search-hit ${active ? "active" : ""}`;
        btn.innerHTML = `<div class="search-hit-title">${escapeHtml(hit.title)}</div><div class="search-hit-meta">${escapeHtml(hit.spaceLabel)} · ${escapeHtml(hit.path)}</div>${hit.snippet ? `<div class="search-hit-snippet">${escapeHtml(hit.snippet)}</div>` : ""}`;
        btn.addEventListener("click", () => openPage(hit.space, hit.path));
        els.sidebarList.appendChild(btn);
      }
      return;
    }
    if (!state.tree.length) {
      const empty = document.createElement("div");
      empty.className = "muted";
      empty.style.padding = "12px";
      empty.textContent = "No Markdown pages yet.";
      els.sidebarList.appendChild(empty);
      return;
    }
    renderTreeNodes(state.tree, els.sidebarList);
  }

  function renderToc(headings, { live = false } = {}) {
    const list = Array.isArray(headings) ? headings : [];
    if (list.length >= 2) {
      els.tocPanel.classList.remove("hidden");
      els.tocPanel.innerHTML = `<div class="toc-title">On this page</div>`;
      list.forEach((h, idx) => {
        const a = document.createElement("a");
        a.href = `#${h.slug}`;
        a.textContent = h.text;
        a.style.paddingLeft = `${Math.max(0, (h.level - 1) * 10)}px`;
        a.addEventListener("click", (ev) => {
          ev.preventDefault();
          if (live && state.liveEditor) {
            state.liveEditor.scrollToHeading(typeof h.index === "number" ? h.index : idx);
          } else {
            const target = document.getElementById(h.slug);
            if (target) target.scrollIntoView({ behavior: "smooth", block: "start" });
          }
        });
        els.tocPanel.appendChild(a);
      });
    } else {
      els.tocPanel.classList.add("hidden");
    }
  }

  function renderDocMeta(page) {
    const webLive = isWebLiveMode();
    const tags = webLive ? state.liveDraftTags : page.tags || [];
    const hasMeta = webLive || page.updatedAt || tags.length > 0 || page.sourceThreadId;
    if (!hasMeta) {
      els.docMeta.classList.add("hidden");
      return;
    }
    els.docMeta.classList.remove("hidden");
    els.docMeta.innerHTML = "";
    if (page.updatedAt) {
      const span = document.createElement("span");
      span.setAttribute("data-updated-at", "1");
      span.textContent = `Updated ${formatDate(page.updatedAt)}`;
      els.docMeta.appendChild(span);
    }
    if (page.sourceThreadId) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "tag-pill";
      btn.textContent = "Source session ↗";
      btn.addEventListener("click", () => {
        api.host.openThread({ threadId: page.sourceThreadId }).catch((err) => {
          notify(err.message || String(err), "error");
        });
      });
      els.docMeta.appendChild(btn);
    }
    if (webLive) {
      for (const tag of tags) {
        const pill = document.createElement("span");
        pill.className = "tag-pill-editable";
        const labelBtn = document.createElement("button");
        labelBtn.type = "button";
        labelBtn.className = "tag-label-btn";
        labelBtn.textContent = `#${tag}`;
        labelBtn.addEventListener("click", () => {
          state.activeTag = tag;
          runSearch();
        });
        const removeBtn = document.createElement("button");
        removeBtn.type = "button";
        removeBtn.className = "tag-remove-btn";
        removeBtn.title = `Remove #${tag}`;
        removeBtn.setAttribute("aria-label", `Remove tag ${tag}`);
        removeBtn.textContent = "×";
        removeBtn.addEventListener("click", () => {
          state.liveDraftTags = state.liveDraftTags.filter((t) => t !== tag);
          if (state.sourceMode) els.editorTags.value = state.liveDraftTags.join(", ");
          renderDocMeta(state.currentPage);
          markLiveDirty();
        });
        pill.append(labelBtn, removeBtn);
        els.docMeta.appendChild(pill);
      }
      if (state.addingTag) {
        const input = document.createElement("input");
        input.type = "text";
        input.className = "tag-add-input";
        input.placeholder = "tag name";
        input.setAttribute("aria-label", "New tag");
        let committed = false;
        const commit = (apply) => {
          if (committed) return;
          committed = true;
          const next = input.value.trim().replace(/^#+/, "");
          state.addingTag = false;
          if (apply && next && !state.liveDraftTags.includes(next)) {
            state.liveDraftTags = [...state.liveDraftTags, next];
            if (state.sourceMode) els.editorTags.value = state.liveDraftTags.join(", ");
            markLiveDirty();
          }
          renderDocMeta(state.currentPage);
        };
        input.addEventListener("keydown", (ev) => {
          if (ev.key === "Enter") {
            ev.preventDefault();
            commit(true);
          } else if (ev.key === "Escape") {
            ev.preventDefault();
            commit(false);
          }
        });
        input.addEventListener("blur", () => commit(true));
        els.docMeta.appendChild(input);
        setTimeout(() => input.focus(), 0);
      } else {
        const addBtn = document.createElement("button");
        addBtn.type = "button";
        addBtn.className = "tag-add-btn";
        addBtn.textContent = "+ tag";
        addBtn.addEventListener("click", () => {
          state.addingTag = true;
          renderDocMeta(state.currentPage);
        });
        els.docMeta.appendChild(addBtn);
      }
    } else {
      for (const tag of tags) {
        const pill = document.createElement("button");
        pill.type = "button";
        pill.className = "tag-pill";
        pill.textContent = `#${tag}`;
        pill.addEventListener("click", () => {
          state.activeTag = tag;
          runSearch();
        });
        els.docMeta.appendChild(pill);
      }
    }
  }

  function renderMain() {
    const usagePane = document.getElementById("usage-pane");
    const usageContent = document.getElementById("usage-content");
    const btnUsage = document.getElementById("btn-usage-view");
    if (btnUsage) btnUsage.classList.toggle("active", Boolean(state.showingUsage));
    if (state.showingUsage) {
      document.body.classList.remove("is-list-view");
      els.docActions.innerHTML = "";
      els.docTitle.classList.remove("hidden");
      els.docTitleInput.classList.add("hidden");
      els.docTitle.textContent = "Usage & Quotas";
      els.docPath.textContent = "Workspace / Telemetry";
      els.docMeta.classList.add("hidden");
      els.previewPane.classList.add("hidden");
      els.editorPane.classList.add("hidden");
      els.emptyState.classList.add("hidden");
      if (usagePane) usagePane.classList.remove("hidden");
      hideFloatingToolbars();
      void window.t3WorkspaceAddons?.renderUsageView(usageContent);
      syncNativeHeader();
      return;
    }
    if (usagePane) usagePane.classList.add("hidden");

    const page = state.currentPage;
    const webLive = isWebLiveMode();
    els.docActions.innerHTML = "";
    if (state.showingUsage) {
      payload = {
        title: "Usage & Quotas",
        subtitle: "Workspace / Telemetry",
        actions: [
          { id: "toggle-sidebar", label: "Pages", icon: "menu", selected: state.sidebarOpen },
        ],
      };
    } else if (!page) {
      document.body.classList.add("is-list-view");
      els.docTitle.classList.remove("hidden");
      els.docTitleInput.classList.add("hidden");
      els.docTitle.textContent = isDashboardSurface ? "Dashboard" : "Wiki";
      els.docPath.textContent = "";
      els.docMeta.classList.add("hidden");
      els.previewPane.classList.add("hidden");
      els.editorPane.classList.add("hidden");
      els.emptyState.classList.remove("hidden");
      if (isDashboardSurface) {
        els.emptyState.innerHTML = `<div class="ws-dash-empty">
          <p class="empty-title">Dashboard Slot Ready</p>
          <p class="muted">No board pinned yet. Ask any session to create a Workspace board (e.g. Working Sessions, GitHub PRs/Issues/Notifications, or live metrics) and set it as Dashboard, or pick an existing Workspace page.</p>
          <div style="display:flex;gap:8px;flex-wrap:wrap;justify-content:center;">
            <button type="button" id="btn-choose-dash-board" class="btn btn-primary btn-sm">Choose Workspace Page…</button>
            <button type="button" id="btn-open-workspace" class="btn btn-sm">Open Workspace</button>
          </div>
        </div>`;
        els.emptyState.querySelector("#btn-choose-dash-board")?.addEventListener("click", () => {
          openDashboardBoardPickerModal();
        });
        els.emptyState.querySelector("#btn-open-workspace")?.addEventListener("click", () => {
          void openPluginTarget({ pluginId: "wiki", pageId: "wiki" });
        });
      }
      hideFloatingToolbars();
      syncNativeHeader();
      return;
    }
    document.body.classList.remove("is-list-view");
    els.emptyState.classList.add("hidden");
    els.docPath.textContent = `${page.spaceLabel || page.space} / ${page.path}`;

    if (webLive) {
      els.docTitle.classList.add("hidden");
      els.docTitleInput.classList.remove("hidden");
      if (document.activeElement !== els.docTitleInput) {
        els.docTitleInput.value = state.liveDraftTitle;
      }
      updateSaveStatusEl();

      const btnSource = document.createElement("button");
      btnSource.type = "button";
      btnSource.className = `btn btn-sm ${state.sourceMode ? "btn-primary" : ""}`;
      btnSource.textContent = state.sourceMode ? "Live" : "Source";
      btnSource.title = "Toggle Markdown source (Cmd/Ctrl+/)";
      btnSource.addEventListener("click", () => {
        void toggleSourceMode();
      });

      const btnStart = document.createElement("button");
      btnStart.type = "button";
      btnStart.className = "btn btn-sm";
      btnStart.textContent = "Start thread";
      btnStart.addEventListener("click", () => {
        void startThreadFromCurrentPage();
      });

      const btnRename = document.createElement("button");
      btnRename.type = "button";
      btnRename.className = "btn btn-sm";
      btnRename.textContent = "Rename";
      btnRename.addEventListener("click", promptRenamePage);

      const btnDelete = document.createElement("button");
      btnDelete.type = "button";
      btnDelete.className = "btn btn-sm btn-danger";
      btnDelete.textContent = "Delete";
      btnDelete.addEventListener("click", confirmDeletePage);

      const isCurrentDashboard =
        state.dashboard?.active && state.dashboard.pageRef === `${page.space}:${page.path}`;

      if (isDashboardSurface) {
        els.docActions.append(saveStatusEl);
        if (!state.sourceMode) {
          const btnAddCard = document.createElement("button");
          btnAddCard.type = "button";
          btnAddCard.className = "btn btn-primary btn-sm";
          btnAddCard.textContent = "+ Add Card";
          btnAddCard.addEventListener("mousedown", (ev) => ev.preventDefault());
          btnAddCard.addEventListener("click", () => {
            window.t3WorkspaceAddons?.openBlockPickerAtCursor(state.liveEditor, btnAddCard);
          });
          els.docActions.append(btnAddCard);
        }
        const btnSwitch = document.createElement("button");
        btnSwitch.type = "button";
        btnSwitch.className = "btn btn-sm";
        btnSwitch.textContent = "Switch Board…";
        btnSwitch.addEventListener("click", openDashboardBoardPickerModal);
        const btnOpenWs = document.createElement("button");
        btnOpenWs.type = "button";
        btnOpenWs.className = "btn btn-sm";
        btnOpenWs.textContent = "Open in Workspace";
        btnOpenWs.addEventListener("click", () => {
          void openPluginTarget({
            pluginId: "wiki",
            pageId: "wiki",
            path: page.path,
            params: page.space !== "global" ? { space: page.space } : {},
          });
        });
        els.docActions.append(btnSwitch, btnOpenWs);
      } else {
        const btnDash = document.createElement("button");
        btnDash.type = "button";
        btnDash.className = `btn btn-sm ${isCurrentDashboard ? "btn-primary" : ""}`;
        btnDash.textContent = isCurrentDashboard ? "★ Dashboard" : "☆ Set as Dashboard";
        btnDash.title = isCurrentDashboard
          ? "Click to unset as the home Dashboard"
          : "Pin this page as the app home Dashboard";
        btnDash.addEventListener("click", async () => {
          try {
            if (isCurrentDashboard) {
              await applyDashboardPageRef("");
              notify("Unset as Dashboard", "info");
            } else {
              await applyDashboardPageRef(`${page.space}:${page.path}`);
              notify(`Set "${page.title || page.path}" as Dashboard`, "success");
            }
          } catch (err) {
            notify(err?.message || String(err), "error");
          }
        });

        els.docActions.append(saveStatusEl, btnDash, btnSource);
        if (!state.sourceMode) {
          const btnBlock = document.createElement("button");
          btnBlock.type = "button";
          btnBlock.className = "btn btn-sm";
          btnBlock.textContent = "+ Block";
          btnBlock.title = "Insert image, live chart, metric, Kanban, or block (or type /)";
          btnBlock.addEventListener("mousedown", (ev) => ev.preventDefault());
          btnBlock.addEventListener("click", () => {
            window.t3WorkspaceAddons?.openBlockPickerAtCursor(state.liveEditor, btnBlock);
          });
          els.docActions.append(btnBlock);

          const btnTable = document.createElement("button");
          btnTable.type = "button";
          btnTable.className = "btn btn-sm";
          btnTable.textContent = "+ Table";
          btnTable.title = "Insert table";
          btnTable.addEventListener("mousedown", (ev) => ev.preventDefault());
          btnTable.addEventListener("click", () => {
            state.liveEditor?.commands.insertTable();
          });
          els.docActions.append(btnTable);
        }
        els.docActions.append(btnStart, btnRename, btnDelete);
      }
      renderDocMeta(page);

      if (state.sourceMode) {
        hideFloatingToolbars();
        els.previewPane.classList.add("hidden");
        els.editorPane.classList.remove("hidden");
        syncNativeHeader();
        return;
      }

      els.editorPane.classList.add("hidden");
      els.previewPane.classList.remove("hidden");
      els.previewContent.classList.add("hidden");
      els.liveEditorHost.classList.remove("hidden");
      const editor = ensureLiveEditor();
      const key = pageKey(page);
      if (state.livePageKey !== key) {
        editor.setMarkdown(state.liveDraftMarkdown);
        state.livePageKey = key;
      }
      renderToc(editor.getHeadings(), { live: true });
      syncNativeHeader();
      return;
    }

    // Mobile / fallback Preview & Edit flow (unchanged).
    hideFloatingToolbars();
    els.docTitle.classList.remove("hidden");
    els.docTitleInput.classList.add("hidden");
    els.liveEditorHost.classList.add("hidden");
    els.previewContent.classList.remove("hidden");
    els.docTitle.textContent = page.title;

    const btnStart = document.createElement("button");
    btnStart.type = "button";
    btnStart.className = "btn btn-sm";
    btnStart.textContent = "Start thread";
    btnStart.addEventListener("click", () => {
      void startThreadFromCurrentPage();
    });

    const btnEdit = document.createElement("button");
    btnEdit.type = "button";
    btnEdit.className = `btn btn-sm ${state.editing ? "" : "btn-primary"}`;
    btnEdit.textContent = state.editing ? "Preview" : "Edit";
    btnEdit.addEventListener("click", () => {
      setEditing(!state.editing);
      renderMain();
    });

    const btnRename = document.createElement("button");
    btnRename.type = "button";
    btnRename.className = "btn btn-sm";
    btnRename.textContent = "Rename";
    btnRename.addEventListener("click", promptRenamePage);

    const btnDelete = document.createElement("button");
    btnDelete.type = "button";
    btnDelete.className = "btn btn-sm btn-danger";
    btnDelete.textContent = "Delete";
    btnDelete.addEventListener("click", confirmDeletePage);

    els.docActions.append(btnStart, btnEdit, btnRename, btnDelete);
    renderDocMeta(page);

    if (state.editing) {
      els.previewPane.classList.add("hidden");
      els.editorPane.classList.remove("hidden");
      syncNativeHeader();
      return;
    }

    els.editorPane.classList.add("hidden");
    els.previewPane.classList.remove("hidden");
    els.previewContent.innerHTML = renderMarkdown(page.content);
    els.previewContent.querySelectorAll("[data-t3-widget-preview]").forEach((el) => {
      let spec = {};
      try {
        spec = JSON.parse(el.getAttribute("data-t3-widget-preview") || "{}");
      } catch {}
      window.t3WorkspaceAddons?.mountWidgetBlock(el, spec, { deleteBlock() {} });
    });
    els.previewContent.querySelectorAll("img[data-t3-asset]").forEach((img) => {
      const src = img.getAttribute("data-t3-asset") || "";
      window.t3WorkspaceAddons?.resolveAssetUrl(src).then((url) => {
        if (url) {
          img.src = url;
          img.classList.remove("is-loading");
          img.addEventListener("click", () => window.t3WorkspaceAddons?.openLightbox({ src: url, alt: img.alt }));
        }
      }).catch(() => img.classList.add("is-error"));
    });
    els.previewContent.querySelectorAll("[data-t3-attachment-block]").forEach((el) => {
      const src = el.getAttribute("data-t3-attachment-block") || "";
      const label = el.getAttribute("data-label") || "";
      window.t3WorkspaceAddons?.mountAttachmentBlock(el, { src, label }, {});
    });
    els.previewContent.querySelectorAll("a[data-t3-attachment]").forEach((el) => {
      el.addEventListener("click", (ev) => {
        ev.preventDefault();
        const src = el.getAttribute("data-t3-attachment") || "";
        const label = el.getAttribute("data-label") || el.textContent || "";
        void window.t3WorkspaceAddons?.openAttachment(src, label);
      });
    });
    els.previewContent.querySelectorAll("[data-wikilink]").forEach((el) => {
      el.addEventListener("click", (ev) => {
        ev.preventDefault();
        resolveWikiLink(el.getAttribute("data-wikilink"));
      });
    });
    els.previewContent.querySelectorAll("[data-copy-code]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const code = btn.parentElement.querySelector("code")?.textContent || "";
        try {
          await navigator.clipboard.writeText(code);
          btn.textContent = "Copied";
          setTimeout(() => (btn.textContent = "Copy"), 1200);
        } catch {
          btn.textContent = "Failed";
        }
      });
    });

    renderToc(page.headings || [], { live: false });
    syncNativeHeader();
  }

  let searchTimer = null;
  async function runSearch() {
    const query = els.searchInput.value.trim();
    state.searchQuery = query;
    if (!query && !state.activeTag) {
      state.searchResults = null;
      renderSidebar();
      return;
    }
    try {
      const res = await api.call("wiki.search", {
        query,
        tag: state.activeTag || undefined,
      });
      state.searchResults = res.results || [];
      renderSidebar();
    } catch (err) {
      notify(err.message || String(err), "error");
    }
  }

  async function loadTree(spaceId) {
    const res = await api.call("wiki.tree", spaceId ? { space: spaceId } : {});
    state.spaces = res.spaces || [];
    state.activeSpace = res.activeSpace || "global";
    state.pages = res.pages || [];
    state.tree = res.tree || [];
    state.tags = res.tags || [];
    renderSpaces();
    renderSidebar();
  }

  els.spaceSelect.addEventListener("change", async () => {
    if (isWebLiveMode() && state.dirty) {
      await flushLiveSave();
    }
    state.activeTag = "";
    state.searchResults = null;
    els.searchInput.value = "";
    await loadTree(els.spaceSelect.value);
    state.currentPage = null;
    state.editing = false;
    state.dirty = false;
    state.sourceMode = false;
    state.saveState = "idle";
    state.livePageKey = "";
    syncDraftsFromPage(null);
    hideFloatingToolbars();
    renderMain();
    void syncRoute(null, { replace: false });
  });
  els.searchInput.addEventListener("input", () => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(runSearch, 150);
  });
  els.btnRefresh.addEventListener("click", () => loadTree(state.activeSpace));
  const btnUsageView = document.getElementById("btn-usage-view");
  if (btnUsageView) {
    btnUsageView.addEventListener("click", () => {
      state.showingUsage = true;
      setSidebarOpen(false);
      renderSidebar();
      renderMain();
      void sendRouteToHost({
        path: "__usage__",
        params: {},
        title: "Usage & Quotas",
        replace: false,
      });
    });
  }
  els.sidebarList.addEventListener("click", () => {
    if (state.showingUsage) state.showingUsage = false;
  }, true);
  els.btnNew.addEventListener("click", promptNewPage);
  els.btnEmptyNew.addEventListener("click", promptNewPage);
  els.btnToggleSidebar.addEventListener("click", () => {
    setSidebarOpen(!state.sidebarOpen);
  });
  if (els.sidebarBackdrop) {
    els.sidebarBackdrop.addEventListener("click", () => {
      setSidebarOpen(false);
    });
  }
  els.docTitleInput.addEventListener("input", () => {
    if (!isWebLiveMode() || !state.currentPage) return;
    state.liveDraftTitle = els.docTitleInput.value;
    if (state.sourceMode) els.editorTitle.value = state.liveDraftTitle;
    markLiveDirty();
  });
  els.docTitleInput.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") {
      ev.preventDefault();
      if (isWebLiveMode() && !state.sourceMode) {
        state.liveEditor?.focus("start");
      }
    }
  });
  document.getElementById("btn-attach-file")?.addEventListener("click", () => {
    window.t3WorkspaceAddons?.pickAndInsertFilesIntoTextarea(els.editorTextarea, handleEditorFieldInput);
  });
  els.btnCancelEdit.addEventListener("click", () => {
    if (isWebLiveMode()) {
      clearTimeout(state.autoSaveTimer);
      syncDraftsFromPage(state.currentPage);
      state.dirty = false;
      state.saveState = "idle";
      state.sourceMode = false;
      state.livePageKey = "";
      renderMain();
      return;
    }
    state.dirty = false;
    setEditing(false);
    renderMain();
  });
  els.btnSave.addEventListener("click", async () => {
    if (isWebLiveMode()) {
      const ok = await saveLivePage({ silent: false });
      if (ok && state.sourceMode) {
        state.sourceMode = false;
        state.livePageKey = "";
        renderMain();
      }
      return;
    }
    await saveCurrentPage();
  });
  function handleEditorFieldInput() {
    if (isWebLiveMode() && state.sourceMode) {
      state.liveDraftTitle = els.editorTitle.value;
      state.liveDraftTags = els.editorTags.value
        .split(",")
        .map((t) => t.trim())
        .filter(Boolean);
      state.liveDraftMarkdown = els.editorTextarea.value;
      markLiveDirty();
      return;
    }
    const wasDirty = state.dirty;
    state.dirty = true;
    els.editorStatus.textContent = "Unsaved changes";
    if (!wasDirty) syncNativeHeader();
  }
  els.editorTitle.addEventListener("input", handleEditorFieldInput);
  els.editorTags.addEventListener("input", handleEditorFieldInput);
  els.editorTextarea.addEventListener("input", handleEditorFieldInput);
  els.previewPane.addEventListener("scroll", hideFloatingToolbars, { passive: true });
  window.addEventListener("resize", hideFloatingToolbars);
  els.modalBackdrop.addEventListener("click", (ev) => {
    if (ev.target === els.modalBackdrop) closeModal();
  });
  window.addEventListener("keydown", (ev) => {
    if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === "s") {
      if (isWebLiveMode() && state.currentPage) {
        ev.preventDefault();
        void saveLivePage({ silent: false });
      } else if (state.editing) {
        ev.preventDefault();
        void saveCurrentPage();
      }
      return;
    }
    if ((ev.metaKey || ev.ctrlKey) && ev.key === "/" && isWebLiveMode() && state.currentPage) {
      ev.preventDefault();
      void toggleSourceMode();
    }
  });

  async function init() {
    if (!api) {
      els.docTitle.textContent = "Wiki plugin unavailable";
      return;
    }
    if (canUseNativeHeader) {
      if (typeof api.onContextChange === "function") {
        api.onContextChange((ctx) => {
          const next = canUseNativeHeader && Boolean(ctx && ctx.nativeHeader);
          if (next !== state.nativeHeader) {
            state.nativeHeader = next;
            document.body.classList.toggle("has-native-header", next);
            if (next) {
              clearTimeout(state.autoSaveTimer);
              destroyLiveEditor();
              state.sourceMode = false;
            }
            renderMain();
          }
          syncNativeHeader();
        });
      }
      subscribeHeaderAction((actionId) => {
        if (actionId === "toggle-sidebar") {
          setSidebarOpen(!state.sidebarOpen);
        } else if (actionId === "edit") {
          setSidebarOpen(false);
          setEditing(true);
          renderMain();
        } else if (actionId === "preview") {
          setEditing(false);
          renderMain();
        } else if (actionId === "cancel-edit") {
          state.dirty = false;
          setEditing(false);
          renderMain();
        } else if (actionId === "save") {
          void saveCurrentPage();
        } else if (actionId === "start-thread") {
          startThreadFromCurrentPage();
        } else if (actionId === "new-page") {
          setSidebarOpen(false);
          promptNewPage();
        } else if (actionId === "rename") {
          setSidebarOpen(false);
          promptRenamePage();
        } else if (actionId === "delete") {
          setSidebarOpen(false);
          confirmDeletePage();
        } else if (actionId === "refresh") {
          void loadTree(state.activeSpace);
        }
      });
    }
    subscribeRouteChange((route) => {
      if (initialized) void applyExternalRoute(route);
    });
    subscribeBack(() => {
      const lb = document.getElementById("lightbox");
      const fp = document.getElementById("file-preview-backdrop");
      if (lb && !lb.classList.contains("hidden")) {
        window.t3WorkspaceAddons?.closeLightbox?.();
      } else if (fp && !fp.classList.contains("hidden")) {
        window.t3WorkspaceAddons?.closeFilePreview?.();
      } else if (els.modalBackdrop && !els.modalBackdrop.classList.contains("hidden")) {
        closeModal();
      } else if (state.sidebarOpen) {
        setSidebarOpen(false);
      } else if (state.editing) {
        setEditing(false);
        renderMain();
      }
      syncBackOverlayState();
    });
    syncNativeHeader();
    try {
      const ctx = await Promise.race([
        api.getContext().catch(() => null),
        new Promise((resolve) => setTimeout(() => resolve(null), 1500)),
      ]);
      try {
        state.dashboard = await api.call("workspace.dashboard.get", {});
      } catch {
        state.dashboard = { active: false, pageRef: "", space: "global", path: "" };
      }
      if (isDashboardSurface) {
        const refreshDashboardSlotIfChanged = async () => {
          if (document.hidden || !isDashboardSurface || state.dirty || state.editing || state.sourceMode) {
            return;
          }
          try {
            const nextDash = await api.call("workspace.dashboard.get", {});
            if (nextDash.pageRef !== state.dashboard.pageRef) {
              state.dashboard = nextDash;
              if (nextDash.active && nextDash.path) {
                await loadTree(nextDash.space || "global").catch(() => {});
                await openPage(nextDash.space || "global", nextDash.path, {
                  syncRoute: false,
                  replaceRoute: true,
                  throwOnError: true,
                }).catch(() => {
                  state.currentPage = null;
                  renderMain();
                });
              } else {
                state.currentPage = null;
                renderMain();
              }
            } else if (nextDash.active && state.currentPage) {
              const latest = await api.call("wiki.read", {
                space: state.currentPage.space,
                path: state.currentPage.path,
              });
              if (
                latest.updatedAt !== state.currentPage.updatedAt ||
                latest.content !== state.currentPage.content
              ) {
                state.currentPage = latest;
                syncDraftsFromPage(latest);
                state.livePageKey = "";
                renderMain();
              }
            }
          } catch {}
        };
        window.addEventListener("focus", () => {
          void refreshDashboardSlotIfChanged();
        });
        document.addEventListener("visibilitychange", () => {
          if (!document.hidden) void refreshDashboardSlotIfChanged();
        });
        if (state.dashboard?.active && state.dashboard.path) {
          await loadTree(state.dashboard.space || "global").catch(() => loadTree());
          try {
            await openPage(state.dashboard.space || "global", state.dashboard.path, {
              syncRoute: false,
              replaceRoute: true,
              throwOnError: true,
            });
          } catch {
            state.currentPage = null;
            renderMain();
          }
        } else {
          await loadTree("global").catch(() => {});
          renderMain();
        }
        return;
      }
      const desiredSpace = (ctx && ctx.route && ctx.route.params && ctx.route.params.space) || "global";
      const desiredPath =
        (ctx && ctx.route && (ctx.route.path || (ctx.route.params && ctx.route.params.doc))) || "";
      try {
        await loadTree(desiredSpace);
      } catch {
        await loadTree();
      }
      if (desiredPath) {
        try {
          await openPage(state.activeSpace, desiredPath, {
            syncRoute: true,
            replaceRoute: true,
            throwOnError: true,
          });
        } catch {
          if (state.pages.length > 0) {
            const welcome = state.pages.find((p) => /welcome\.md$/i.test(p.path)) || state.pages[0];
            await openPage(welcome.space, welcome.path, { syncRoute: true, replaceRoute: true });
          } else {
            renderMain();
            void syncRoute(null, { replace: true });
          }
        }
      } else {
        renderMain();
        void syncRoute(null, { replace: true });
      }
    } catch (err) {
      els.docTitle.textContent = "Failed to load Wiki";
      notify(err.message || String(err), "error");
      renderMain();
    } finally {
      initialized = true;
    }
  }

  init();
})();
