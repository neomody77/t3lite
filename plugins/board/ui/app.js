(function () {
  const plugin = window.t3Plugin;
  const isNative = Boolean(window.ReactNativeWebView);
  if (isNative) document.body.classList.add("has-native-header");

  const SERIES_COLORS = ["#2563eb", "#16a34a", "#d97706", "#7c3aed", "#dc2626", "#0d9488"];
  const PRIORITY_DOT = { low: "info", medium: "ok", high: "warn", urgent: "error" };

  const state = {
    boards: [],
    boardId: null,
    board: null,
    meta: { cliPath: "~/.local/share/t3lite/plugins/board/cli.mjs", projects: [], providers: [], cronAvailable: false },
    cronJobs: [],
    cronAvailable: false,
    refreshSec: 30,
    refreshTimer: null,
    editingWidgetId: null,
    editingCardWidgetId: null,
    editingCardId: null,
    busyCronIds: new Set(),
  };

  const $ = (id) => document.getElementById(id);

  function esc(val) {
    return String(val ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
  }

  function showError(msg) {
    const el = $("banner");
    if (!msg) {
      el.classList.add("hidden");
      el.textContent = "";
      return;
    }
    el.textContent = msg;
    el.classList.remove("hidden");
  }

  function notify(message, tone = "info") {
    plugin?.host?.notify?.({ message, tone }).catch(() => {});
  }

  function fmtTime(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso);
    return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  }

  function fmtShortTime(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "";
    return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  }

  function dotClass(status) {
    if (status === "ok" || status === "succeeded" || status === "success") return "dot-ok";
    if (status === "warn" || status === "running") return "dot-warn";
    if (status === "error" || status === "failed" || status === "timeout") return "dot-error";
    return "dot-info";
  }

  function openModal(id) {
    $(id).classList.remove("hidden");
  }

  function closeModal(id) {
    $(id).classList.add("hidden");
  }

  function pushRoute() {
    if (!plugin?.host?.setRoute || !state.boardId) return;
    plugin.host.setRoute({ params: { boardId: state.boardId } }).catch(() => {});
  }

  function syncNativeHeader() {
    if (!isNative || !plugin?.host?.setHeader) return;
    const actions = [
      { id: "boards", label: "Boards", icon: "menu" },
      { id: "refresh", label: "Refresh", icon: "refresh" },
      { id: "new-widget", label: "Widget", icon: "plus", overflow: true },
      { id: "automation", label: "Automation", icon: "edit", overflow: true },
      { id: "new-board", label: "New Board", icon: "plus", overflow: true },
    ];
    plugin.host
      .setHeader({
        title: state.board ? state.board.name : "Boards",
        subtitle: state.board ? `${state.board.widgets.length} widgets` : `${state.boards.length} boards`,
        actions,
      })
      .catch(() => {});
  }

  function resetAutoRefresh() {
    if (state.refreshTimer) {
      clearInterval(state.refreshTimer);
      state.refreshTimer = null;
    }
    $("select-refresh").value = String(state.refreshSec);
    if (state.refreshSec > 0 && state.boardId) {
      state.refreshTimer = setInterval(() => {
        if (document.visibilityState === "hidden") return;
        void loadBoard(state.boardId, { silent: true });
      }, state.refreshSec * 1000);
    }
  }

  async function rpc(method, params = {}) {
    if (!plugin?.call) throw new Error("Plugin bridge unavailable");
    return plugin.call(method, params);
  }

  async function loadMeta() {
    try {
      const meta = await rpc("board.meta", {});
      if (meta) {
        state.meta = { ...state.meta, ...meta };
        state.cronAvailable = Boolean(meta.cronAvailable);
      }
    } catch {
      // Keep fallback meta
    }
  }

  async function loadBoards(preferredId) {
    try {
      const res = await rpc("board.list", {});
      state.boards = Array.isArray(res?.boards) ? res.boards : [];
      const targetId =
        (preferredId && state.boards.some((b) => b.id === preferredId) && preferredId) ||
        (state.boardId && state.boards.some((b) => b.id === state.boardId) && state.boardId) ||
        state.boards[0]?.id ||
        null;
      state.boardId = targetId;
      renderTabs();
      if (targetId) {
        await loadBoard(targetId);
      } else {
        state.board = null;
        renderBoard();
        syncNativeHeader();
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  }

  async function loadBoard(boardId, { silent = false } = {}) {
    if (!boardId) return;
    try {
      const res = await rpc("board.get", { boardId });
      if (res?.board) {
        state.board = res.board;
        state.boardId = res.board.id;
        if (!silent && Number.isFinite(Number(res.board.refreshSec))) {
          state.refreshSec = Number(res.board.refreshSec);
          resetAutoRefresh();
        }
        if (typeof res.board.cronAvailable === "boolean") {
          state.cronAvailable = res.board.cronAvailable;
        }
        showError("");
        renderTabs();
        renderBoard();
        syncNativeHeader();
      }
    } catch (err) {
      if (!silent) showError(err instanceof Error ? err.message : String(err));
    }
  }

  function renderTabs() {
    const nav = $("board-tabs");
    nav.innerHTML = state.boards
      .map(
        (b) =>
          `<button class="tab-btn ${b.id === state.boardId ? "is-active" : ""}" type="button" data-board-id="${esc(b.id)}">${esc(b.name)}</button>`,
      )
      .join("");
    nav.querySelectorAll("[data-board-id]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const id = btn.dataset.boardId;
        if (id && id !== state.boardId) {
          state.boardId = id;
          pushRoute();
          void loadBoard(id);
        }
      });
    });
  }

  function renderSparklineSvg(history, status) {
    if (!Array.isArray(history) || history.length < 2) return "";
    const w = 260;
    const h = 42;
    const vals = history.map((p) => Number(p.value)).filter((v) => Number.isFinite(v));
    if (vals.length < 2) return "";
    const min = Math.min(...vals);
    const max = Math.max(...vals);
    const span = max - min || 1;
    const pts = vals.map((v, i) => {
      const x = (i / (vals.length - 1)) * w;
      const y = h - 4 - ((v - min) / span) * (h - 8);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    });
    const stroke =
      status === "ok"
        ? "var(--t3-ok)"
        : status === "warn"
          ? "var(--t3-warn)"
          : status === "error"
            ? "var(--t3-danger)"
            : "var(--t3-accent)";
    return `<svg class="sparkline-svg" viewBox="0 0 ${w} ${h}" preserveAspectRatio="none"><polyline fill="none" stroke="${stroke}" stroke-width="1.8" points="${pts.join(" ")}" /></svg>`;
  }

  function renderTimeseries(widget) {
    const data = widget.data || {};
    const series = Array.isArray(data.series) ? data.series : [];
    const allPoints = series.flatMap((s) => (Array.isArray(s.points) ? s.points : []));
    if (allPoints.length === 0) {
      return `<div class="meta-text">No data points yet. Push points with CLI <code>push ${esc(state.boardId)} ${esc(widget.id)} --value 42</code> or MCP <code>board_push_data</code>.</div>`;
    }
    const W = 680;
    const H = 190;
    const padL = 42;
    const padR = 12;
    const padT = 12;
    const padB = 24;
    const vals = allPoints.map((p) => Number(p.value)).filter(Number.isFinite);
    const minV = Math.min(...vals);
    const maxV = Math.max(...vals);
    const vMin = data.chartType === "bar" ? Math.min(0, minV) : minV;
    const vSpan = maxV - vMin || 1;
    const innerW = W - padL - padR;
    const innerH = H - padT - padB;
    const maxLen = Math.max(...series.map((s) => (s.points || []).length), 1);

    const gridLines = [0, 0.5, 1]
      .map((t) => {
        const y = padT + innerH - t * innerH;
        const v = vMin + t * vSpan;
        return `<line x1="${padL}" y1="${y.toFixed(1)}" x2="${W - padR}" y2="${y.toFixed(1)}" stroke="var(--t3-border)" stroke-width="1" />
          <text x="${padL - 6}" y="${(y + 3).toFixed(1)}" text-anchor="end" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${v.toFixed(Math.abs(v) < 10 ? 1 : 0)}</text>`;
      })
      .join("");

    let shapes = "";
    series.forEach((s, si) => {
      const color = SERIES_COLORS[si % SERIES_COLORS.length];
      const pts = s.points || [];
      if (pts.length === 0) return;
      if (data.chartType === "bar") {
        const bw = Math.max(2, innerW / Math.max(maxLen * series.length + 1, 1) - 1);
        pts.forEach((p, i) => {
          const x = padL + (i / Math.max(maxLen, 1)) * innerW + si * bw;
          const h = ((Number(p.value) - vMin) / vSpan) * innerH;
          const y = padT + innerH - h;
          shapes += `<rect x="${x.toFixed(1)}" y="${y.toFixed(1)}" width="${bw.toFixed(1)}" height="${Math.max(1, h).toFixed(1)}" fill="${color}" opacity="0.85" data-tip="${esc(`${s.name}: ${p.value}${s.unit || data.unit || ""} @ ${fmtShortTime(p.ts)}`)}"/>`;
        });
      } else {
        const coords = pts.map((p, i) => {
          const x = padL + (pts.length === 1 ? innerW / 2 : (i / (pts.length - 1)) * innerW);
          const y = padT + innerH - ((Number(p.value) - vMin) / vSpan) * innerH;
          return { x, y, p };
        });
        const poly = coords.map((c) => `${c.x.toFixed(1)},${c.y.toFixed(1)}`).join(" ");
        shapes += `<polyline fill="none" stroke="${color}" stroke-width="1.8" points="${poly}" />`;
        coords.forEach((c) => {
          shapes += `<circle cx="${c.x.toFixed(1)}" cy="${c.y.toFixed(1)}" r="3" fill="${color}" opacity="0.01" data-tip="${esc(`${s.name}: ${c.p.value}${s.unit || data.unit || ""} @ ${fmtShortTime(c.p.ts)}`)}"/>`;
        });
      }
    });

    const firstTs = allPoints[0]?.ts;
    const lastTs = allPoints[allPoints.length - 1]?.ts;
    const legend = series
      .map(
        (s, si) =>
          `<span class="legend-item"><span class="legend-swatch" style="background:${SERIES_COLORS[si % SERIES_COLORS.length]}"></span>${esc(s.name)}</span>`,
      )
      .join("");
    return `<div class="chart-legend">${legend}</div>
      <svg class="ts-svg" viewBox="0 0 ${W} ${H}">
        ${gridLines}
        ${shapes}
        <text x="${padL}" y="${H - 6}" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${esc(fmtShortTime(firstTs))}</text>
        <text x="${W - padR}" y="${H - 6}" text-anchor="end" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${esc(fmtShortTime(lastTs))}</text>
      </svg>`;
  }

  function renderMarkdown(md) {
    const src = String(md || "");
    if (!src.trim()) return `<div class="meta-text">Empty note.</div>`;
    const blocks = src.split(/```[\w-]*\n([\s\S]*?)```/g);
    let html = "";
    for (let i = 0; i < blocks.length; i += 1) {
      if (i % 2 === 1) {
        html += `<pre><code>${esc(blocks[i].trimEnd())}</code></pre>`;
        continue;
      }
      const lines = blocks[i].split("\n");
      let inList = false;
      for (const raw of lines) {
        const line = raw.trimEnd();
        const trimmed = line.trim();
        if (!trimmed) {
          if (inList) {
            html += "</ul>";
            inList = false;
          }
          continue;
        }
        const inline = esc(trimmed)
          .replace(/\*\*(.+?)\*\*/g, "<strong>$1</strong>")
          .replace(/`([^`]+)`/g, "<code>$1</code>")
          .replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
        if (/^[-*]\s+/.test(trimmed)) {
          if (!inList) {
            html += "<ul>";
            inList = true;
          }
          html += `<li>${inline.replace(/^[-*]\s+/, "")}</li>`;
        } else {
          if (inList) {
            html += "</ul>";
            inList = false;
          }
          if (/^###\s+/.test(trimmed)) html += `<h3>${inline.replace(/^###\s+/, "")}</h3>`;
          else if (/^##\s+/.test(trimmed)) html += `<h2>${inline.replace(/^##\s+/, "")}</h2>`;
          else if (/^#\s+/.test(trimmed)) html += `<h1>${inline.replace(/^#\s+/, "")}</h1>`;
          else html += `<p>${inline}</p>`;
        }
      }
      if (inList) html += "</ul>";
    }
    return `<div class="md-body">${html}</div>`;
  }

  function renderWidgetBody(widget) {
    const d = widget.data || {};
    switch (widget.type) {
      case "metric": {
        const deltaHtml = d.delta ? `<span class="metric-delta">${esc(d.delta)}</span>` : "";
        const subHtml = d.subtitle ? `<div class="meta-text">${esc(d.subtitle)}</div>` : "";
        return `<div class="metric-row">
            <span class="dot ${dotClass(d.status)}"></span>
            <span class="metric-value">${esc(d.value ?? "—")}</span>
            ${d.unit ? `<span class="metric-unit">${esc(d.unit)}</span>` : ""}
            ${deltaHtml}
          </div>
          ${subHtml}
          ${renderSparklineSvg(d.history, d.status)}`;
      }
      case "timeseries":
        return renderTimeseries(widget);
      case "table": {
        const cols = Array.isArray(d.columns) ? d.columns : [];
        const rows = Array.isArray(d.rows) ? d.rows : [];
        if (cols.length === 0 && rows.length === 0) {
          return `<div class="meta-text">No rows yet.</div>`;
        }
        const thead = cols.length ? `<thead><tr>${cols.map((c) => `<th>${esc(c)}</th>`).join("")}</tr></thead>` : "";
        const tbody = rows.map((r) => `<tr>${(Array.isArray(r) ? r : [r]).map((c) => `<td>${esc(c)}</td>`).join("")}</tr>`).join("");
        return `<div class="table-wrap"><table class="data-table">${thead}<tbody>${tbody}</tbody></table></div>`;
      }
      case "status": {
        const items = Array.isArray(d.items) ? d.items : [];
        if (items.length === 0) return `<div class="meta-text">No status items yet.</div>`;
        return `<div class="status-list">${items
          .map(
            (i) => `<div class="status-row">
              <div class="status-left">
                <span class="dot ${dotClass(i.status)}"></span>
                <span class="status-name">${esc(i.name)}</span>
              </div>
              <div class="status-right">
                <span>${esc(i.detail || i.status)}</span>
                <span>${esc(fmtShortTime(i.updatedAt))}</span>
              </div>
            </div>`,
          )
          .join("")}</div>`;
      }
      case "kanban": {
        const cols = Array.isArray(d.columns) ? d.columns : [];
        const cards = Array.isArray(d.cards) ? d.cards : [];
        return `<div class="kanban-wrap">${cols
          .map((col, colIdx) => {
            const colCards = cards.filter((c) => c.columnId === col.id);
            const prevCol = colIdx > 0 ? cols[colIdx - 1].id : "";
            const nextCol = colIdx < cols.length - 1 ? cols[colIdx + 1].id : "";
            return `<div class="kanban-col">
              <div class="kanban-col-head">
                <span>${esc(col.title)}<span class="kanban-count">${colCards.length}</span></span>
                <button class="icon-btn" type="button" data-add-card="${esc(widget.id)}" data-col-id="${esc(col.id)}" title="Add card">+</button>
              </div>
              <div>${
                colCards.length === 0
                  ? `<div class="meta-text" style="padding:8px 0;">Empty</div>`
                  : colCards
                      .map(
                        (c) => `<div class="kanban-card">
                          <div class="kanban-card-top">
                            <span class="kanban-card-title" data-edit-card="${esc(c.id)}" data-widget-id="${esc(widget.id)}">
                              <span class="dot ${dotClass(PRIORITY_DOT[c.priority] === "ok" ? "info" : PRIORITY_DOT[c.priority])}"></span>
                              <span>${esc(c.title)}</span>
                            </span>
                            <span class="kanban-move">
                              ${prevCol ? `<button class="icon-btn" type="button" data-move-card="${esc(c.id)}" data-widget-id="${esc(widget.id)}" data-target-col="${esc(prevCol)}" title="Move left">←</button>` : ""}
                              ${nextCol ? `<button class="icon-btn" type="button" data-move-card="${esc(c.id)}" data-widget-id="${esc(widget.id)}" data-target-col="${esc(nextCol)}" title="Move right">→</button>` : ""}
                            </span>
                          </div>
                          ${c.description ? `<div class="kanban-card-desc">${esc(c.description)}</div>` : ""}
                          <div class="kanban-card-meta">
                            ${(c.tags || []).map((t) => `<span class="chip">${esc(t)}</span>`).join("")}
                            ${c.threadId ? `<button class="btn-link mono" type="button" data-open-thread="${esc(c.threadId)}">↗ ${esc(c.threadId.slice(0, 8))}</button>` : ""}
                          </div>
                        </div>`,
                      )
                      .join("")
              }</div>
            </div>`;
          })
          .join("")}</div>`;
      }
      case "markdown":
      default:
        return renderMarkdown(d.content);
    }
  }

  function renderCronBar(board) {
    const bar = $("cron-bar");
    const jobs = Array.isArray(board?.linkedCronJobs) ? board.linkedCronJobs : [];
    if (jobs.length === 0) {
      bar.classList.add("hidden");
      bar.innerHTML = "";
      return;
    }
    bar.classList.remove("hidden");
    bar.innerHTML = jobs
      .map((j) => {
        if (j.missing) {
          return `<div class="cron-item">
            <div class="cron-item-info"><span class="dot dot-warn"></span><span class="mono">${esc(j.id)}</span><span class="meta-text">(missing or cron disabled)</span></div>
            <button class="btn-link" type="button" data-unbind-cron="${esc(j.id)}">Unbind</button>
          </div>`;
        }
        const status = j.lastRun?.status || (j.enabled ? "info" : "warn");
        const busy = state.busyCronIds.has(j.id);
        return `<div class="cron-item">
          <div class="cron-item-info">
            <span class="dot ${dotClass(status)}"></span>
            <strong>${esc(j.name)}</strong>
            <span class="chip mono">${esc(j.schedule)}</span>
            <span class="meta-text">${esc(j.kind)}${j.enabled ? "" : " · paused"}</span>
            ${j.lastRun ? `<span class="meta-text">last: ${esc(j.lastRun.status)} (${esc(fmtShortTime(j.lastRun.finishedAt || j.lastRun.startedAt))})</span>` : `<span class="meta-text">never run</span>`}
            ${j.lastRun?.threadId ? `<button class="btn-link mono" type="button" data-open-thread="${esc(j.lastRun.threadId)}">↗ thread</button>` : ""}
          </div>
          <div class="cron-item-actions">
            <button class="btn btn-sm" type="button" data-run-cron="${esc(j.id)}" ${busy ? "disabled" : ""}>${busy ? "Running…" : "Run Now"}</button>
          </div>
        </div>`;
      })
      .join("");

    bar.querySelectorAll("[data-run-cron]").forEach((btn) => {
      btn.addEventListener("click", () => void runCronJob(btn.dataset.runCron));
    });
    bar.querySelectorAll("[data-unbind-cron]").forEach((btn) => {
      btn.addEventListener("click", () => void unbindCronJob(btn.dataset.unbindCron));
    });
    bar.querySelectorAll("[data-open-thread]").forEach((btn) => {
      btn.addEventListener("click", () => plugin?.host?.openThread?.({ threadId: btn.dataset.openThread }).catch(() => {}));
    });
  }

  function renderBoard() {
    const metaBar = $("board-meta-bar");
    const content = $("board-content");
    const board = state.board;

    $("btn-automation").disabled = !board;
    $("btn-ask-agent").disabled = !board;
    $("btn-new-widget").disabled = !board;

    if (!board) {
      metaBar.classList.add("hidden");
      $("cron-bar").classList.add("hidden");
      content.innerHTML = `<div class="empty-state">
        <h3>No boards yet</h3>
        <div>Create a dashboard or Kanban board, then connect Crontab jobs, CLI scripts, or MCP agents.</div>
        <div class="empty-actions">
          <button class="btn btn-primary" type="button" data-quick-template="monitor">Create Monitor Board</button>
          <button class="btn" type="button" data-quick-template="kanban">Create Kanban Board</button>
        </div>
      </div>`;
      content.querySelectorAll("[data-quick-template]").forEach((btn) => {
        btn.addEventListener("click", () => openBoardModal(null, btn.dataset.quickTemplate));
      });
      return;
    }

    metaBar.classList.remove("hidden");
    $("board-title").textContent = board.name;
    $("board-desc").textContent = board.description || "";
    $("board-id-chip").textContent = board.id;
    $("last-updated").textContent = board.updatedAt ? `Updated ${fmtTime(board.updatedAt)}` : "";
    renderCronBar(board);

    const widgets = Array.isArray(board.widgets) ? board.widgets : [];
    if (widgets.length === 0) {
      content.innerHTML = `<div class="empty-state">
        <h3>Empty board</h3>
        <div>Add a widget or ask an agent to populate this board via <code>t3lite_board</code>.</div>
        <div class="empty-actions">
          <button class="btn btn-primary" type="button" id="btn-empty-add-widget">+ Add Widget</button>
          <button class="btn" type="button" id="btn-empty-automation">Automation</button>
        </div>
      </div>`;
      $("btn-empty-add-widget")?.addEventListener("click", () => openWidgetModal(null));
      $("btn-empty-automation")?.addEventListener("click", () => void openCronModal());
      return;
    }

    content.innerHTML = `<div class="widget-grid">${widgets
      .map((w) => {
        const busy = w.cronJobId && state.busyCronIds.has(w.cronJobId);
        return `<article class="widget ${w.span === 2 ? "widget-span-2" : ""}">
          <div class="widget-head">
            <div class="widget-title-wrap">
              <span class="widget-title">${esc(w.title)}</span>
              <span class="widget-type-tag">${esc(w.type)}</span>
            </div>
            <div class="widget-actions">
              ${w.cronJobId ? `<button class="btn-link" type="button" data-run-cron="${esc(w.cronJobId)}" ${busy ? "disabled" : ""}>${busy ? "…" : "Run"}</button>` : ""}
              <button class="btn-link mono" type="button" data-cli-widget="${esc(w.id)}">CLI</button>
              <button class="btn-link" type="button" data-edit-widget="${esc(w.id)}">Edit</button>
              <button class="icon-btn" type="button" data-del-widget="${esc(w.id)}" title="Delete widget">×</button>
            </div>
          </div>
          ${renderWidgetBody(w)}
          <div class="widget-foot">
            <span class="mono">${esc(w.id)}${w.sourceLabel ? ` · ${esc(w.sourceLabel)}` : ""}</span>
            <span>${esc(fmtShortTime(w.updatedAt))}</span>
          </div>
        </article>`;
      })
      .join("")}</div>`;

    wireWidgetEvents(content);
  }

  function wireWidgetEvents(root) {
    root.querySelectorAll("[data-run-cron]").forEach((btn) => {
      btn.addEventListener("click", () => void runCronJob(btn.dataset.runCron));
    });
    root.querySelectorAll("[data-cli-widget]").forEach((btn) => {
      btn.addEventListener("click", () => openCliModal(btn.dataset.cliWidget));
    });
    root.querySelectorAll("[data-edit-widget]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const w = state.board?.widgets?.find((x) => x.id === btn.dataset.editWidget);
        if (w) openWidgetModal(w);
      });
    });
    root.querySelectorAll("[data-del-widget]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        if (!state.boardId) return;
        try {
          const res = await rpc("board.deleteWidget", { boardId: state.boardId, widgetId: btn.dataset.delWidget });
          if (res?.board) state.board = res.board;
          renderBoard();
        } catch (err) {
          showError(err instanceof Error ? err.message : String(err));
        }
      });
    });
    root.querySelectorAll("[data-add-card]").forEach((btn) => {
      btn.addEventListener("click", () => openCardModal(btn.dataset.addCard, null, btn.dataset.colId));
    });
    root.querySelectorAll("[data-edit-card]").forEach((el) => {
      el.addEventListener("click", () => {
        const w = state.board?.widgets?.find((x) => x.id === el.dataset.widgetId);
        const card = w?.data?.cards?.find((c) => c.id === el.dataset.editCard);
        if (card) openCardModal(w.id, card, card.columnId);
      });
    });
    root.querySelectorAll("[data-move-card]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          const res = await rpc("board.moveCard", {
            boardId: state.boardId,
            widgetId: btn.dataset.widgetId,
            cardId: btn.dataset.moveCard,
            columnId: btn.dataset.targetCol,
          });
          if (res?.board) state.board = res.board;
          renderBoard();
        } catch (err) {
          showError(err instanceof Error ? err.message : String(err));
        }
      });
    });
    root.querySelectorAll("[data-open-thread]").forEach((btn) => {
      btn.addEventListener("click", () => plugin?.host?.openThread?.({ threadId: btn.dataset.openThread }).catch(() => {}));
    });

    const tip = $("chart-tooltip");
    root.querySelectorAll("[data-tip]").forEach((el) => {
      el.addEventListener("pointerenter", (ev) => {
        tip.textContent = el.getAttribute("data-tip") || "";
        tip.classList.remove("hidden");
        tip.style.left = `${Math.min(window.innerWidth - 220, ev.clientX + 10)}px`;
        tip.style.top = `${Math.max(8, ev.clientY - 28)}px`;
      });
      el.addEventListener("pointerleave", () => tip.classList.add("hidden"));
    });
  }

  function openBoardModal(board, defaultTemplate = "monitor") {
    $("board-modal-title").textContent = board ? "Edit Board" : "New Board";
    $("bf-editing-id").value = board ? board.id : "";
    $("bf-name").value = board ? board.name : defaultTemplate === "kanban" ? "Project Kanban" : defaultTemplate === "monitor" ? "System Monitor" : "";
    $("bf-id").value = board ? board.id : "";
    $("bf-id").disabled = Boolean(board);
    $("bf-desc").value = board ? board.description || "" : "";
    $("bf-refresh").value = board ? String(board.refreshSec ?? 30) : String(state.meta.defaultRefreshSec ?? 30);
    $("bf-template-field").classList.toggle("hidden", Boolean(board));
    $("bf-template").value = defaultTemplate;
    openModal("board-modal");
  }

  async function refreshCronJobsCache() {
    try {
      const res = await rpc("board.cronList", {});
      state.cronAvailable = Boolean(res?.available);
      state.cronJobs = Array.isArray(res?.jobs) ? res.jobs : [];
    } catch {
      state.cronAvailable = false;
      state.cronJobs = [];
    }
  }

  async function openWidgetModal(widget) {
    await refreshCronJobsCache();
    state.editingWidgetId = widget ? widget.id : null;
    $("widget-modal-title").textContent = widget ? "Edit Widget" : "Add Widget";
    $("wf-editing-id").value = widget ? widget.id : "";
    $("wf-title").value = widget ? widget.title : "";
    $("wf-id").value = widget ? widget.id : "";
    $("wf-id").disabled = Boolean(widget);
    $("wf-type").value = widget ? widget.type : "metric";
    $("wf-span").value = String(widget?.span === 2 ? 2 : 1);
    $("wf-cron").innerHTML =
      `<option value="">— None —</option>` +
      state.cronJobs.map((j) => `<option value="${esc(j.id)}">${esc(j.name)} (${esc(j.schedule)})</option>`).join("");
    $("wf-cron").value = widget?.cronJobId || "";
    $("wf-data").value = widget ? JSON.stringify(widget.data || {}, null, 2) : "";
    openModal("widget-modal");
  }

  function openCardModal(widgetId, card, defaultColId) {
    const widget = state.board?.widgets?.find((w) => w.id === widgetId);
    if (!widget) return;
    state.editingCardWidgetId = widgetId;
    state.editingCardId = card ? card.id : null;
    $("card-modal-title").textContent = card ? "Edit Card" : "New Card";
    $("cf-widget-id").value = widgetId;
    $("cf-card-id").value = card ? card.id : "";
    $("cf-title").value = card ? card.title : "";
    $("cf-column").innerHTML = (widget.data?.columns || [])
      .map((c) => `<option value="${esc(c.id)}">${esc(c.title)}</option>`)
      .join("");
    $("cf-column").value = card ? card.columnId : defaultColId || widget.data?.columns?.[0]?.id || "todo";
    $("cf-priority").value = card ? card.priority || "medium" : "medium";
    $("cf-desc").value = card ? card.description || "" : "";
    $("cf-tags").value = card ? (card.tags || []).join(", ") : "";
    $("cf-thread").value = card ? card.threadId || "" : "";
    $("btn-delete-card").classList.toggle("hidden", !card);
    openModal("card-modal");
  }

  function buildCliExample(boardId, widget) {
    const cli = state.meta.cliPath || "~/.local/share/t3lite/plugins/board/cli.mjs";
    const wId = widget?.id || "cpu-usage";
    const type = widget?.type || "metric";
    if (type === "timeseries") {
      return `node "${cli}" push ${boardId} ${wId} --type timeseries --series p95 --value 128 --unit ms --source cron`;
    }
    if (type === "table") {
      return `node "${cli}" push ${boardId} ${wId} --type table --json '{"columns":["Host","Load"],"rows":[["studio","0.42"]]}' --source cron`;
    }
    if (type === "status") {
      return `node "${cli}" push ${boardId} ${wId} --type status --json '{"items":[{"id":"api","name":"API","status":"ok","detail":"200"}]}' --source cron`;
    }
    if (type === "markdown") {
      return `node "${cli}" push ${boardId} ${wId} --type markdown --json '{"content":"### Summary\\n- All checks passed"}' --source cron`;
    }
    if (type === "kanban") {
      return `node "${cli}" card-upsert ${boardId} ${wId} --title "Review nightly build" --column todo --priority high --tags ci`;
    }
    return `node "${cli}" push ${boardId} ${wId} --type metric --value 42.5 --unit "%" --status ok --append-point --source cron`;
  }

  function openCliModal(widgetId) {
    if (!state.board) return;
    const widget = state.board.widgets.find((w) => w.id === widgetId);
    $("cli-modal-title").textContent = widget ? `Push to "${widget.title}"` : "CLI / MCP Push";
    $("cli-snippet").textContent = buildCliExample(state.board.id, widget);
    openModal("cli-modal");
  }

  function populateCronModalFields() {
    const board = state.board;
    if (!board) return;
    $("cron-unavailable").classList.toggle("hidden", state.cronAvailable);
    $("cron-bind-section").classList.toggle("hidden", !state.cronAvailable);
    $("cron-create-section").classList.toggle("hidden", !state.cronAvailable);

    const linked = Array.isArray(board.linkedCronJobs) ? board.linkedCronJobs : [];
    const listEl = $("cron-linked-list");
    if (linked.length === 0) {
      listEl.innerHTML = `<div class="meta-text">No Crontab jobs bound yet.</div>`;
    } else {
      listEl.innerHTML = linked
        .map(
          (j) => `<div class="flat-row">
            <div>
              <span class="dot ${dotClass(j.lastRun?.status || (j.missing ? "warn" : "info"))}"></span>
              <strong>${esc(j.name || j.id)}</strong>
              ${j.schedule ? `<span class="chip mono">${esc(j.schedule)}</span>` : ""}
            </div>
            <div class="cron-item-actions">
              ${!j.missing ? `<button class="btn btn-sm" type="button" data-modal-run="${esc(j.id)}">Run Now</button>` : ""}
              <button class="btn-link is-danger" type="button" data-modal-unbind="${esc(j.id)}">Unbind</button>
            </div>
          </div>`,
        )
        .join("");
      listEl.querySelectorAll("[data-modal-run]").forEach((btn) => {
        btn.addEventListener("click", () => void runCronJob(btn.dataset.modalRun));
      });
      listEl.querySelectorAll("[data-modal-unbind]").forEach((btn) => {
        btn.addEventListener("click", () => void unbindCronJob(btn.dataset.modalUnbind));
      });
    }

    const widgetOpts =
      `<option value="">Whole board</option>` +
      (board.widgets || []).map((w) => `<option value="${esc(w.id)}">${esc(w.title)} (${esc(w.id)})</option>`).join("");
    $("cb-widget").innerHTML = widgetOpts;
    $("cc-widget").innerHTML = widgetOpts;
    $("cb-job").innerHTML = state.cronJobs
      .map((j) => `<option value="${esc(j.id)}">${esc(j.name)} (${esc(j.schedule)})</option>`)
      .join("");
    $("cc-name").value = `[Board] ${board.name}`;
    const firstWidget = board.widgets?.[0] || null;
    $("cc-command").value = buildCliExample(board.id, firstWidget);
    $("cc-prompt").value = `Refresh T3Lite board "${board.name}" (boardId: "${board.id}"). Gather the latest data and update the relevant widgets using t3lite_board MCP tool board_push_data.`;
    $("cc-project").innerHTML =
      `<option value="">Default</option>` +
      (state.meta.projects || []).map((p) => `<option value="${esc(p.id)}">${esc(p.title || p.id)}</option>`).join("");
    $("cc-provider").innerHTML =
      `<option value="">Default</option>` +
      (state.meta.providers || [])
        .map((p) => `<option value="${esc(p.instanceId)}">${esc(p.displayName || p.instanceId)}</option>`)
        .join("");
    syncCronKindFields();
  }

  function syncCronKindFields() {
    const isAgent = $("cc-kind").value === "agent";
    $("cc-script-field").classList.toggle("hidden", isAgent);
    $("cc-agent-fields").classList.toggle("hidden", !isAgent);
  }

  async function openCronModal() {
    if (!state.board) return;
    await refreshCronJobsCache();
    await loadBoard(state.board.id, { silent: true });
    populateCronModalFields();
    openModal("cron-modal");
  }

  async function runCronJob(jobId) {
    if (!jobId || !state.boardId) return;
    state.busyCronIds.add(jobId);
    renderBoard();
    try {
      const res = await rpc("board.cronRunNow", { jobId, boardId: state.boardId });
      if (res?.board) state.board = res.board;
      notify(`Job ran: ${res?.run?.status || "done"}`, res?.run?.status === "succeeded" ? "success" : "info");
      if (!$("cron-modal").classList.contains("hidden")) populateCronModalFields();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    } finally {
      state.busyCronIds.delete(jobId);
      renderBoard();
    }
  }

  async function unbindCronJob(jobId) {
    if (!jobId || !state.boardId) return;
    try {
      const res = await rpc("board.cronBind", { boardId: state.boardId, jobId, unbind: true });
      if (res?.board) state.board = res.board;
      renderBoard();
      if (!$("cron-modal").classList.contains("hidden")) populateCronModalFields();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  }

  function openPickerModal() {
    const list = $("picker-list");
    list.innerHTML =
      state.boards.length === 0
        ? `<div class="meta-text">No boards yet.</div>`
        : state.boards
            .map((b) => {
              const isActive = b.id === state.boardId;
              return `<div class="flat-row">
                <button class="picker-item ${isActive ? "is-active" : ""}" type="button" data-pick-board="${esc(b.id)}">
                  <span class="picker-item-main">
                    <strong>${esc(b.name)}</strong>
                    <span class="meta-text">${b.widgetCount} widgets</span>
                  </span>
                  ${isActive ? `<span class="chip">Current</span>` : ""}
                </button>
              </div>`;
            })
            .join("");
    list.querySelectorAll("[data-pick-board]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const id = btn.dataset.pickBoard;
        closeModal("picker-modal");
        if (id) {
          state.boardId = id;
          pushRoute();
          void loadBoard(id);
        }
      });
    });
    openModal("picker-modal");
  }

  // Wire global buttons and forms
  document.querySelectorAll("[data-close]").forEach((el) => {
    el.addEventListener("click", () => closeModal(el.dataset.close));
  });
  $("btn-new-board").addEventListener("click", () => openBoardModal(null, "monitor"));
  $("btn-picker-new").addEventListener("click", () => {
    closeModal("picker-modal");
    openBoardModal(null, "monitor");
  });
  $("btn-edit-board").addEventListener("click", () => state.board && openBoardModal(state.board));
  $("btn-delete-board").addEventListener("click", async () => {
    if (!state.boardId) return;
    if (!window.confirm(`Delete board "${state.board?.name}"?`)) return;
    try {
      await rpc("board.delete", { boardId: state.boardId });
      state.boardId = null;
      await loadBoards();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });
  $("btn-refresh").addEventListener("click", () => state.boardId && void loadBoard(state.boardId));
  $("select-refresh").addEventListener("change", (ev) => {
    state.refreshSec = Number(ev.target.value) || 0;
    resetAutoRefresh();
  });
  $("btn-automation").addEventListener("click", () => void openCronModal());
  $("btn-new-widget").addEventListener("click", () => openWidgetModal(null));
  $("btn-ask-agent").addEventListener("click", () => {
    if (!state.board) return;
    const prompt = `Inspect and update T3Lite board "${state.board.name}" (boardId: "${state.board.id}") using the t3lite_board MCP tools. Current widgets: ${(state.board.widgets || []).map((w) => `${w.id}(${w.type})`).join(", ") || "none"}.`;
    plugin?.host?.startThread?.({ prompt }).catch((err) => showError(err instanceof Error ? err.message : String(err)));
  });
  $("btn-copy-cli").addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText($("cli-snippet").textContent || "");
      notify("Command copied", "success");
    } catch {
      notify("Select and copy manually", "info");
    }
  });
  $("cc-kind").addEventListener("change", syncCronKindFields);
  $("cc-widget").addEventListener("change", (ev) => {
    const w = state.board?.widgets?.find((x) => x.id === ev.target.value) || null;
    if (state.board) $("cc-command").value = buildCliExample(state.board.id, w);
  });
  document.querySelectorAll("[data-sched]").forEach((btn) => {
    btn.addEventListener("click", () => {
      $("cc-schedule").value = btn.dataset.sched;
    });
  });

  $("board-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const editingId = $("bf-editing-id").value.trim();
    try {
      const res = await rpc("board.upsert", {
        board: {
          id: editingId || $("bf-id").value.trim() || undefined,
          name: $("bf-name").value.trim(),
          description: $("bf-desc").value.trim(),
          refreshSec: Number($("bf-refresh").value) || 0,
          template: editingId ? undefined : $("bf-template").value,
        },
      });
      closeModal("board-modal");
      if (res?.board?.id) {
        state.boardId = res.board.id;
        pushRoute();
        await loadBoards(res.board.id);
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  $("widget-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (!state.boardId) return;
    let parsedData;
    const rawData = $("wf-data").value.trim();
    if (rawData) {
      try {
        parsedData = JSON.parse(rawData);
      } catch {
        showError("Initial Data JSON is invalid");
        return;
      }
    }
    try {
      const res = await rpc("board.upsertWidget", {
        boardId: state.boardId,
        widget: {
          id: state.editingWidgetId || $("wf-id").value.trim() || undefined,
          title: $("wf-title").value.trim(),
          type: $("wf-type").value,
          span: Number($("wf-span").value) === 2 ? 2 : 1,
          cronJobId: $("wf-cron").value,
          data: parsedData,
        },
      });
      closeModal("widget-modal");
      if (res?.board) state.board = res.board;
      renderBoard();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  $("card-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (!state.boardId || !state.editingCardWidgetId) return;
    try {
      const res = await rpc("board.upsertCard", {
        boardId: state.boardId,
        widgetId: state.editingCardWidgetId,
        card: {
          id: state.editingCardId || undefined,
          title: $("cf-title").value.trim(),
          columnId: $("cf-column").value,
          priority: $("cf-priority").value,
          description: $("cf-desc").value,
          tags: $("cf-tags").value
            .split(",")
            .map((t) => t.trim())
            .filter(Boolean),
          threadId: $("cf-thread").value.trim(),
        },
      });
      closeModal("card-modal");
      if (res?.board) state.board = res.board;
      renderBoard();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  $("btn-delete-card").addEventListener("click", async () => {
    if (!state.boardId || !state.editingCardWidgetId || !state.editingCardId) return;
    try {
      const res = await rpc("board.deleteCard", {
        boardId: state.boardId,
        widgetId: state.editingCardWidgetId,
        cardId: state.editingCardId,
      });
      closeModal("card-modal");
      if (res?.board) state.board = res.board;
      renderBoard();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  $("cron-bind-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (!state.boardId || !$("cb-job").value) return;
    try {
      const res = await rpc("board.cronBind", {
        boardId: state.boardId,
        jobId: $("cb-job").value,
        widgetId: $("cb-widget").value,
      });
      if (res?.board) state.board = res.board;
      renderBoard();
      populateCronModalFields();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  $("cron-create-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (!state.boardId) return;
    const kind = $("cc-kind").value;
    try {
      const res = await rpc("board.cronCreate", {
        boardId: state.boardId,
        widgetId: $("cc-widget").value,
        name: $("cc-name").value.trim(),
        kind,
        schedule: $("cc-schedule").value.trim(),
        command: kind === "script" ? $("cc-command").value.trim() : undefined,
        prompt: kind === "agent" ? $("cc-prompt").value.trim() : undefined,
        projectId: kind === "agent" ? $("cc-project").value : undefined,
        providerInstanceId: kind === "agent" ? $("cc-provider").value : undefined,
      });
      if (res?.board) state.board = res.board;
      notify("Crontab job created & linked", "success");
      await refreshCronJobsCache();
      renderBoard();
      populateCronModalFields();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  let booted = false;
  function boot() {
    if (booted) return;
    booted = true;
    let initialBoardId = null;
    if (plugin?.onContextChange) {
      plugin.onContextChange((ctx) => {
        if (ctx?.nativeHeader || ctx?.isMobileNativeHeader || window.__t3PluginNativeHeader) {
          document.body.classList.add("has-native-header");
        }
        if (ctx?.route?.params?.boardId) initialBoardId = String(ctx.route.params.boardId);
      });
    }
    if (plugin?.onRouteChange) {
      plugin.onRouteChange((route) => {
        const nextId = route?.params?.boardId;
        if (nextId && nextId !== state.boardId && state.boards.some((b) => b.id === nextId)) {
          state.boardId = nextId;
          void loadBoard(nextId);
        }
      });
    }
    if (plugin?.onHeaderAction) {
      plugin.onHeaderAction((action) => {
        const actionId = typeof action === "string" ? action : action?.id;
        if (actionId === "boards") openPickerModal();
        else if (actionId === "refresh") state.boardId && void loadBoard(state.boardId);
        else if (actionId === "new-widget") state.board ? openWidgetModal(null) : openBoardModal(null, "monitor");
        else if (actionId === "automation") state.board ? void openCronModal() : openBoardModal(null, "monitor");
        else if (actionId === "new-board") openBoardModal(null, "monitor");
      });
    }
    void loadMeta().then(() => loadBoards(initialBoardId));
  }

  if (window.t3Plugin) boot();
  else window.addEventListener("DOMContentLoaded", boot);
})();
