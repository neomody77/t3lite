(function () {
  const plugin = window.t3Plugin;
  const isNative = Boolean(window.ReactNativeWebView);
  if (isNative) {
    document.body.classList.add("has-native-header");
  }

  const state = {
    jobs: [],
    runs: [],
    selectedJobId: null,
    selectedRunId: null,
    selectedRun: null,
    filterKind: "all",
    searchQuery: "",
    editingJobId: null,
    formKind: "script",
    hostMeta: { projects: [], providers: [], defaultModelSelection: null, defaultShell: "" },
    pollTimer: null,
    previewTimer: null,
  };

  const $ = (id) => document.getElementById(id);

  function fmtTime(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString(undefined, {
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  }

  function fmtDuration(ms) {
    if (ms === null || ms === undefined) return "—";
    if (ms < 1000) return `${ms}ms`;
    if (ms < 60000) return `${(ms / 1000).toFixed(1)}s`;
    const m = Math.floor(ms / 60000);
    const s = Math.round((ms % 60000) / 1000);
    return `${m}m${s}s`;
  }

  function statusLabel(status) {
    if (!status) return "never";
    return String(status).replace(/_/g, " ");
  }

  function notify(message, tone = "info") {
    plugin.host.notify({ message, tone }).catch(() => {});
  }

  function syncNativeHeader() {
    if (!isNative) return;
    const job = currentJob();
    const actions = job
      ? [
          { id: "jobs", label: "Jobs", icon: "menu" },
          { id: "run", label: "Run Now", icon: "refresh" },
          { id: "new", label: "New Job", icon: "plus", overflow: true },
          { id: "edit", label: "Edit", icon: "edit", overflow: true },
          {
            id: "toggle",
            label: job.enabled ? "Disable" : "Enable",
            icon: "save",
            overflow: true,
          },
          {
            id: "delete",
            label: "Delete",
            icon: "delete",
            overflow: true,
            destructive: true,
          },
        ]
      : [
          { id: "new", label: "New Job", icon: "plus" },
          { id: "refresh", label: "Refresh", icon: "refresh" },
        ];
    plugin.host
      .setHeader({
        title: job ? job.name : "Crontab",
        subtitle: job ? job.schedule : `${state.jobs.length} jobs`,
        actions,
      })
      .catch(() => {});
  }

  function currentJob() {
    return state.jobs.find((j) => j.id === state.selectedJobId) || null;
  }

  function syncBackState() {
    const hasOverlay =
      !$("modal-backdrop").classList.contains("hidden") ||
      $("sidebar").classList.contains("open");
    if (plugin.host && typeof plugin.host.setBackState === "function") {
      plugin.host.setBackState({ hasOverlay }).catch(() => {});
    }
  }

  function toggleSidebar(open) {
    const sb = $("sidebar");
    const bd = $("sidebar-backdrop");
    const shouldOpen = open === undefined ? !sb.classList.contains("open") : Boolean(open);
    sb.classList.toggle("open", shouldOpen);
    bd.classList.toggle("hidden", !shouldOpen);
    syncBackState();
  }

  function filteredJobs() {
    const q = state.searchQuery.trim().toLowerCase();
    return state.jobs.filter((j) => {
      if (state.filterKind !== "all" && j.kind !== state.filterKind) return false;
      if (!q) return true;
      const hay = [j.name, j.description, j.schedule, j.script?.command, j.agent?.prompt]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();
      return hay.includes(q);
    });
  }

  function renderJobList() {
    const list = $("job-list");
    list.innerHTML = "";
    const items = filteredJobs();
    if (items.length === 0) {
      const empty = document.createElement("div");
      empty.className = "muted";
      empty.style.padding = "12px";
      empty.textContent = state.jobs.length === 0 ? "No jobs yet." : "No matching jobs.";
      list.appendChild(empty);
      return;
    }
    for (const job of items) {
      const btn = document.createElement("button");
      btn.className =
        "job-item" +
        (job.id === state.selectedJobId ? " active" : "") +
        (!job.enabled ? " disabled" : "");

      const top = document.createElement("div");
      top.className = "job-item-top";

      const titleWrap = document.createElement("div");
      titleWrap.className = "job-item-title-wrap";
      const dot = document.createElement("span");
      dot.className = "dot " + (!job.enabled ? "disabled" : job.lastRunStatus || "");
      const name = document.createElement("span");
      name.className = "job-item-name";
      name.textContent = job.name;
      titleWrap.append(dot, name);

      const badge = document.createElement("span");
      badge.className = "kind-badge " + job.kind;
      badge.textContent = job.kind;
      top.append(titleWrap, badge);

      const meta = document.createElement("div");
      meta.className = "job-item-meta";
      const expr = document.createElement("span");
      expr.className = "mono";
      expr.textContent = job.schedule;
      const next = document.createElement("span");
      next.textContent = job.enabled ? (job.nextRunAt ? fmtTime(job.nextRunAt) : "—") : "paused";
      meta.append(expr, next);

      btn.append(top, meta);
      btn.addEventListener("click", () => {
        selectJob(job.id, { replace: false });
        toggleSidebar(false);
      });
      list.appendChild(btn);
    }
  }

  async function renderDetail() {
    const job = currentJob();
    document.body.classList.toggle("is-list-view", !job);
    syncNativeHeader();
    if (!job) {
      $("detail-pane").classList.add("hidden");
      $("empty-state").classList.remove("hidden");
      return;
    }
    $("empty-state").classList.add("hidden");
    $("detail-pane").classList.remove("hidden");

    const kindBadge = $("detail-kind");
    kindBadge.className = "kind-badge " + job.kind;
    kindBadge.textContent = job.kind === "agent" ? "Agent" : "Script";

    const st = !job.enabled ? "disabled" : job.lastRunStatus || "";
    const statusBadge = $("detail-status-badge");
    statusBadge.className = "status-badge " + st;
    statusBadge.textContent = !job.enabled ? "paused" : statusLabel(job.lastRunStatus);

    $("detail-title").textContent = job.name;
    $("detail-desc").textContent = job.description || "";
    $("btn-toggle-enabled").textContent = job.enabled ? "Disable" : "Enable";

    $("detail-schedule-expr").textContent = job.schedule + (job.timezone ? ` (${job.timezone})` : "");
    $("detail-schedule-desc").textContent = job.scheduleError || job.scheduleDescription || "";

    const nextWrap = $("detail-next-runs");
    nextWrap.innerHTML = "";
    if (job.enabled) {
      try {
        const preview = await plugin.call("cron.preview", {
          schedule: job.schedule,
          timezone: job.timezone || "",
          count: 3,
        });
        for (const ts of preview.nextRuns || []) {
          const chip = document.createElement("span");
          chip.className = "next-run-chip";
          chip.textContent = fmtTime(ts);
          nextWrap.appendChild(chip);
        }
      } catch (err) {
        nextWrap.textContent = err.message || String(err);
      }
    } else {
      nextWrap.textContent = "Paused — enable this job to resume scheduled runs.";
    }

    const specMeta = $("detail-spec-meta");
    specMeta.innerHTML = "";
    if (job.kind === "script") {
      $("detail-spec-title").textContent = "Shell Script";
      const metaItems = [
        ["Shell", job.script?.shell || state.hostMeta.defaultShell || "default"],
        ["cwd", job.script?.cwd || projectTitle(job.script?.projectId) || "~"],
        ["Timeout", `${job.script?.timeoutSec || 300}s`],
        ["Concurrency", job.concurrency],
      ];
      for (const [k, v] of metaItems) {
        const span = document.createElement("span");
        span.innerHTML = `<strong>${escapeHtml(k)}:</strong> ${escapeHtml(String(v))}`;
        specMeta.appendChild(span);
      }
      $("detail-spec-body").textContent = job.script?.command || "";
    } else {
      $("detail-spec-title").textContent = "Agent Task";
      const metaItems = [
        ["Project", projectTitle(job.agent?.projectId) || "Default"],
        ["Provider", job.agent?.providerInstanceId || "default"],
        ["Model", job.agent?.model || "default"],
        ["Mode", job.agent?.runtimeMode || "full-access"],
        ["Thread", job.agent?.threadMode === "reuse" ? `reuse (${job.agent?.threadId || "auto"})` : "new per run"],
      ];
      for (const [k, v] of metaItems) {
        const span = document.createElement("span");
        span.innerHTML = `<strong>${escapeHtml(k)}:</strong> ${escapeHtml(String(v))}`;
        specMeta.appendChild(span);
      }
      $("detail-spec-body").textContent = job.agent?.prompt || "";
    }
  }

  function escapeHtml(str) {
    return String(str).replace(/[&<>"']/g, (ch) => {
      switch (ch) {
        case "&":
          return "&amp;";
        case "<":
          return "&lt;";
        case ">":
          return "&gt;";
        case '"':
          return "&quot;";
        case "'":
          return "&#39;";
        default:
          return ch;
      }
    });
  }

  function projectTitle(projectId) {
    if (!projectId) return "";
    const p = (state.hostMeta.projects || []).find((x) => x.id === projectId);
    return p ? p.title || p.workspaceRoot : projectId;
  }

  function renderRuns() {
    const container = $("runs-list");
    container.innerHTML = "";
    if (!state.runs.length) {
      const empty = document.createElement("div");
      empty.className = "muted";
      empty.textContent = "No executions recorded yet.";
      container.appendChild(empty);
      $("run-viewer").classList.add("hidden");
      return;
    }
    for (const r of state.runs) {
      const row = document.createElement("button");
      row.className = "run-row" + (r.runId === state.selectedRunId ? " active" : "");

      const left = document.createElement("div");
      left.className = "run-row-left";
      const badge = document.createElement("span");
      badge.className = "status-badge " + r.status;
      badge.textContent = statusLabel(r.status);
      const time = document.createElement("span");
      time.textContent = fmtTime(r.startedAt);
      const trig = document.createElement("span");
      trig.className = "muted";
      trig.textContent = r.trigger;
      left.append(badge, time, trig);

      const right = document.createElement("div");
      right.className = "run-row-right";
      if (r.exitCode !== null && r.exitCode !== undefined) {
        const ec = document.createElement("span");
        ec.textContent = `exit ${r.exitCode}`;
        right.appendChild(ec);
      }
      const dur = document.createElement("span");
      dur.textContent = fmtDuration(r.durationMs);
      right.appendChild(dur);

      row.append(left, right);
      row.addEventListener("click", () => {
        void openRun(r.jobId, r.runId);
      });
      container.appendChild(row);
    }
  }

  function renderRunViewer(run) {
    if (!run) {
      $("run-viewer").classList.add("hidden");
      return;
    }
    $("run-viewer").classList.remove("hidden");
    const st = $("viewer-status");
    st.className = "status-badge " + run.status;
    st.textContent = statusLabel(run.status);
    $("viewer-id").textContent = run.runId;
    $("viewer-timing").textContent = `${fmtTime(run.startedAt)} · ${fmtDuration(run.durationMs)}`;

    const openBtn = $("btn-open-thread");
    if (run.threadId) {
      openBtn.classList.remove("hidden");
    } else {
      openBtn.classList.add("hidden");
    }
    const cancelBtn = $("btn-cancel-run");
    if (run.kind === "script" && run.status === "running") {
      cancelBtn.classList.remove("hidden");
    } else {
      cancelBtn.classList.add("hidden");
    }

    const errBox = $("viewer-error");
    if (run.error) {
      errBox.textContent = run.error;
      errBox.classList.remove("hidden");
    } else {
      errBox.classList.add("hidden");
    }

    const excerptWrap = $("viewer-agent-excerpt");
    if (run.assistantExcerpt) {
      $("viewer-excerpt-text").textContent = run.assistantExcerpt;
      excerptWrap.classList.remove("hidden");
    } else {
      excerptWrap.classList.add("hidden");
    }

    const outWrap = $("viewer-stdout-wrap");
    if (run.stdout) {
      $("viewer-stdout").textContent = run.stdout;
      outWrap.classList.remove("hidden");
    } else {
      outWrap.classList.add("hidden");
    }

    const errWrap = $("viewer-stderr-wrap");
    if (run.stderr) {
      $("viewer-stderr").textContent = run.stderr;
      errWrap.classList.remove("hidden");
    } else {
      errWrap.classList.add("hidden");
    }
  }

  async function refreshJobs() {
    const res = await plugin.call("cron.list", {});
    state.jobs = res.jobs || [];
    if (state.selectedJobId && !state.jobs.some((j) => j.id === state.selectedJobId)) {
      state.selectedJobId = null;
    }
    renderJobList();
    await renderDetail();
    if (state.selectedJobId) {
      await refreshRuns();
    } else {
      state.runs = [];
      renderRuns();
    }
  }

  async function refreshRuns() {
    if (!state.selectedJobId) return;
    const res = await plugin.call("cron.runs", { jobId: state.selectedJobId, limit: 30 });
    state.runs = res.runs || [];
    renderRuns();
    if (state.selectedRunId && state.runs.some((r) => r.runId === state.selectedRunId)) {
      await openRun(state.selectedJobId, state.selectedRunId);
    } else if (state.runs.length > 0) {
      await openRun(state.selectedJobId, state.runs[0].runId);
    } else {
      state.selectedRunId = null;
      state.selectedRun = null;
      renderRunViewer(null);
    }
    schedulePolling();
  }

  async function openRun(jobId, runId) {
    state.selectedRunId = runId;
    renderRuns();
    try {
      const res = await plugin.call("cron.readRun", { jobId, runId });
      state.selectedRun = res.run || null;
      renderRunViewer(state.selectedRun);
    } catch (err) {
      notify(err.message || String(err), "error");
    }
  }

  function selectJob(jobId, options = {}) {
    state.selectedJobId = jobId;
    state.selectedRunId = null;
    state.selectedRun = null;
    renderJobList();
    void renderDetail();
    void refreshRuns();
    plugin.host.setRoute({ path: jobId, replace: Boolean(options.replace) }).catch(() => {});
  }

  function schedulePolling() {
    if (state.pollTimer) {
      clearTimeout(state.pollTimer);
      state.pollTimer = null;
    }
    const hasRunning = state.runs.some((r) => r.status === "running");
    if (hasRunning) {
      state.pollTimer = setTimeout(() => {
        void refreshJobs();
      }, 2500);
    }
  }

  async function loadHostMeta() {
    try {
      state.hostMeta = await plugin.call("cron.hostMeta", {});
    } catch {
      // keep defaults
    }
    populateSelects();
  }

  function populateSelects() {
    const fillProjects = (el, includeEmpty) => {
      el.innerHTML = "";
      if (includeEmpty) {
        const opt = document.createElement("option");
        opt.value = "";
        opt.textContent = "Default";
        el.appendChild(opt);
      }
      for (const p of state.hostMeta.projects || []) {
        const opt = document.createElement("option");
        opt.value = p.id;
        opt.textContent = p.title || p.workspaceRoot || p.id;
        el.appendChild(opt);
      }
    };
    fillProjects($("f-script-project"), true);
    fillProjects($("f-agent-project"), true);

    const provSel = $("f-provider");
    provSel.innerHTML = "";
    const autoOpt = document.createElement("option");
    autoOpt.value = "";
    autoOpt.textContent = "Host default";
    provSel.appendChild(autoOpt);
    for (const p of state.hostMeta.providers || []) {
      const opt = document.createElement("option");
      opt.value = p.instanceId;
      opt.textContent = `${p.displayName || p.instanceId} (${p.driver})`;
      provSel.appendChild(opt);
    }
    populateModels();
  }

  function populateModels(selectedModel = "") {
    const provId = $("f-provider").value;
    const modelSel = $("f-model");
    modelSel.innerHTML = "";
    const autoOpt = document.createElement("option");
    autoOpt.value = "";
    autoOpt.textContent = "Default model";
    modelSel.appendChild(autoOpt);
    const prov = (state.hostMeta.providers || []).find((p) => p.instanceId === provId);
    const models = prov?.models || [];
    for (const m of models) {
      const opt = document.createElement("option");
      opt.value = m.slug;
      opt.textContent = m.name || m.slug;
      modelSel.appendChild(opt);
    }
    if (selectedModel) {
      if (![...modelSel.options].some((o) => o.value === selectedModel)) {
        const custom = document.createElement("option");
        custom.value = selectedModel;
        custom.textContent = selectedModel;
        modelSel.appendChild(custom);
      }
      modelSel.value = selectedModel;
    }
  }

  function setFormKind(kind) {
    state.formKind = kind === "agent" ? "agent" : "script";
    document.querySelectorAll("[data-form-kind]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.formKind === state.formKind);
    });
    $("form-script-section").classList.toggle("hidden", state.formKind !== "script");
    $("form-agent-section").classList.toggle("hidden", state.formKind !== "agent");
  }

  function openModal(job = null) {
    state.editingJobId = job ? job.id : null;
    $("modal-title").textContent = job ? "Edit Scheduled Job" : "New Scheduled Job";
    $("f-error").classList.add("hidden");
    $("f-name").value = job ? job.name : "";
    $("f-desc").value = job ? job.description || "" : "";
    $("f-schedule").value = job ? job.schedule : "0 9 * * *";
    $("f-timezone").value = job ? job.timezone || "" : "";
    $("f-concurrency").value = job ? job.concurrency || "skip" : "skip";
    $("f-enabled").checked = job ? Boolean(job.enabled) : true;
    setFormKind(job ? job.kind : "script");

    $("f-command").value = job?.script?.command || "";
    $("f-script-project").value = job?.script?.projectId || "";
    $("f-cwd").value = job?.script?.cwd || "";
    $("f-shell").value = job?.script?.shell || "";
    $("f-timeout").value = String(job?.script?.timeoutSec || 300);

    $("f-prompt").value = job?.agent?.prompt || "";
    $("f-agent-project").value = job?.agent?.projectId || "";
    $("f-runtime-mode").value = job?.agent?.runtimeMode || "full-access";
    $("f-provider").value = job?.agent?.providerInstanceId || "";
    populateModels(job?.agent?.model || "");
    $("f-thread-mode").value = job?.agent?.threadMode || "new";
    $("f-thread-id").value = job?.agent?.threadId || "";
    $("f-thread-id-wrap").classList.toggle("hidden", $("f-thread-mode").value !== "reuse");

    $("modal-backdrop").classList.remove("hidden");
    syncBackState();
    updateSchedulePreview();
  }

  function closeModal() {
    $("modal-backdrop").classList.add("hidden");
    syncBackState();
  }

  function updateSchedulePreview() {
    if (state.previewTimer) clearTimeout(state.previewTimer);
    state.previewTimer = setTimeout(async () => {
      const expr = $("f-schedule").value.trim();
      const tz = $("f-timezone").value.trim();
      const el = $("f-schedule-preview");
      if (!expr) {
        el.textContent = "";
        el.classList.remove("invalid");
        return;
      }
      try {
        const res = await plugin.call("cron.preview", { schedule: expr, timezone: tz, count: 5 });
        el.classList.remove("invalid");
        const times = (res.nextRuns || []).map((t) => fmtTime(t)).join(" · ");
        el.textContent = `${res.description} — Next: ${times}`;
      } catch (err) {
        el.classList.add("invalid");
        el.textContent = err.message || String(err);
      }
    }, 180);
  }

  async function saveModal() {
    const errEl = $("f-error");
    errEl.classList.add("hidden");
    const payload = {
      id: state.editingJobId || undefined,
      name: $("f-name").value.trim(),
      description: $("f-desc").value.trim(),
      kind: state.formKind,
      schedule: $("f-schedule").value.trim(),
      timezone: $("f-timezone").value.trim(),
      concurrency: $("f-concurrency").value,
      enabled: $("f-enabled").checked,
    };
    if (state.formKind === "script") {
      payload.script = {
        command: $("f-command").value,
        projectId: $("f-script-project").value,
        cwd: $("f-cwd").value.trim(),
        shell: $("f-shell").value.trim(),
        timeoutSec: Number.parseInt($("f-timeout").value, 10) || 300,
      };
    } else {
      payload.agent = {
        prompt: $("f-prompt").value,
        projectId: $("f-agent-project").value,
        runtimeMode: $("f-runtime-mode").value,
        providerInstanceId: $("f-provider").value,
        model: $("f-model").value,
        threadMode: $("f-thread-mode").value,
        threadId: $("f-thread-id").value.trim(),
      };
    }
    try {
      const res = await plugin.call("cron.upsert", { job: payload });
      closeModal();
      state.selectedJobId = res.job.id;
      notify(`Saved "${res.job.name}"`, "success");
      await refreshJobs();
    } catch (err) {
      errEl.textContent = err.message || String(err);
      errEl.classList.remove("hidden");
    }
  }

  async function handleRunNow() {
    const job = currentJob();
    if (!job) return;
    try {
      const res = await plugin.call("cron.runNow", { jobId: job.id });
      notify(`Started "${job.name}"`, "success");
      state.selectedRunId = res.run?.runId || null;
      await refreshJobs();
    } catch (err) {
      notify(err.message || String(err), "error");
    }
  }

  async function handleToggleEnabled() {
    const job = currentJob();
    if (!job) return;
    try {
      await plugin.call("cron.setEnabled", { jobId: job.id, enabled: !job.enabled });
      await refreshJobs();
    } catch (err) {
      notify(err.message || String(err), "error");
    }
  }

  async function handleDelete() {
    const job = currentJob();
    if (!job) return;
    if (!window.confirm(`Delete job "${job.name}" and its execution history?`)) return;
    try {
      await plugin.call("cron.delete", { jobId: job.id, deleteRuns: true });
      state.selectedJobId = null;
      notify(`Deleted "${job.name}"`, "info");
      await refreshJobs();
    } catch (err) {
      notify(err.message || String(err), "error");
    }
  }

  // Event bindings
  $("btn-new").addEventListener("click", () => openModal(null));
  $("btn-empty-new").addEventListener("click", () => openModal(null));
  $("btn-refresh").addEventListener("click", () => void refreshJobs());
  $("btn-refresh-runs").addEventListener("click", () => void refreshRuns());
  $("btn-run-now").addEventListener("click", () => void handleRunNow());
  $("btn-toggle-enabled").addEventListener("click", () => void handleToggleEnabled());
  $("btn-edit").addEventListener("click", () => {
    const job = currentJob();
    if (job) openModal(job);
  });
  $("btn-delete").addEventListener("click", () => void handleDelete());
  $("btn-toggle-sidebar").addEventListener("click", () => toggleSidebar());
  $("sidebar-backdrop").addEventListener("click", () => toggleSidebar(false));
  $("search-input").addEventListener("input", (e) => {
    state.searchQuery = e.target.value;
    renderJobList();
  });
  document.querySelectorAll("[data-kind]").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.filterKind = btn.dataset.kind;
      document.querySelectorAll("[data-kind]").forEach((b) => {
        b.classList.toggle("active", b.dataset.kind === state.filterKind);
      });
      renderJobList();
    });
  });
  document.querySelectorAll("[data-form-kind]").forEach((btn) => {
    btn.addEventListener("click", () => setFormKind(btn.dataset.formKind));
  });
  document.querySelectorAll("[data-preset]").forEach((btn) => {
    btn.addEventListener("click", () => {
      $("f-schedule").value = btn.dataset.preset;
      updateSchedulePreview();
    });
  });
  $("f-schedule").addEventListener("input", updateSchedulePreview);
  $("f-timezone").addEventListener("input", updateSchedulePreview);
  $("f-provider").addEventListener("change", () => populateModels(""));
  $("f-thread-mode").addEventListener("change", () => {
    $("f-thread-id-wrap").classList.toggle("hidden", $("f-thread-mode").value !== "reuse");
  });
  $("btn-modal-cancel").addEventListener("click", closeModal);
  $("btn-modal-save").addEventListener("click", () => void saveModal());
  $("btn-open-thread").addEventListener("click", () => {
    if (state.selectedRun?.threadId) {
      plugin.host.openThread({ threadId: state.selectedRun.threadId }).catch(() => {});
    }
  });
  $("btn-cancel-run").addEventListener("click", async () => {
    if (!state.selectedRun?.runId) return;
    try {
      await plugin.call("cron.cancelRun", { runId: state.selectedRun.runId });
      notify("Cancellation requested", "info");
      await refreshRuns();
    } catch (err) {
      notify(err.message || String(err), "error");
    }
  });
  $("btn-copy-log").addEventListener("click", async () => {
    const text = [
      state.selectedRun?.assistantExcerpt,
      state.selectedRun?.stdout,
      state.selectedRun?.stderr,
      state.selectedRun?.error,
    ]
      .filter(Boolean)
      .join("\n\n");
    try {
      await navigator.clipboard.writeText(text);
      notify("Copied to clipboard", "success");
    } catch {
      notify("Copy failed", "error");
    }
  });

  plugin.onHeaderAction((action) => {
    const actionId = typeof action === "string" ? action : action?.id;
    if (actionId === "jobs") toggleSidebar();
    else if (actionId === "refresh") void refreshJobs();
    else if (actionId === "new") openModal(null);
    else if (actionId === "run") void handleRunNow();
    else if (actionId === "edit") {
      const job = currentJob();
      if (job) openModal(job);
    } else if (actionId === "toggle") void handleToggleEnabled();
    else if (actionId === "delete") void handleDelete();
  });

  if (typeof plugin.onBack === "function") {
    plugin.onBack(() => {
      if (!$("modal-backdrop").classList.contains("hidden")) {
        closeModal();
      } else if ($("sidebar").classList.contains("open")) {
        toggleSidebar(false);
      }
    });
  }

  plugin.onRouteChange((route) => {
    const target = (route?.path || "").trim();
    if (!target) {
      state.selectedJobId = null;
      state.selectedRunId = null;
      state.selectedRun = null;
      state.runs = [];
      toggleSidebar(false);
      renderJobList();
      void renderDetail();
      renderRuns();
      syncNativeHeader();
      return;
    }
    if (target !== state.selectedJobId && state.jobs.some((j) => j.id === target)) {
      state.selectedJobId = target;
      state.selectedRunId = null;
      state.selectedRun = null;
      renderJobList();
      void renderDetail();
      void refreshRuns();
    }
  });

  (async function init() {
    await loadHostMeta();
    const ctx = await plugin.getContext().catch(() => null);
    if (ctx?.route?.path) {
      state.selectedJobId = ctx.route.path;
    }
    await refreshJobs();
  })();
})();
