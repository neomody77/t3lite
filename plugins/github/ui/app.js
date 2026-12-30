(function () {
  const api = window.t3Plugin;
  const isNative = Boolean(window.ReactNativeWebView);
  if (isNative) {
    document.body.classList.add("has-native-header");
  }

  const CUSTOM_REPOS_KEY = "t3lite.github.customRepos";
  const LAST_REPO_KEY = "t3lite.github.lastRepo";

  const state = {
    initialized: false,
    status: null,
    repos: [],
    defaultCloneBaseDir: "",
    repoMetaCache: new Map(),
    customRepos: readStoredList(CUSTOM_REPOS_KEY),
    repo: readStoredString(LAST_REPO_KEY),
    tab: "pr",
    filterState: "open",
    searchText: "",
    remoteSearch: "",
    items: [],
    loadingList: false,
    listError: "",
    selectedNumber: null,
    selectedType: null,
    detail: null,
    loadingDetail: false,
    detailError: "",
    subtab: "conversation",
    diffData: null,
    loadingDiff: false,
    diffError: "",
    checksData: null,
    loadingChecks: false,
    mobileDetailOpen: false,
    modalOpen: false,
    pendingRoute: null,
    projects: [],
    suppressRouteSync: false,
    listSeq: 0,
    detailSeq: 0,
    diffSeq: 0,
    checksSeq: 0,
  };

  const $ = (id) => document.getElementById(id);

  function readStoredString(key) {
    try {
      return window.localStorage.getItem(key) || "";
    } catch {
      return "";
    }
  }

  function writeStoredString(key, value) {
    try {
      if (value) window.localStorage.setItem(key, value);
      else window.localStorage.removeItem(key);
    } catch {}
  }

  function readStoredList(key) {
    try {
      const parsed = JSON.parse(window.localStorage.getItem(key) || "[]");
      return Array.isArray(parsed) ? parsed.filter((x) => typeof x === "string" && x.trim()) : [];
    } catch {
      return [];
    }
  }

  function writeStoredList(key, list) {
    try {
      window.localStorage.setItem(key, JSON.stringify(list));
    } catch {}
  }

  function callPlugin(method, params) {
    if (!api || typeof api.call !== "function") {
      return Promise.reject(new Error("Plugin bridge unavailable."));
    }
    return api.call(method, params || {});
  }

  function notify(message, tone = "info") {
    if (api?.host && typeof api.host.notify === "function") {
      api.host.notify({ message, tone }).catch(() => {});
    }
  }

  function openExternal(url) {
    const clean = String(url || "").trim();
    if (!/^(?:https?|mailto):/i.test(clean)) return;
    if (api?.host && typeof api.host.openExternal === "function") {
      api.host.openExternal({ url: clean }).catch(() => {});
      return;
    }
    try {
      window.open(clean, "_blank", "noopener,noreferrer");
    } catch {}
  }

  function startAgentThread(prompt, repo) {
    const repoInfo = findRepoEntry(repo);
    const payload = { prompt };
    if (repoInfo?.projectId) {
      payload.projectId = repoInfo.projectId;
    }
    if (!api?.host || typeof api.host.startThread !== "function") {
      notify("Starting threads is unavailable in this host.", "warning");
      return;
    }
    api.host.startThread(payload).catch((err) => {
      notify(err?.message || "Failed to start thread.", "error");
    });
  }

  function isMobileViewport() {
    return window.innerWidth <= 820;
  }

  function syncBackState() {
    const hasOverlay = Boolean(state.modalOpen || (isMobileViewport() && state.mobileDetailOpen));
    if (api?.host && typeof api.host.setBackState === "function") {
      api.host.setBackState({ hasOverlay }).catch(() => {});
    }
  }

  function syncRoute({ replace = false } = {}) {
    if (state.suppressRouteSync || !api?.host || typeof api.host.setRoute !== "function") return;
    let routePath = "";
    if (state.repo && state.selectedNumber && state.selectedType) {
      routePath = `${state.repo}/${state.selectedType}/${state.selectedNumber}`;
    }
    const params = {};
    if (state.repo) params.repo = state.repo;
    if (state.tab) params.tab = state.tab;
    if (state.filterState) params.state = state.filterState;
    api.host.setRoute({ path: routePath, params, replace }).catch(() => {});
  }

  function parseRoute(route) {
    if (!route || typeof route !== "object") return null;
    const rawPath = String(route.path || "").trim();
    const params = route.params && typeof route.params === "object" ? route.params : {};
    const out = {
      repo: typeof params.repo === "string" ? params.repo.trim() : "",
      tab: params.tab === "issue" ? "issue" : params.tab === "pr" ? "pr" : "",
      state: typeof params.state === "string" ? params.state.trim() : "",
      number: null,
      type: null,
    };
    const match = /^(.+)\/(pr|issue)\/(\d+)$/.exec(rawPath);
    if (match) {
      out.repo = match[1];
      out.type = match[2];
      out.tab = match[2];
      out.number = Number.parseInt(match[3], 10);
    }
    return out;
  }

  function syncNativeHeader() {
    if (!isNative || !api?.host || typeof api.host.setHeader !== "function") return;
    if (state.mobileDetailOpen && state.selectedNumber && state.detail) {
      const prefix = state.selectedType === "pr" ? "PR" : "Issue";
      const actions = [
        { id: "openExternal", label: "Open on GitHub", icon: "plus", overflow: true },
        { id: "refreshDetail", label: "Refresh", icon: "refresh" },
      ];
      if (state.selectedType === "pr") {
        actions.unshift({ id: "agentReview", label: "Review with Agent", icon: "edit", overflow: true });
      } else {
        actions.unshift({ id: "agentSolve", label: "Solve with Agent", icon: "edit", overflow: true });
      }
      api.host
        .setHeader({
          title: `${prefix} #${state.selectedNumber}`,
          subtitle: state.repo || "",
          actions,
        })
        .catch(() => {});
      return;
    }
    api.host
      .setHeader({
        title: "GitHub",
        subtitle: state.repo || (state.status?.account ? `@${state.status.account}` : ""),
        actions: [
          { id: "newItem", label: state.tab === "pr" ? "New PR" : "New Issue", icon: "plus" },
          { id: "refreshList", label: "Refresh", icon: "refresh" },
          { id: "repoPicker", label: "Switch Repository", icon: "menu", overflow: true },
        ],
      })
      .catch(() => {});
  }

  function escapeHtml(raw) {
    return String(raw ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function formatInlineMarkdown(escaped) {
    const codeTokens = [];
    let text = escaped.replace(/`([^`\n]+)`/g, (_m, code) => {
      const idx = codeTokens.push(`<code>${code}</code>`) - 1;
      return `\u0000CODE${idx}\u0000`;
    });

    const linkTokens = [];
    text = text.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+|mailto:[^\s)]+)\)/gi, (_m, label, url) => {
      const idx = linkTokens.push(`<a href="#" data-ext-url="${url}">${label}</a>`) - 1;
      return `\u0000LINK${idx}\u0000`;
    });

    text = text.replace(/(^|[\s(])(https?:\/\/[^\s<)]+)/gi, (_m, prefix, url) => {
      return `${prefix}<a href="#" data-ext-url="${url}">${url}</a>`;
    });

    text = text.replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>");
    text = text.replace(/(^|[^*])\*([^*\n]+)\*/g, "$1<em>$2</em>");

    text = text.replace(/\u0000LINK(\d+)\u0000/g, (_m, idx) => linkTokens[Number(idx)] || "");
    text = text.replace(/\u0000CODE(\d+)\u0000/g, (_m, idx) => codeTokens[Number(idx)] || "");
    return text;
  }

  function renderMarkdown(raw) {
    const source = String(raw ?? "").replace(/\r\n/g, "\n").trim();
    if (!source) {
      return '<p class="muted">No description provided.</p>';
    }

    const fences = [];
    const withPlaceholders = source.replace(/```[^\n]*\n([\s\S]*?)```/g, (_m, code) => {
      const idx = fences.push(`<pre><code>${escapeHtml(code.replace(/\n$/, ""))}</code></pre>`) - 1;
      return `\n\u0000FENCE${idx}\u0000\n`;
    });

    const lines = withPlaceholders.split("\n");
    const html = [];
    let inList = false;
    let para = [];

    function flushPara() {
      if (para.length === 0) return;
      html.push(`<p>${para.map((l) => formatInlineMarkdown(escapeHtml(l))).join("<br/>")}</p>`);
      para = [];
    }

    function closeList() {
      if (inList) {
        html.push("</ul>");
        inList = false;
      }
    }

    for (const line of lines) {
      const trimmed = line.trim();
      const fenceMatch = /^\u0000FENCE(\d+)\u0000$/.exec(trimmed);
      if (fenceMatch) {
        flushPara();
        closeList();
        html.push(fences[Number(fenceMatch[1])] || "");
        continue;
      }
      if (!trimmed) {
        flushPara();
        closeList();
        continue;
      }
      const heading = /^(#{1,3})\s+(.*)$/.exec(trimmed);
      if (heading) {
        flushPara();
        closeList();
        const level = heading[1].length;
        html.push(`<h${level}>${formatInlineMarkdown(escapeHtml(heading[2]))}</h${level}>`);
        continue;
      }
      if (trimmed.startsWith("> ")) {
        flushPara();
        closeList();
        html.push(`<blockquote>${formatInlineMarkdown(escapeHtml(trimmed.slice(2)))}</blockquote>`);
        continue;
      }
      const listMatch = /^(?:[-*]|\d+\.)\s+(.*)$/.exec(trimmed);
      if (listMatch) {
        flushPara();
        if (!inList) {
          html.push("<ul>");
          inList = true;
        }
        html.push(`<li>${formatInlineMarkdown(escapeHtml(listMatch[1]))}</li>`);
        continue;
      }
      closeList();
      para.push(line);
    }
    flushPara();
    closeList();
    return html.join("");
  }

  function relTime(iso) {
    if (!iso) return "";
    const ts = Date.parse(iso);
    if (Number.isNaN(ts)) return "";
    const diffSec = Math.max(0, Math.round((Date.now() - ts) / 1000));
    if (diffSec < 60) return `${diffSec}s ago`;
    const diffMin = Math.round(diffSec / 60);
    if (diffMin < 60) return `${diffMin}m ago`;
    const diffHr = Math.round(diffMin / 60);
    if (diffHr < 24) return `${diffHr}h ago`;
    const diffDay = Math.round(diffHr / 24);
    if (diffDay < 30) return `${diffDay}d ago`;
    return new Date(ts).toLocaleDateString();
  }

  function labelStyleAttr(colorHex) {
    const clean = String(colorHex || "").replace(/^#/, "");
    if (!/^[0-9a-fA-F]{6}$/.test(clean)) return "";
    return ` style="border-color:#${clean}66;background:#${clean}22;"`;
  }

  function renderLabelsHtml(labels) {
    if (!Array.isArray(labels) || labels.length === 0) return "";
    return labels
      .map((l) => `<span class="label-chip"${labelStyleAttr(l.color)}>${escapeHtml(l.name || "")}</span>`)
      .join("");
  }

  function mergeAllRepos(serverRepos) {
    const byKey = new Map();
    for (const r of Array.isArray(serverRepos) ? serverRepos : []) {
      if (!r?.repo) continue;
      byKey.set(r.repo.toLowerCase(), { ...r });
    }
    for (const custom of state.customRepos) {
      const key = custom.toLowerCase();
      if (!byKey.has(key)) {
        byKey.set(key, {
          repo: custom,
          host: custom.split("/").length === 3 ? custom.split("/")[0] : "github.com",
          projectId: "",
          projectTitle: "",
          workspaceRoot: "",
          currentBranch: "",
          source: "custom",
        });
      }
    }
    const rank = { project: 0, cloned: 1, saved: 2, config: 3, custom: 4, github: 5 };
    return [...byKey.values()].sort((a, b) => {
      const ra = rank[a.source] ?? 6;
      const rb = rank[b.source] ?? 6;
      if (ra !== rb) return ra - rb;
      return a.repo.localeCompare(b.repo);
    });
  }

  function findRepoEntry(repo) {
    if (!repo) return null;
    const target = repo.toLowerCase();
    return state.repos.find((r) => r.repo.toLowerCase() === target) || null;
  }

  function renderRepoSelect() {
    const sel = $("repo-select");
    sel.innerHTML = "";
    if (state.repos.length === 0) {
      const opt = document.createElement("option");
      opt.value = "";
      opt.textContent = "No repositories — click + Repo";
      sel.appendChild(opt);
      return;
    }
    for (const r of state.repos) {
      const opt = document.createElement("option");
      opt.value = r.repo;
      const tag = r.source === "project" && r.projectTitle ? ` (${r.projectTitle})` : r.source === "custom" ? " (custom)" : "";
      opt.textContent = `${r.repo}${tag}`;
      if (r.repo.toLowerCase() === state.repo.toLowerCase()) opt.selected = true;
      sel.appendChild(opt);
    }
  }

  function renderStatePills() {
    const container = $("state-pills");
    const options =
      state.tab === "pr"
        ? [
            { id: "open", label: "Open" },
            { id: "closed", label: "Closed" },
            { id: "merged", label: "Merged" },
            { id: "all", label: "All" },
          ]
        : [
            { id: "open", label: "Open" },
            { id: "closed", label: "Closed" },
            { id: "all", label: "All" },
          ];
    if (!options.some((o) => o.id === state.filterState)) {
      state.filterState = "open";
    }
    container.innerHTML = options
      .map(
        (opt) =>
          `<button class="pill${state.filterState === opt.id ? " active" : ""}" data-state="${opt.id}">${opt.label}</button>`,
      )
      .join("");
    for (const btn of container.querySelectorAll(".pill")) {
      btn.addEventListener("click", () => {
        const next = btn.getAttribute("data-state");
        if (!next || next === state.filterState) return;
        state.filterState = next;
        renderStatePills();
        syncRoute({ replace: true });
        void loadList({ refresh: false });
      });
    }
  }

  function renderTabs() {
    $("tab-pr").classList.toggle("active", state.tab === "pr");
    $("tab-pr").setAttribute("aria-selected", String(state.tab === "pr"));
    $("tab-issue").classList.toggle("active", state.tab === "issue");
    $("tab-issue").setAttribute("aria-selected", String(state.tab === "issue"));
    $("btn-new").textContent = state.tab === "pr" ? "+ New PR" : "+ New Issue";
    renderStatePills();
  }

  function renderAuthState() {
    const chip = $("auth-chip");
    const banner = $("auth-banner");
    const st = state.status;
    if (!st) {
      chip.classList.add("hidden");
      banner.classList.add("hidden");
      return;
    }
    if (st.authenticated) {
      chip.textContent = st.account ? `@${st.account}` : "authenticated";
      chip.classList.remove("hidden");
      banner.classList.add("hidden");
      return;
    }
    chip.classList.add("hidden");
    banner.classList.remove("hidden");
    $("auth-banner-title").textContent = st.ghInstalled
      ? "GitHub CLI not authenticated"
      : "GitHub CLI (gh) not found";
    $("auth-banner-text").textContent = st.ghInstalled
      ? st.error || "Run `gh auth login` in your terminal, then click Retry."
      : st.error || "Install GitHub CLI (`brew install gh`) or configure ghBinary in plugin settings.";
  }

  function checksPillHtml(summary) {
    if (!summary || !summary.total) return "";
    if (summary.fail > 0) {
      return `<span class="checks-pill fail">✕ ${summary.fail}</span>`;
    }
    if (summary.pending > 0) {
      return `<span class="checks-pill pending">● ${summary.pending}</span>`;
    }
    return `<span class="checks-pill pass">✓ ${summary.pass}</span>`;
  }

  function filteredItems() {
    const q = state.searchText.trim().toLowerCase();
    if (!q || q === state.remoteSearch.toLowerCase()) return state.items;
    return state.items.filter((item) => {
      const hay = [
        `#${item.number}`,
        item.title,
        item.author,
        item.headRefName,
        ...(Array.isArray(item.labels) ? item.labels.map((l) => l.name) : []),
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();
      return hay.includes(q);
    });
  }

  function renderList() {
    const container = $("item-list");
    const footer = $("list-footer");
    if (!state.repo) {
      container.innerHTML = '<div class="list-message">Add or select a GitHub repository to browse PRs and Issues.</div>';
      footer.textContent = "";
      return;
    }
    if (state.loadingList) {
      container.innerHTML = '<div class="list-message">Loading…</div>';
      footer.textContent = "";
      return;
    }
    if (state.listError) {
      container.innerHTML = `<div class="list-message" style="color:var(--t3-danger);">${escapeHtml(state.listError)}</div>`;
      footer.textContent = "";
      return;
    }
    const items = filteredItems();
    if (items.length === 0) {
      const label = state.tab === "pr" ? "Pull Requests" : "Issues";
      container.innerHTML = `<div class="list-message">No matching ${label}.</div>`;
      footer.textContent = `0 ${label}`;
      return;
    }
    container.innerHTML = items
      .map((item) => {
        const isSelected = state.selectedType === state.tab && state.selectedNumber === item.number;
        const stLower = String(item.state || "OPEN").toLowerCase();
        const dotClass = item.isDraft ? "draft" : stLower === "merged" ? "merged" : stLower === "closed" ? "closed" : "open";
        const metaParts = [`<span class="mono">#${item.number}</span>`];
        if (item.author) metaParts.push(escapeHtml(item.author));
        if (item.updatedAt) metaParts.push(relTime(item.updatedAt));
        if (item.commentCount > 0) metaParts.push(`💬 ${item.commentCount}`);
        if (state.tab === "pr") {
          if (item.isDraft) metaParts.push("Draft");
          if (item.reviewDecision === "APPROVED") metaParts.push('<span style="color:var(--t3-ok)">Approved</span>');
          else if (item.reviewDecision === "CHANGES_REQUESTED") metaParts.push('<span style="color:var(--t3-closed)">Changes req.</span>');
          if (item.additions || item.deletions) {
            metaParts.push(`<span class="diffstat-add">+${item.additions}</span> <span class="diffstat-del">-${item.deletions}</span>`);
          }
          const chk = checksPillHtml(item.checksSummary);
          if (chk) metaParts.push(chk);
        }
        const labelsHtml = renderLabelsHtml(item.labels);
        return `<button class="item-row${isSelected ? " active" : ""}" data-number="${item.number}">
          <div class="item-row-top">
            <span class="state-dot ${dotClass}"></span>
            <span class="item-title">${escapeHtml(item.title)}</span>
          </div>
          <div class="item-meta">${metaParts.join(" · ")}</div>
          ${labelsHtml ? `<div class="label-row item-labels">${labelsHtml}</div>` : ""}
        </button>`;
      })
      .join("");
    for (const row of container.querySelectorAll(".item-row")) {
      row.addEventListener("click", () => {
        const num = Number.parseInt(row.getAttribute("data-number") || "", 10);
        if (Number.isFinite(num)) {
          void openItem(state.tab, num, { pushMobile: true });
        }
      });
    }
    const kindLabel = state.tab === "pr" ? "PR" : "Issue";
    const remoteNote = state.remoteSearch ? ` · search: "${state.remoteSearch}"` : "";
    footer.textContent = `${items.length} ${kindLabel}${items.length === 1 ? "" : "s"}${remoteNote}`;
  }

  function applyMobilePane() {
    $("app").classList.toggle("mobile-detail-open", state.mobileDetailOpen);
    syncBackState();
    syncNativeHeader();
  }

  function setSubtab(tab) {
    state.subtab = tab;
    for (const btn of document.querySelectorAll(".subtab")) {
      btn.classList.toggle("active", btn.getAttribute("data-subtab") === tab);
    }
    $("pane-conversation").classList.toggle("hidden", tab !== "conversation");
    $("pane-diff").classList.toggle("hidden", tab !== "diff");
    $("pane-checks").classList.toggle("hidden", tab !== "checks");
    if (state.selectedType === "pr" && state.selectedNumber) {
      if (tab === "diff" && !state.diffData && !state.loadingDiff) {
        void loadDiff(state.repo, state.selectedNumber);
      }
      if (tab === "checks" && !state.checksData && !state.loadingChecks) {
        renderChecksPane();
      }
    }
  }

  function parseUnifiedDiff(diffText) {
    const lines = String(diffText || "").split(/\r?\n/);
    const files = [];
    let current = null;
    for (const line of lines) {
      if (line.startsWith("diff --git ")) {
        if (current) files.push(current);
        const match = /^diff --git a\/(.+?) b\/(.+)$/.exec(line);
        current = {
          path: match ? match[2] : line.slice(11),
          additions: 0,
          deletions: 0,
          lines: [],
        };
        continue;
      }
      if (!current) continue;
      if (line.startsWith("+") && !line.startsWith("+++")) current.additions += 1;
      else if (line.startsWith("-") && !line.startsWith("---")) current.deletions += 1;
      current.lines.push(line);
    }
    if (current) files.push(current);
    return files;
  }

  function renderDiffPane() {
    const summaryEl = $("diff-summary");
    const chipsEl = $("diff-file-chips");
    const contentEl = $("diff-content");
    if (state.loadingDiff) {
      summaryEl.textContent = "Loading diff…";
      chipsEl.innerHTML = "";
      contentEl.innerHTML = "";
      return;
    }
    if (state.diffError) {
      summaryEl.innerHTML = `<span style="color:var(--t3-danger);">${escapeHtml(state.diffError)}</span>`;
      chipsEl.innerHTML = "";
      contentEl.innerHTML = "";
      return;
    }
    if (!state.diffData) {
      summaryEl.textContent = "";
      chipsEl.innerHTML = "";
      contentEl.innerHTML = "";
      return;
    }
    const files = parseUnifiedDiff(state.diffData.diff);
    const totalBytesKb = Math.round((state.diffData.totalBytes || 0) / 1024);
    summaryEl.innerHTML = [
      `<span>${files.length} file${files.length === 1 ? "" : "s"}</span>`,
      state.diffData.truncated
        ? `<span class="badge badge-warn">Truncated at ${Math.round(state.diffData.diff.length / 1024)} KB of ${totalBytesKb} KB</span>`
        : "",
    ].join("");
    if (files.length === 0) {
      chipsEl.innerHTML = "";
      contentEl.innerHTML = '<div class="list-message">No textual diff returned.</div>';
      return;
    }
    chipsEl.innerHTML = files
      .map(
        (f, i) =>
          `<button class="file-chip" data-file-idx="${i}"><span>${escapeHtml(f.path)}</span><span class="diffstat-add">+${f.additions}</span><span class="diffstat-del">-${f.deletions}</span></button>`,
      )
      .join("");
    for (const chip of chipsEl.querySelectorAll(".file-chip")) {
      chip.addEventListener("click", () => {
        const idx = chip.getAttribute("data-file-idx");
        const target = document.getElementById(`diff-file-${idx}`);
        if (target) target.scrollIntoView({ behavior: "smooth", block: "start" });
      });
    }
    contentEl.innerHTML = files
      .map((f, i) => {
        const linesHtml = f.lines
          .map((line) => {
            let cls = "diff-line";
            if (line.startsWith("@@")) cls += " hunk";
            else if (line.startsWith("+") && !line.startsWith("+++")) cls += " add";
            else if (line.startsWith("-") && !line.startsWith("---")) cls += " del";
            return `<div class="${cls}">${escapeHtml(line) || " "}</div>`;
          })
          .join("");
        return `<section id="diff-file-${i}" class="diff-file">
          <div class="diff-file-header">
            <span>${escapeHtml(f.path)}</span>
            <span><span class="diffstat-add">+${f.additions}</span> <span class="diffstat-del">-${f.deletions}</span></span>
          </div>
          <div class="diff-lines">${linesHtml}</div>
        </section>`;
      })
      .join("");
  }

  function renderChecksPane() {
    const summaryEl = $("checks-summary-text");
    const listEl = $("checks-list");
    if (state.loadingChecks) {
      summaryEl.textContent = "Refreshing checks…";
      return;
    }
    const source = state.checksData || state.detail;
    const checks = Array.isArray(source?.checks) ? source.checks : [];
    const summary = source?.checksSummary || { total: 0, pass: 0, fail: 0, pending: 0 };
    summaryEl.textContent =
      summary.total > 0
        ? `${summary.pass} passed · ${summary.fail} failed · ${summary.pending} pending`
        : "No checks reported.";
    if (checks.length === 0) {
      listEl.innerHTML = '<div class="list-message">No CI checks found for this PR.</div>';
      return;
    }
    listEl.innerHTML = checks
      .map((chk) => {
        const badgeCls =
          chk.bucket === "pass" || chk.bucket === "skipping"
            ? "badge-open"
            : chk.bucket === "fail"
              ? "badge-closed"
              : "badge-warn";
        const linkBtn = chk.link
          ? `<button class="btn btn-sm" data-ext-url="${escapeHtml(chk.link)}">Open ↗</button>`
          : "";
        return `<div class="check-row">
          <div class="check-main">
            <span class="check-name">${escapeHtml(chk.name || "check")}</span>
            <span class="muted">${escapeHtml([chk.workflow, chk.description].filter(Boolean).join(" · "))}</span>
          </div>
          <div class="icon-actions">
            <span class="badge ${badgeCls}">${escapeHtml(chk.state || chk.bucket || "")}</span>
            ${linkBtn}
          </div>
        </div>`;
      })
      .join("");
    for (const btn of listEl.querySelectorAll("[data-ext-url]")) {
      btn.addEventListener("click", () => openExternal(btn.getAttribute("data-ext-url")));
    }
  }

  function renderDetailActions(detail) {
    const container = $("detail-actions");
    const repoInfo = findRepoEntry(state.repo);
    const stLower = String(detail.state || "OPEN").toLowerCase();
    const isPr = state.selectedType === "pr";
    const buttons = [];

    if (isPr) {
      buttons.push('<button class="btn btn-primary btn-sm" data-action="agent-review">Review with Agent</button>');
      if (detail.checksSummary?.fail > 0) {
        buttons.push('<button class="btn btn-danger btn-sm" data-action="agent-fix-ci">Fix CI</button>');
      }
      if (repoInfo?.workspaceRoot) {
        buttons.push('<button class="btn btn-sm" data-action="checkout">Checkout</button>');
      }
      if (stLower === "open") {
        buttons.push('<button class="btn btn-sm" data-action="review">Review…</button>');
        buttons.push('<button class="btn btn-ok btn-sm" data-action="merge">Merge…</button>');
        buttons.push('<button class="btn btn-danger btn-sm" data-action="close-pr">Close</button>');
      } else if (stLower === "closed") {
        buttons.push('<button class="btn btn-sm" data-action="reopen-pr">Reopen</button>');
      }
    } else {
      buttons.push('<button class="btn btn-primary btn-sm" data-action="agent-solve">Solve with Agent</button>');
      buttons.push('<button class="btn btn-sm" data-action="edit-labels">Labels…</button>');
      if (stLower === "open") {
        buttons.push('<button class="btn btn-danger btn-sm" data-action="close-issue">Close…</button>');
      } else {
        buttons.push('<button class="btn btn-sm" data-action="reopen-issue">Reopen</button>');
      }
    }

    container.innerHTML = buttons.join("");
    for (const btn of container.querySelectorAll("[data-action]")) {
      btn.addEventListener("click", () => handleDetailAction(btn.getAttribute("data-action")));
    }
  }

  function renderTimeline(detail) {
    const events = [];
    if (Array.isArray(detail.reviews)) {
      for (const r of detail.reviews) {
        if (!r || (r.state === "COMMENTED" && !String(r.body || "").trim())) continue;
        events.push({
          kind: "review",
          at: r.submittedAt || r.createdAt || "",
          author: r.author?.login || "reviewer",
          state: r.state || "COMMENTED",
          body: r.body || "",
        });
      }
    }
    if (Array.isArray(detail.comments)) {
      for (const c of detail.comments) {
        if (!c) continue;
        events.push({
          kind: "comment",
          at: c.createdAt || c.updatedAt || "",
          author: c.author?.login || "user",
          body: c.body || "",
        });
      }
    }
    events.sort((a, b) => Date.parse(a.at || 0) - Date.parse(b.at || 0));

    const el = $("detail-timeline");
    if (events.length === 0) {
      el.innerHTML = "";
      return;
    }
    el.innerHTML = events
      .map((ev) => {
        let badge = "";
        if (ev.kind === "review") {
          const cls =
            ev.state === "APPROVED"
              ? "badge-open"
              : ev.state === "CHANGES_REQUESTED"
                ? "badge-closed"
                : "badge-muted";
          badge = `<span class="badge ${cls}">${escapeHtml(ev.state.replace(/_/g, " "))}</span>`;
        }
        return `<section class="card">
          <div class="card-header">
            <span><strong>${escapeHtml(ev.author)}</strong> ${badge}</span>
            <span class="muted">${relTime(ev.at)}</span>
          </div>
          <div class="md-body">${ev.body ? renderMarkdown(ev.body) : '<span class="muted">No review text.</span>'}</div>
        </section>`;
      })
      .join("");
  }

  function renderDetail() {
    const emptyEl = $("detail-empty");
    const contentEl = $("detail-content");
    if (!state.selectedNumber) {
      emptyEl.classList.remove("hidden");
      contentEl.classList.add("hidden");
      $("empty-title").textContent = "Select a Pull Request or Issue";
      $("empty-sub").textContent = state.repo
        ? `Browsing ${state.repo}`
        : "Pick a repository above or create a new item.";
      return;
    }
    if (state.loadingDetail) {
      emptyEl.classList.remove("hidden");
      contentEl.classList.add("hidden");
      $("empty-title").textContent = `Loading #${state.selectedNumber}…`;
      $("empty-sub").textContent = state.repo;
      return;
    }
    if (state.detailError || !state.detail) {
      emptyEl.classList.remove("hidden");
      contentEl.classList.add("hidden");
      $("empty-title").textContent = `Could not load #${state.selectedNumber}`;
      $("empty-sub").textContent = state.detailError || "Unknown error.";
      return;
    }

    const d = state.detail;
    const isPr = state.selectedType === "pr";
    const stLower = String(d.state || "OPEN").toLowerCase();
    emptyEl.classList.add("hidden");
    contentEl.classList.remove("hidden");

    const stateBadge = $("detail-state-badge");
    stateBadge.className = `badge ${stLower === "merged" ? "badge-merged" : stLower === "closed" ? "badge-closed" : "badge-open"}`;
    stateBadge.textContent = d.state || "OPEN";
    $("detail-number").textContent = `#${d.number}`;
    $("detail-draft-badge").classList.toggle("hidden", !(isPr && d.isDraft));

    const revBadge = $("detail-review-badge");
    if (isPr && d.reviewDecision) {
      revBadge.classList.remove("hidden");
      revBadge.className = `badge ${d.reviewDecision === "APPROVED" ? "badge-open" : d.reviewDecision === "CHANGES_REQUESTED" ? "badge-closed" : "badge-warn"}`;
      revBadge.textContent = d.reviewDecision.replace(/_/g, " ");
    } else {
      revBadge.classList.add("hidden");
    }

    $("detail-title").textContent = d.title || "";
    const metaParts = [];
    if (d.author) metaParts.push(`<span>by <strong>${escapeHtml(d.author)}</strong></span>`);
    if (d.createdAt) metaParts.push(`<span>opened ${relTime(d.createdAt)}</span>`);
    if (isPr && (d.headRefName || d.baseRefName)) {
      metaParts.push(`<span class="branch-pill">${escapeHtml(d.headRefName)} → ${escapeHtml(d.baseRefName)}</span>`);
    }
    if (isPr && (d.additions || d.deletions)) {
      metaParts.push(`<span class="diffstat-add">+${d.additions}</span> <span class="diffstat-del">-${d.deletions}</span>`);
    }
    if (!isPr && d.stateReason) {
      metaParts.push(`<span>(${escapeHtml(d.stateReason.toLowerCase())})</span>`);
    }
    $("detail-meta").innerHTML = metaParts.join(" · ");
    $("detail-labels").innerHTML = renderLabelsHtml(d.labels);
    renderDetailActions(d);

    $("pr-subtabs").classList.toggle("hidden", !isPr);
    if (isPr) {
      $("subtab-files-count").textContent = d.changedFiles ? `(${d.changedFiles})` : "";
      $("subtab-checks-count").textContent = d.checksSummary?.total ? `(${d.checksSummary.total})` : "";
    } else {
      state.subtab = "conversation";
    }

    $("detail-body-author").textContent = d.author || "author";
    $("detail-body-time").textContent = relTime(d.createdAt || d.updatedAt);
    $("detail-body").innerHTML = renderMarkdown(d.body);

    const linkedEl = $("detail-linked-prs");
    if (!isPr && Array.isArray(d.closedByPullRequestsReferences) && d.closedByPullRequestsReferences.length > 0) {
      linkedEl.classList.remove("hidden");
      linkedEl.innerHTML =
        '<span class="muted">Linked PRs:</span>' +
        d.closedByPullRequestsReferences
          .map((ref) => `<button class="btn btn-sm" data-linked-pr="${ref.number}">#${ref.number}</button>`)
          .join("");
      for (const btn of linkedEl.querySelectorAll("[data-linked-pr]")) {
        btn.addEventListener("click", () => {
          const num = Number.parseInt(btn.getAttribute("data-linked-pr") || "", 10);
          if (Number.isFinite(num)) {
            state.tab = "pr";
            renderTabs();
            void openItem("pr", num, { pushMobile: true });
          }
        });
      }
    } else {
      linkedEl.classList.add("hidden");
    }

    renderTimeline(d);
    setSubtab(isPr ? state.subtab : "conversation");
    renderChecksPane();
    renderDiffPane();
    syncNativeHeader();
  }

  function handleDetailAction(action) {
    const d = state.detail;
    if (!d || !state.repo) return;
    if (action === "agent-review") {
      const prompt = [
        `Review Pull Request #${d.number} in ${state.repo}: "${d.title}"`,
        d.url ? `URL: ${d.url}` : "",
        d.headRefName && d.baseRefName ? `Branch: ${d.headRefName} -> ${d.baseRefName}` : "",
        "",
        "Use the t3lite-github CLI (`pr view`, `pr diff`, `pr checks`) to inspect the changes and provide a concise, actionable code review highlighting bugs, risks, and suggested fixes.",
      ]
        .filter(Boolean)
        .join("\n");
      startAgentThread(prompt, state.repo);
      return;
    }
    if (action === "agent-fix-ci") {
      const prompt = [
        `Investigate and fix failing CI checks on Pull Request #${d.number} in ${state.repo}: "${d.title}"`,
        d.url ? `URL: ${d.url}` : "",
        "",
        "Check `pr checks`, reproduce the failures locally, fix the root cause, and run the relevant verification.",
      ]
        .filter(Boolean)
        .join("\n");
      startAgentThread(prompt, state.repo);
      return;
    }
    if (action === "agent-solve") {
      const prompt = [
        `Solve GitHub Issue #${d.number} in ${state.repo}: "${d.title}"`,
        d.url ? `URL: ${d.url}` : "",
        d.body ? `\nIssue description:\n${d.body.slice(0, 2000)}` : "",
        "",
        "Inspect the issue and relevant codebase files, implement a minimal fix, and verify with tests.",
      ]
        .filter(Boolean)
        .join("\n");
      startAgentThread(prompt, state.repo);
      return;
    }
    if (action === "checkout") {
      void runMutation("Checked out PR branch", () =>
        callPlugin("github.pr.checkout", { repo: state.repo, number: d.number }),
      );
      return;
    }
    if (action === "review") {
      openReviewModal(d);
      return;
    }
    if (action === "merge") {
      openMergeModal(d);
      return;
    }
    if (action === "close-pr") {
      void runMutation(`Closed PR #${d.number}`, async () => {
        await callPlugin("github.pr.setState", { repo: state.repo, number: d.number, state: "closed" });
        await refreshAfterMutation();
      });
      return;
    }
    if (action === "reopen-pr") {
      void runMutation(`Reopened PR #${d.number}`, async () => {
        await callPlugin("github.pr.setState", { repo: state.repo, number: d.number, state: "open" });
        await refreshAfterMutation();
      });
      return;
    }
    if (action === "edit-labels") {
      void openLabelsModal(d);
      return;
    }
    if (action === "close-issue") {
      openCloseIssueModal(d);
      return;
    }
    if (action === "reopen-issue") {
      void runMutation(`Reopened Issue #${d.number}`, async () => {
        await callPlugin("github.issue.setState", { repo: state.repo, number: d.number, state: "open" });
        await refreshAfterMutation();
      });
    }
  }

  async function runMutation(successMessage, fn) {
    try {
      await fn();
      if (successMessage) notify(successMessage, "success");
    } catch (err) {
      notify(err?.message || "Operation failed.", "error");
    }
  }

  async function refreshAfterMutation() {
    await Promise.all([
      loadList({ refresh: true }),
      state.selectedNumber && state.selectedType
        ? loadDetail(state.selectedType, state.selectedNumber, { refresh: true })
        : Promise.resolve(),
    ]);
  }

  async function ensureRepoMeta(repo) {
    const key = repo.toLowerCase();
    if (state.repoMetaCache.has(key)) return state.repoMetaCache.get(key);
    try {
      const meta = await callPlugin("github.repo.meta", { repo });
      state.repoMetaCache.set(key, meta);
      return meta;
    } catch {
      return null;
    }
  }

  function closeModal() {
    state.modalOpen = false;
    $("modal-backdrop").classList.add("hidden");
    $("modal-body").innerHTML = "";
    $("modal-footer").innerHTML = "";
    syncBackState();
  }

  function openModal({ title, bodyHtml, footerHtml, onMount }) {
    $("modal-title").textContent = title;
    $("modal-body").innerHTML = bodyHtml;
    $("modal-footer").innerHTML = footerHtml;
    $("modal-backdrop").classList.remove("hidden");
    state.modalOpen = true;
    syncBackState();
    if (typeof onMount === "function") {
      onMount($("modal-body"), $("modal-footer"));
    }
  }

  function registerProjectInHost(workspaceRoot, title) {
    if (!workspaceRoot) return Promise.resolve({ ok: false });
    if (api?.host && typeof api.host.addProject === "function") {
      return api.host.addProject({ workspaceRoot, title }).catch(() => ({ ok: false }));
    }
    return new Promise((resolve) => {
      const id = `addproj_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`;
      let settled = false;
      const finish = (value) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        window.removeEventListener("message", onMsg);
        resolve(value);
      };
      const onMsg = (ev) => {
        const msg = ev?.data;
        if (!msg || typeof msg !== "object" || msg.__t3Plugin !== 1) return;
        if (msg.type === "hostActionResult" && msg.id === id) {
          finish(msg.error ? { ok: false, error: msg.error } : msg.result || { ok: true });
        }
      };
      const timer = setTimeout(() => finish({ ok: false }), 5000);
      window.addEventListener("message", onMsg);
      const payload = {
        __t3Plugin: 1,
        type: "hostAction",
        id,
        pluginId: api?.pluginId || "github",
        pageId: api?.pageId || "github",
        action: "addProject",
        payload: { workspaceRoot, title },
      };
      try {
        if (window.ReactNativeWebView && typeof window.ReactNativeWebView.postMessage === "function") {
          window.ReactNativeWebView.postMessage(JSON.stringify(payload));
        } else if (window.parent && window.parent !== window) {
          window.parent.postMessage(payload, "*");
        } else {
          finish({ ok: false });
        }
      } catch {
        finish({ ok: false });
      }
    });
  }

  function guessRepoName(rawInput) {
    const cleaned = String(rawInput || "")
      .trim()
      .replace(/^(?:git\s+clone|gh\s+repo\s+clone)\s+/i, "")
      .replace(/\.git$/i, "")
      .replace(/\/+$/, "");
    const colonParts = cleaned.includes("://") ? null : /^[^@\s/:]+@[^:\s]+:(.+)$/.exec(cleaned);
    const tailPath = colonParts ? colonParts[1] : cleaned;
    const parts = tailPath.split("/").filter(Boolean);
    return parts.length >= 2 ? parts[parts.length - 1] : "";
  }

  function openRepoPickerModal() {
    const defaultBase = state.defaultCloneBaseDir || "~/Repos";
    const bodyHtml = `
      <div class="field">
        <span class="field-label">Add / clone repository</span>
        <div class="segmented" role="tablist" aria-label="Add method" id="repo-method-tabs">
          <button type="button" class="seg-btn active" data-method="gh">gh Clone</button>
          <button type="button" class="seg-btn" data-method="ssh">SSH Clone</button>
          <button type="button" class="seg-btn" data-method="track">Track Only</button>
        </div>
      </div>
      <div class="field">
        <label class="field-label" for="repo-add-input" id="repo-add-label">Repository (owner/repo, HTTPS URL, or SSH URL)</label>
        <input id="repo-add-input" class="input" placeholder="e.g. neomody77/t3lite or git@github.com:owner/repo.git" />
      </div>
      <div class="field" id="repo-dest-field">
        <label class="field-label" for="repo-dest-input">Clone destination (optional)</label>
        <input id="repo-dest-input" class="input" placeholder="${escapeHtml(`${defaultBase}/<repo>`)}" />
      </div>
      <div class="repo-add-actions">
        <button id="btn-repo-add-go" class="btn btn-primary btn-sm">Clone via gh</button>
      </div>
      <div class="field">
        <div style="display:flex;align-items:center;justify-content:space-between;">
          <span class="field-label">Available repositories</span>
          <button id="btn-load-remote-repos" class="btn btn-sm">Load from gh</button>
        </div>
        <div id="repo-picker-list" class="repo-picker-list"></div>
      </div>`;
    openModal({
      title: "Add / Select Repository",
      bodyHtml,
      footerHtml: '<button id="btn-modal-done" class="btn btn-sm">Close</button>',
      onMount: (body, footer) => {
        const listEl = body.querySelector("#repo-picker-list");
        const addInput = body.querySelector("#repo-add-input");
        const destField = body.querySelector("#repo-dest-field");
        const destInput = body.querySelector("#repo-dest-input");
        const addBtn = body.querySelector("#btn-repo-add-go");
        const methodTabs = [...body.querySelectorAll("#repo-method-tabs [data-method]")];
        let activeMethod = "gh";
        let methodLocked = false;

        const updateMethodUi = () => {
          for (const tab of methodTabs) {
            const on = tab.getAttribute("data-method") === activeMethod;
            tab.classList.toggle("active", on);
          }
          destField.classList.toggle("hidden", activeMethod === "track");
          addBtn.textContent =
            activeMethod === "ssh"
              ? "Clone via SSH"
              : activeMethod === "gh"
                ? "Clone via gh"
                : "Add Repository";
          if (activeMethod === "ssh") {
            addInput.placeholder = "git@github.com:owner/repo.git";
          } else if (activeMethod === "gh") {
            addInput.placeholder = "owner/repo or https://github.com/owner/repo";
          } else {
            addInput.placeholder = "owner/repo (browse PRs & Issues only)";
          }
          const name = guessRepoName(addInput.value);
          destInput.placeholder = `${state.defaultCloneBaseDir || "~/Repos"}/${name || "<repo>"}`;
        };

        const runAdd = async (targetInput, methodOverride, destOverride, triggerBtn) => {
          const raw = String(targetInput || "").trim();
          if (!raw) {
            notify("Enter a repository (owner/repo or SSH URL).", "warning");
            return;
          }
          const btn = triggerBtn || addBtn;
          const prevLabel = btn.textContent;
          btn.disabled = true;
          btn.textContent = methodOverride === "track" ? "Adding…" : "Cloning…";
          try {
            const res = await callPlugin("github.repo.add", {
              input: raw,
              method: methodOverride,
              destinationPath: methodOverride === "track" ? "" : String(destOverride || "").trim(),
            });
            if (res.workspaceRoot && !res.projectRegistered) {
              await registerProjectInHost(res.workspaceRoot, res.title || guessRepoName(raw));
            }
            state.customRepos = state.customRepos.filter(
              (x) => x.toLowerCase() !== String(res.repo || "").toLowerCase(),
            );
            writeStoredList(CUSTOM_REPOS_KEY, state.customRepos);
            const listed = await callPlugin("github.repos", { includeRemote: false, refresh: true });
            if (listed.defaultCloneBaseDir) state.defaultCloneBaseDir = listed.defaultCloneBaseDir;
            state.repos = mergeAllRepos(listed.repos || []);
            renderRepoSelect();
            const actionWord = res.cloned
              ? `Cloned via ${res.method}`
              : res.reusedExisting
                ? "Linked existing checkout"
                : "Added";
            notify(`${actionWord}: ${res.repo}`, "success");
            selectRepo(res.repo);
            closeModal();
          } catch (err) {
            notify(err?.message || "Failed to add repository.", "error");
          } finally {
            btn.disabled = false;
            btn.textContent = prevLabel;
          }
        };

        const renderPickerList = (repos) => {
          if (!repos.length) {
            listEl.innerHTML = '<div class="muted">No repositories yet.</div>';
            return;
          }
          listEl.innerHTML = repos
            .map((r) => {
              const badge =
                r.source === "project"
                  ? "project"
                  : r.source === "cloned"
                    ? "cloned"
                    : r.source === "saved"
                      ? "saved"
                      : r.source === "config"
                        ? "default"
                        : r.source === "custom"
                          ? "custom"
                          : r.isPrivate
                            ? "private"
                            : "github";
              const canClone = !r.workspaceRoot;
              const cloneBtns = canClone
                ? `<button class="btn btn-sm" data-clone-repo="${escapeHtml(r.repo)}" data-clone-method="ssh">SSH</button>
                   <button class="btn btn-sm" data-clone-repo="${escapeHtml(r.repo)}" data-clone-method="gh">gh</button>`
                : "";
              const rm =
                r.source === "saved" || r.source === "cloned" || r.source === "custom"
                  ? `<button class="btn btn-sm btn-danger" data-rm-repo="${escapeHtml(r.repo)}">Remove</button>`
                  : "";
              return `<div class="repo-picker-item" data-pick-repo="${escapeHtml(r.repo)}">
                <div style="min-width:0;">
                  <div style="font-weight:550;word-break:break-all;">${escapeHtml(r.repo)}</div>
                  <div class="muted">${escapeHtml(r.projectTitle || r.description || badge)}</div>
                </div>
                <div class="icon-actions repo-item-actions">
                  ${cloneBtns}
                  <span class="badge badge-muted">${badge}</span>
                  ${rm}
                </div>
              </div>`;
            })
            .join("");
          for (const item of listEl.querySelectorAll("[data-pick-repo]")) {
            item.addEventListener("click", (ev) => {
              if (ev.target.closest("[data-rm-repo], [data-clone-repo]")) return;
              const picked = item.getAttribute("data-pick-repo");
              if (picked) {
                selectRepo(picked);
                closeModal();
              }
            });
          }
          for (const btn of listEl.querySelectorAll("[data-clone-repo]")) {
            btn.addEventListener("click", (ev) => {
              ev.stopPropagation();
              const target = btn.getAttribute("data-clone-repo");
              const m = btn.getAttribute("data-clone-method") || "gh";
              if (target) void runAdd(target, m, "", btn);
            });
          }
          for (const btn of listEl.querySelectorAll("[data-rm-repo]")) {
            btn.addEventListener("click", async (ev) => {
              ev.stopPropagation();
              const target = btn.getAttribute("data-rm-repo");
              if (!target) return;
              try {
                await callPlugin("github.repo.remove", { repo: target });
              } catch {}
              state.customRepos = state.customRepos.filter((x) => x.toLowerCase() !== target.toLowerCase());
              writeStoredList(CUSTOM_REPOS_KEY, state.customRepos);
              try {
                const listed = await callPlugin("github.repos", { includeRemote: false, refresh: true });
                state.repos = mergeAllRepos(listed.repos || []);
              } catch {
                state.repos = state.repos.filter((r) => r.repo.toLowerCase() !== target.toLowerCase());
              }
              renderRepoSelect();
              renderPickerList(state.repos);
            });
          }
        };

        for (const tab of methodTabs) {
          tab.addEventListener("click", () => {
            activeMethod = tab.getAttribute("data-method") || "gh";
            methodLocked = true;
            updateMethodUi();
          });
        }
        addInput.addEventListener("input", () => {
          const val = addInput.value.trim();
          if (!methodLocked && (val.startsWith("git@") || val.startsWith("ssh://") || /^git\s+clone\s+git@/i.test(val))) {
            activeMethod = "ssh";
          }
          updateMethodUi();
        });
        updateMethodUi();
        renderPickerList(state.repos);

        addBtn.addEventListener("click", () => {
          void runAdd(addInput.value, activeMethod, destInput.value, addBtn);
        });
        addInput.addEventListener("keydown", (ev) => {
          if (ev.key === "Enter") void runAdd(addInput.value, activeMethod, destInput.value, addBtn);
        });
        destInput.addEventListener("keydown", (ev) => {
          if (ev.key === "Enter") void runAdd(addInput.value, activeMethod, destInput.value, addBtn);
        });
        body.querySelector("#btn-load-remote-repos").addEventListener("click", async (ev) => {
          const btn = ev.currentTarget;
          btn.disabled = true;
          btn.textContent = "Loading…";
          try {
            const res = await callPlugin("github.repos", { includeRemote: true, refresh: true });
            if (res.defaultCloneBaseDir) state.defaultCloneBaseDir = res.defaultCloneBaseDir;
            const merged = mergeAllRepos(res.repos || []);
            state.repos = merged;
            renderRepoSelect();
            renderPickerList(merged);
            updateMethodUi();
          } catch (err) {
            notify(err?.message || "Failed to list GitHub repos.", "error");
          } finally {
            btn.disabled = false;
            btn.textContent = "Load from gh";
          }
        });
        footer.querySelector("#btn-modal-done").addEventListener("click", closeModal);
      },
    });
  }

  async function openCreateModal() {
    if (!state.repo) {
      openRepoPickerModal();
      return;
    }
    const isPr = state.tab === "pr";
    const meta = await ensureRepoMeta(state.repo);
    const repoInfo = findRepoEntry(state.repo);
    const defaultBase = meta?.defaultBranch || "main";
    const defaultHead = repoInfo?.currentBranch && repoInfo.currentBranch !== defaultBase ? repoInfo.currentBranch : "";
    const labelsHtml = Array.isArray(meta?.labels) && meta.labels.length > 0
      ? `<div class="label-checklist">${meta.labels
          .slice(0, 24)
          .map(
            (l) =>
              `<label class="label-toggle"><input type="checkbox" name="label" value="${escapeHtml(l.name)}" /><span>${escapeHtml(l.name)}</span></label>`,
          )
          .join("")}</div>`
      : '<input id="create-labels-input" class="input" placeholder="bug, enhancement" />';

    const bodyHtml = `
      <div class="field">
        <label class="field-label" for="create-title">Title</label>
        <input id="create-title" class="input" placeholder="${isPr ? "Short summary of your changes" : "Short issue title"}" />
      </div>
      ${
        isPr
          ? `<div class="field-row">
              <div class="field">
                <label class="field-label" for="create-head">Head branch</label>
                <input id="create-head" class="input mono" value="${escapeHtml(defaultHead)}" placeholder="feature/my-branch" />
              </div>
              <div class="field">
                <label class="field-label" for="create-base">Base branch</label>
                <input id="create-base" class="input mono" value="${escapeHtml(defaultBase)}" placeholder="main" />
              </div>
            </div>
            <label class="checkbox-row"><input id="create-draft" type="checkbox" /><span>Open as Draft PR</span></label>`
          : `<div class="field">
              <label class="field-label" for="create-assignees">Assignees (comma-separated logins)</label>
              <input id="create-assignees" class="input" placeholder="e.g. octocat" />
            </div>`
      }
      <div class="field">
        <label class="field-label" for="create-body">Description (Markdown)</label>
        <textarea id="create-body" class="textarea" rows="5" placeholder="Details…"></textarea>
      </div>
      <div class="field">
        <span class="field-label">Labels</span>
        ${labelsHtml}
      </div>`;

    openModal({
      title: isPr ? `New PR · ${state.repo}` : `New Issue · ${state.repo}`,
      bodyHtml,
      footerHtml: `
        <button id="btn-create-cancel" class="btn btn-sm">Cancel</button>
        <button id="btn-create-submit" class="btn btn-primary btn-sm">${isPr ? "Create PR" : "Create Issue"}</button>`,
      onMount: (body, footer) => {
        footer.querySelector("#btn-create-cancel").addEventListener("click", closeModal);
        const submitBtn = footer.querySelector("#btn-create-submit");
        submitBtn.addEventListener("click", async () => {
          const title = body.querySelector("#create-title").value.trim();
          const desc = body.querySelector("#create-body").value;
          if (!title) {
            notify("Title is required.", "warning");
            return;
          }
          const checkedLabels = [...body.querySelectorAll('input[name="label"]:checked')].map((el) => el.value);
          const labelsInput = body.querySelector("#create-labels-input");
          const labels = checkedLabels.length
            ? checkedLabels
            : labelsInput
              ? labelsInput.value.split(",").map((s) => s.trim()).filter(Boolean)
              : [];
          submitBtn.disabled = true;
          submitBtn.textContent = "Creating…";
          try {
            let res;
            if (isPr) {
              res = await callPlugin("github.pr.create", {
                repo: state.repo,
                title,
                body: desc,
                head: body.querySelector("#create-head").value.trim() || undefined,
                base: body.querySelector("#create-base").value.trim() || undefined,
                draft: Boolean(body.querySelector("#create-draft").checked),
                labels,
              });
            } else {
              const assignees = body
                .querySelector("#create-assignees")
                .value.split(",")
                .map((s) => s.trim())
                .filter(Boolean);
              res = await callPlugin("github.issue.create", {
                repo: state.repo,
                title,
                body: desc,
                labels,
                assignees,
              });
            }
            closeModal();
            notify(`Created ${isPr ? "PR" : "Issue"}${res.number ? ` #${res.number}` : ""}`, "success");
            await loadList({ refresh: true });
            if (res.number) {
              await openItem(state.tab, res.number, { pushMobile: true });
            }
          } catch (err) {
            notify(err?.message || "Create failed.", "error");
            submitBtn.disabled = false;
            submitBtn.textContent = isPr ? "Create PR" : "Create Issue";
          }
        });
      },
    });
  }

  function openReviewModal(d) {
    const bodyHtml = `
      <div class="radio-group">
        <label class="radio-option"><input type="radio" name="rev-event" value="comment" checked /><div><strong>Comment</strong><div class="muted">Submit general feedback without explicit approval.</div></div></label>
        <label class="radio-option"><input type="radio" name="rev-event" value="approve" /><div><strong>Approve</strong><div class="muted">Submit feedback and approve merging.</div></div></label>
        <label class="radio-option"><input type="radio" name="rev-event" value="request-changes" /><div><strong>Request changes</strong><div class="muted">Feedback that should be addressed before merging.</div></div></label>
      </div>
      <div class="field">
        <label class="field-label" for="rev-body">Review comment</label>
        <textarea id="rev-body" class="textarea" rows="4" placeholder="Required for Comment and Request changes…"></textarea>
      </div>`;
    openModal({
      title: `Review PR #${d.number}`,
      bodyHtml,
      footerHtml: `
        <button id="btn-rev-cancel" class="btn btn-sm">Cancel</button>
        <button id="btn-rev-submit" class="btn btn-primary btn-sm">Submit review</button>`,
      onMount: (body, footer) => {
        footer.querySelector("#btn-rev-cancel").addEventListener("click", closeModal);
        const submitBtn = footer.querySelector("#btn-rev-submit");
        submitBtn.addEventListener("click", async () => {
          const event = body.querySelector('input[name="rev-event"]:checked')?.value || "comment";
          const revBody = body.querySelector("#rev-body").value.trim();
          if (event !== "approve" && !revBody) {
            notify("Please enter a review comment.", "warning");
            return;
          }
          submitBtn.disabled = true;
          try {
            await callPlugin("github.pr.review", { repo: state.repo, number: d.number, event, body: revBody });
            closeModal();
            notify(`Submitted ${event} review`, "success");
            await refreshAfterMutation();
          } catch (err) {
            notify(err?.message || "Failed to submit review.", "error");
            submitBtn.disabled = false;
          }
        });
      },
    });
  }

  function openMergeModal(d) {
    const bodyHtml = `
      <div class="muted">Merge <strong>#${d.number} ${escapeHtml(d.title)}</strong> into <span class="branch-pill">${escapeHtml(d.baseRefName)}</span></div>
      <div class="radio-group">
        <label class="radio-option"><input type="radio" name="merge-method" value="squash" checked /><div><strong>Squash and merge</strong><div class="muted">Combine commits into a single commit on base branch.</div></div></label>
        <label class="radio-option"><input type="radio" name="merge-method" value="merge" /><div><strong>Create a merge commit</strong><div class="muted">Preserve full branch commit history.</div></div></label>
        <label class="radio-option"><input type="radio" name="merge-method" value="rebase" /><div><strong>Rebase and merge</strong><div class="muted">Replay commits linearly onto base branch.</div></div></label>
      </div>
      <label class="checkbox-row"><input id="merge-del-branch" type="checkbox" /><span>Delete head branch (${escapeHtml(d.headRefName)}) after merge</span></label>`;
    openModal({
      title: `Merge PR #${d.number}`,
      bodyHtml,
      footerHtml: `
        <button id="btn-merge-cancel" class="btn btn-sm">Cancel</button>
        <button id="btn-merge-submit" class="btn btn-primary btn-sm">Confirm merge</button>`,
      onMount: (body, footer) => {
        footer.querySelector("#btn-merge-cancel").addEventListener("click", closeModal);
        const submitBtn = footer.querySelector("#btn-merge-submit");
        submitBtn.addEventListener("click", async () => {
          const method = body.querySelector('input[name="merge-method"]:checked')?.value || "squash";
          const deleteBranch = Boolean(body.querySelector("#merge-del-branch").checked);
          submitBtn.disabled = true;
          submitBtn.textContent = "Merging…";
          try {
            await callPlugin("github.pr.merge", { repo: state.repo, number: d.number, method, deleteBranch });
            closeModal();
            notify(`Merged PR #${d.number}`, "success");
            await refreshAfterMutation();
          } catch (err) {
            notify(err?.message || "Merge failed.", "error");
            submitBtn.disabled = false;
            submitBtn.textContent = "Confirm merge";
          }
        });
      },
    });
  }

  function openCloseIssueModal(d) {
    const bodyHtml = `
      <div class="radio-group">
        <label class="radio-option"><input type="radio" name="close-reason" value="completed" checked /><div><strong>Completed</strong><div class="muted">Closed as done / resolved.</div></div></label>
        <label class="radio-option"><input type="radio" name="close-reason" value="not planned" /><div><strong>Not planned</strong><div class="muted">Won't fix, duplicate, or out of scope.</div></div></label>
      </div>`;
    openModal({
      title: `Close Issue #${d.number}`,
      bodyHtml,
      footerHtml: `
        <button id="btn-close-cancel" class="btn btn-sm">Cancel</button>
        <button id="btn-close-submit" class="btn btn-danger btn-sm">Close issue</button>`,
      onMount: (body, footer) => {
        footer.querySelector("#btn-close-cancel").addEventListener("click", closeModal);
        const submitBtn = footer.querySelector("#btn-close-submit");
        submitBtn.addEventListener("click", async () => {
          const reason = body.querySelector('input[name="close-reason"]:checked')?.value || "completed";
          submitBtn.disabled = true;
          try {
            await callPlugin("github.issue.setState", { repo: state.repo, number: d.number, state: "closed", reason });
            closeModal();
            notify(`Closed Issue #${d.number}`, "success");
            await refreshAfterMutation();
          } catch (err) {
            notify(err?.message || "Failed to close issue.", "error");
            submitBtn.disabled = false;
          }
        });
      },
    });
  }

  async function openLabelsModal(d) {
    const meta = await ensureRepoMeta(state.repo);
    const currentSet = new Set((d.labels || []).map((l) => l.name));
    const available = Array.isArray(meta?.labels) ? meta.labels : [];
    const seen = new Set(available.map((l) => l.name));
    for (const name of currentSet) {
      if (!seen.has(name)) available.push({ name, color: "" });
    }
    const bodyHtml = `
      <div class="label-checklist">
        ${available
          .map(
            (l) =>
              `<label class="label-toggle"${labelStyleAttr(l.color)}><input type="checkbox" name="edit-label" value="${escapeHtml(l.name)}"${currentSet.has(l.name) ? " checked" : ""} /><span>${escapeHtml(l.name)}</span></label>`,
          )
          .join("") || '<div class="muted">No labels fetched for this repo.</div>'}
      </div>
      <div class="field">
        <label class="field-label" for="extra-labels">Add other labels (comma-separated)</label>
        <input id="extra-labels" class="input" placeholder="optional" />
      </div>`;
    openModal({
      title: `Labels · Issue #${d.number}`,
      bodyHtml,
      footerHtml: `
        <button id="btn-lbl-cancel" class="btn btn-sm">Cancel</button>
        <button id="btn-lbl-submit" class="btn btn-primary btn-sm">Save labels</button>`,
      onMount: (body, footer) => {
        footer.querySelector("#btn-lbl-cancel").addEventListener("click", closeModal);
        const submitBtn = footer.querySelector("#btn-lbl-submit");
        submitBtn.addEventListener("click", async () => {
          const selected = new Set([...body.querySelectorAll('input[name="edit-label"]:checked')].map((el) => el.value));
          const extra = body.querySelector("#extra-labels").value.split(",").map((s) => s.trim()).filter(Boolean);
          for (const x of extra) selected.add(x);
          const addLabels = [...selected].filter((l) => !currentSet.has(l));
          const removeLabels = [...currentSet].filter((l) => !selected.has(l));
          if (!addLabels.length && !removeLabels.length) {
            closeModal();
            return;
          }
          submitBtn.disabled = true;
          try {
            await callPlugin("github.issue.editLabels", { repo: state.repo, number: d.number, addLabels, removeLabels });
            closeModal();
            notify("Updated labels", "success");
            await refreshAfterMutation();
          } catch (err) {
            notify(err?.message || "Failed to update labels.", "error");
            submitBtn.disabled = false;
          }
        });
      },
    });
  }

  async function loadDiff(repo, number) {
    const seq = ++state.diffSeq;
    state.loadingDiff = true;
    state.diffError = "";
    renderDiffPane();
    try {
      const res = await callPlugin("github.pr.diff", { repo, number });
      if (seq !== state.diffSeq) return;
      state.diffData = res;
    } catch (err) {
      if (seq !== state.diffSeq) return;
      state.diffError = err?.message || "Failed to load diff.";
    } finally {
      if (seq === state.diffSeq) {
        state.loadingDiff = false;
        renderDiffPane();
      }
    }
  }

  async function loadChecks(repo, number) {
    const seq = ++state.checksSeq;
    state.loadingChecks = true;
    renderChecksPane();
    try {
      const res = await callPlugin("github.pr.checks", { repo, number });
      if (seq !== state.checksSeq) return;
      state.checksData = res;
      if (state.detail && state.selectedType === "pr" && state.selectedNumber === number) {
        state.detail.checks = res.checks;
        state.detail.checksSummary = res.checksSummary;
        $("subtab-checks-count").textContent = res.checksSummary?.total ? `(${res.checksSummary.total})` : "";
        renderDetailActions(state.detail);
      }
    } catch (err) {
      if (seq !== state.checksSeq) return;
      notify(err?.message || "Failed to refresh checks.", "error");
    } finally {
      if (seq === state.checksSeq) {
        state.loadingChecks = false;
        renderChecksPane();
      }
    }
  }

  async function loadDetail(type, number, { refresh = false } = {}) {
    if (!state.repo || !number) return;
    const seq = ++state.detailSeq;
    state.loadingDetail = true;
    state.detailError = "";
    renderDetail();
    try {
      const method = type === "pr" ? "github.pr.get" : "github.issue.get";
      const res = await callPlugin(method, { repo: state.repo, number, refresh });
      if (seq !== state.detailSeq) return;
      state.detail = type === "pr" ? res.pr : res.issue;
    } catch (err) {
      if (seq !== state.detailSeq) return;
      state.detailError = err?.message || "Failed to load item.";
      state.detail = null;
    } finally {
      if (seq === state.detailSeq) {
        state.loadingDetail = false;
        renderDetail();
      }
    }
  }

  async function openItem(type, number, { pushMobile = false } = {}) {
    state.selectedType = type;
    state.selectedNumber = number;
    state.diffData = null;
    state.diffError = "";
    state.checksData = null;
    state.subtab = "conversation";
    if (pushMobile && isMobileViewport()) {
      state.mobileDetailOpen = true;
    }
    renderList();
    applyMobilePane();
    syncRoute({ replace: false });
    await loadDetail(type, number, { refresh: false });
  }

  function closeMobileDetail() {
    state.mobileDetailOpen = false;
    state.selectedNumber = null;
    state.selectedType = null;
    state.detail = null;
    applyMobilePane();
    renderList();
    renderDetail();
    syncRoute({ replace: true });
  }

  async function loadList({ refresh = false } = {}) {
    if (!state.repo) {
      state.items = [];
      state.listError = "";
      renderList();
      return;
    }
    const seq = ++state.listSeq;
    state.loadingList = true;
    state.listError = "";
    renderList();
    try {
      const method = state.tab === "pr" ? "github.pr.list" : "github.issue.list";
      const res = await callPlugin(method, {
        repo: state.repo,
        state: state.filterState,
        search: state.remoteSearch,
        refresh,
      });
      if (seq !== state.listSeq) return;
      state.items = Array.isArray(res.items) ? res.items : [];
    } catch (err) {
      if (seq !== state.listSeq) return;
      state.listError = err?.message || "Failed to load items.";
      state.items = [];
    } finally {
      if (seq === state.listSeq) {
        state.loadingList = false;
        renderList();
      }
    }
  }

  function selectRepo(repo) {
    const next = String(repo || "").trim();
    if (!next) return;
    const changed = next.toLowerCase() !== state.repo.toLowerCase();
    state.repo = next;
    writeStoredString(LAST_REPO_KEY, next);
    renderRepoSelect();
    if (changed) {
      state.selectedNumber = null;
      state.selectedType = null;
      state.detail = null;
      state.diffData = null;
      state.checksData = null;
      state.mobileDetailOpen = false;
      state.remoteSearch = "";
      state.searchText = "";
      $("search-input").value = "";
      applyMobilePane();
      renderDetail();
    }
    syncRoute({ replace: true });
    void loadList({ refresh: false });
  }

  async function applyIncomingRoute(route) {
    const parsed = parseRoute(route);
    if (!parsed) return;
    state.suppressRouteSync = true;
    try {
      if (parsed.tab) state.tab = parsed.tab;
      if (parsed.state) state.filterState = parsed.state;
      renderTabs();
      if (parsed.repo && !state.repos.some((r) => r.repo.toLowerCase() === parsed.repo.toLowerCase())) {
        state.customRepos.push(parsed.repo);
        writeStoredList(CUSTOM_REPOS_KEY, state.customRepos);
        state.repos = mergeAllRepos(state.repos);
      }
      if (parsed.repo) {
        state.repo = parsed.repo;
        writeStoredString(LAST_REPO_KEY, parsed.repo);
        renderRepoSelect();
      }
      if (state.repo) {
        await loadList({ refresh: false });
      }
      if (parsed.number && parsed.type) {
        state.selectedType = parsed.type;
        state.selectedNumber = parsed.number;
        if (isMobileViewport()) state.mobileDetailOpen = true;
        applyMobilePane();
        await loadDetail(parsed.type, parsed.number, { refresh: false });
      }
    } finally {
      state.suppressRouteSync = false;
    }
  }

  async function initStatus({ refresh = false } = {}) {
    try {
      const status = await callPlugin("github.status", { refresh });
      state.status = status;
      state.defaultCloneBaseDir = status.defaultCloneBaseDir || "";
      state.repos = mergeAllRepos(status.repos || []);
      renderAuthState();
      renderRepoSelect();
      if (state.pendingRoute) {
        const pending = state.pendingRoute;
        state.pendingRoute = null;
        await applyIncomingRoute(pending);
        return;
      }
      if (!state.repo || !state.repos.some((r) => r.repo.toLowerCase() === state.repo.toLowerCase())) {
        state.repo = state.repos[0]?.repo || state.repo || "";
        if (state.repo) writeStoredString(LAST_REPO_KEY, state.repo);
        renderRepoSelect();
      }
      syncNativeHeader();
      if (state.repo) {
        await loadList({ refresh });
      } else {
        renderList();
        renderDetail();
      }
    } catch (err) {
      state.listError = err?.message || "Failed to initialize GitHub plugin.";
      renderList();
    }
  }

  function applyTheme(theme) {
    if (!theme || typeof theme !== "object") return;
    if (theme.appearance) {
      document.documentElement.dataset.t3Appearance = theme.appearance;
    }
    if (theme.variables && typeof theme.variables === "object") {
      for (const [k, v] of Object.entries(theme.variables)) {
        if (typeof v === "string") {
          document.documentElement.style.setProperty(k, v);
        }
      }
    }
  }

  async function submitComment() {
    if (!state.detail || !state.repo) return;
    const input = $("comment-input");
    const body = input.value.trim();
    if (!body) return;
    const btn = $("btn-comment-submit");
    btn.disabled = true;
    try {
      const method = state.selectedType === "pr" ? "github.pr.comment" : "github.issue.comment";
      await callPlugin(method, { repo: state.repo, number: state.detail.number, body });
      input.value = "";
      notify("Comment posted", "success");
      await refreshAfterMutation();
    } catch (err) {
      notify(err?.message || "Failed to post comment.", "error");
    } finally {
      btn.disabled = false;
    }
  }

  function bindEvents() {
    $("repo-select").addEventListener("change", (ev) => selectRepo(ev.target.value));
    $("btn-repo-picker").addEventListener("click", openRepoPickerModal);
    $("btn-refresh").addEventListener("click", () => {
      void initStatus({ refresh: true });
    });
    $("btn-auth-retry").addEventListener("click", () => {
      void initStatus({ refresh: true });
    });
    $("btn-new").addEventListener("click", () => {
      void openCreateModal();
    });
    $("tab-pr").addEventListener("click", () => {
      if (state.tab === "pr") return;
      state.tab = "pr";
      state.remoteSearch = "";
      renderTabs();
      syncRoute({ replace: true });
      syncNativeHeader();
      void loadList({ refresh: false });
    });
    $("tab-issue").addEventListener("click", () => {
      if (state.tab === "issue") return;
      state.tab = "issue";
      state.remoteSearch = "";
      renderTabs();
      syncRoute({ replace: true });
      syncNativeHeader();
      void loadList({ refresh: false });
    });

    const searchInput = $("search-input");
    searchInput.addEventListener("input", () => {
      state.searchText = searchInput.value;
      if (!state.searchText.trim() && state.remoteSearch) {
        state.remoteSearch = "";
        void loadList({ refresh: false });
        return;
      }
      renderList();
    });
    searchInput.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        state.remoteSearch = searchInput.value.trim();
        void loadList({ refresh: true });
      }
    });

    $("btn-mobile-back").addEventListener("click", closeMobileDetail);
    $("btn-detail-refresh").addEventListener("click", () => {
      if (state.selectedType && state.selectedNumber) {
        state.diffData = null;
        state.checksData = null;
        void loadDetail(state.selectedType, state.selectedNumber, { refresh: true });
      }
    });
    $("btn-open-external").addEventListener("click", () => {
      if (state.detail?.url) openExternal(state.detail.url);
    });
    $("btn-comment-submit").addEventListener("click", () => {
      void submitComment();
    });
    $("comment-input").addEventListener("keydown", (ev) => {
      if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter") {
        ev.preventDefault();
        void submitComment();
      }
    });
    $("btn-checks-refresh").addEventListener("click", () => {
      if (state.selectedType === "pr" && state.selectedNumber) {
        void loadChecks(state.repo, state.selectedNumber);
      }
    });

    for (const btn of document.querySelectorAll(".subtab")) {
      btn.addEventListener("click", () => setSubtab(btn.getAttribute("data-subtab") || "conversation"));
    }

    $("btn-modal-close").addEventListener("click", closeModal);
    $("modal-backdrop").addEventListener("click", (ev) => {
      if (ev.target === $("modal-backdrop")) closeModal();
    });

    document.addEventListener("click", (ev) => {
      const link = ev.target.closest?.("a[data-ext-url]");
      if (!link) return;
      ev.preventDefault();
      openExternal(link.getAttribute("data-ext-url"));
    });

    document.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape" && state.modalOpen) closeModal();
    });

    window.addEventListener("resize", () => syncBackState());
  }

  function handleBack() {
    if (state.modalOpen) {
      closeModal();
      return;
    }
    if (isMobileViewport() && state.mobileDetailOpen) {
      closeMobileDetail();
    }
  }

  function handleHeaderAction(actionId) {
    switch (actionId) {
      case "newItem":
        void openCreateModal();
        break;
      case "refreshList":
        void initStatus({ refresh: true });
        break;
      case "repoPicker":
        openRepoPickerModal();
        break;
      case "refreshDetail":
        if (state.selectedType && state.selectedNumber) {
          state.diffData = null;
          state.checksData = null;
          void loadDetail(state.selectedType, state.selectedNumber, { refresh: true });
        }
        break;
      case "openExternal":
        if (state.detail?.url) openExternal(state.detail.url);
        break;
      case "agentReview":
        handleDetailAction("agent-review");
        break;
      case "agentSolve":
        handleDetailAction("agent-solve");
        break;
      default:
        break;
    }
  }

  renderTabs();
  bindEvents();

  if (api) {
    api.onThemeChange?.((theme) => applyTheme(theme));
    api.onBack?.(handleBack);
    api.onHeaderAction?.((action) => {
      const id = typeof action === "string" ? action : action?.id || action?.actionId || "";
      handleHeaderAction(id);
    });
    api.onRouteChange?.((route) => {
      if (!state.initialized) {
        state.pendingRoute = route;
        return;
      }
      void applyIncomingRoute(route);
    });
    api.onContextChange?.((ctx) => {
      if (ctx?.theme) applyTheme(ctx.theme);
      if (Array.isArray(ctx?.projects)) state.projects = ctx.projects;
      if (ctx?.route && !state.initialized) {
        state.pendingRoute = ctx.route;
      }
      if (!state.initialized) {
        state.initialized = true;
        void initStatus({ refresh: false });
      }
    });
    api
      .getContext?.()
      .then((ctx) => {
        if (state.initialized || !ctx) return;
        if (ctx?.theme) applyTheme(ctx.theme);
        if (Array.isArray(ctx?.projects)) state.projects = ctx.projects;
        if (ctx?.route) state.pendingRoute = ctx.route;
        state.initialized = true;
        void initStatus({ refresh: false });
      })
      .catch(() => {});
  } else {
    state.initialized = true;
    void initStatus({ refresh: false });
  }
})();
