(function () {
  const PROVIDER_COLORS = {
    claude: "#d97706",
    codex: "#2563eb",
    antigravity: "#7c3aed",
    pi: "#059669",
    grok: "#0ea5e9",
    cursor: "#db2777",
    opencode: "#14b8a6",
    muse: "#ea580c",
  };
  const FALLBACK_COLORS = ["#64748b", "#0d9488", "#9333ea", "#ca8a04", "#e11d48"];

  function colorForProvider(name) {
    const key = String(name || "").toLowerCase();
    if (PROVIDER_COLORS[key]) return PROVIDER_COLORS[key];
    let hash = 0;
    for (let i = 0; i < key.length; i++) hash = (hash * 31 + key.charCodeAt(i)) | 0;
    return FALLBACK_COLORS[Math.abs(hash) % FALLBACK_COLORS.length];
  }

  function esc(str) {
    return String(str ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
  }

  function fmtUsd(val) {
    const n = Number(val) || 0;
    if (n === 0) return "$0.00";
    if (n < 0.01) return "$" + n.toFixed(4);
    if (n < 10) return "$" + n.toFixed(2);
    return "$" + n.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 });
  }

  function fmtTokens(val) {
    const n = Number(val) || 0;
    if (n >= 1_000_000_000) return (n / 1_000_000_000).toFixed(2) + "B";
    if (n >= 1_000_000) return (n / 1_000_000).toFixed(2) + "M";
    if (n >= 1_000) return (n / 1_000).toFixed(1) + "K";
    return String(Math.round(n));
  }

  function fmtResetIn(iso) {
    if (!iso) return "";
    const ms = new Date(iso).getTime() - Date.now();
    if (!Number.isFinite(ms) || ms <= 0) return "resetting";
    const mins = Math.ceil(ms / 60000);
    if (mins < 60) return `resets in ${mins}m`;
    const hours = Math.floor(mins / 60);
    if (hours < 48) return `resets in ${hours}h ${mins % 60}m`;
    const days = Math.floor(hours / 24);
    return `resets in ${days}d ${hours % 24}h`;
  }

  const state = {
    period: "7d",
    metric: "cost",
    provider: "",
    overview: null,
    limits: null,
    loading: false,
    modalHasOverride: false,
  };

  const els = {
    banner: document.getElementById("banner"),
    windowLabel: document.getElementById("window-label"),
    kpiCost: document.getElementById("kpi-cost"),
    kpiCostSub: document.getElementById("kpi-cost-sub"),
    kpiTokens: document.getElementById("kpi-tokens"),
    kpiTokensSub: document.getElementById("kpi-tokens-sub"),
    kpiSavings: document.getElementById("kpi-savings"),
    kpiSavingsSub: document.getElementById("kpi-savings-sub"),
    kpiCoverage: document.getElementById("kpi-coverage"),
    kpiCoverageSub: document.getElementById("kpi-coverage-sub"),
    limitsGrid: document.getElementById("limits-grid"),
    chartTitle: document.getElementById("chart-title"),
    chartLegend: document.getElementById("chart-legend"),
    chartContainer: document.getElementById("chart-container"),
    tooltip: document.getElementById("chart-tooltip"),
    providerChips: document.getElementById("provider-chips"),
    modelsTbody: document.getElementById("models-tbody"),
    pricingStatus: document.getElementById("pricing-status"),
    scanStatus: document.getElementById("scan-status"),
    btnRefresh: document.getElementById("btn-refresh"),
    btnRefreshRates: document.getElementById("btn-refresh-rates"),
    btnRefreshLimits: document.getElementById("btn-refresh-limits"),
    priceModal: document.getElementById("price-modal"),
    priceForm: document.getElementById("price-form"),
    priceModelKey: document.getElementById("price-model-key"),
    priceIn: document.getElementById("price-in"),
    priceOut: document.getElementById("price-out"),
    priceRead: document.getElementById("price-read"),
    priceWrite: document.getElementById("price-write"),
    btnDeletePrice: document.getElementById("btn-delete-price"),
  };

  function showError(msg) {
    if (!msg) {
      els.banner.classList.add("hidden");
      els.banner.textContent = "";
      return;
    }
    els.banner.textContent = msg;
    els.banner.classList.remove("hidden");
  }

  function syncButtons() {
    document.querySelectorAll("[data-period]").forEach((btn) => {
      btn.classList.toggle("is-active", btn.dataset.period === state.period);
    });
    document.querySelectorAll("[data-metric]").forEach((btn) => {
      btn.classList.toggle("is-active", btn.dataset.metric === state.metric);
    });
  }

  function pushRoute() {
    if (window.t3Plugin?.host?.setRoute) {
      const params = { period: state.period, metric: state.metric };
      if (state.provider) params.provider = state.provider;
      window.t3Plugin.host.setRoute({ path: "", params }).catch(() => {});
    }
  }

  function renderKPIs(data) {
    const t = data.totals;
    els.windowLabel.textContent = `${data.window.sinceDay} → ${data.window.untilDay}`;
    els.kpiCost.textContent = fmtUsd(t.costUsd);
    els.kpiCostSub.textContent =
      t.unpricedTokens > 0
        ? `${fmtTokens(t.unpricedTokens)} unpriced tokens`
        : `${t.records} records`;
    els.kpiTokens.textContent = fmtTokens(t.totalTokens);
    els.kpiTokensSub.textContent = `in ${fmtTokens(t.uncachedInputTokens)} · cache ${fmtTokens(t.cachedInputTokens)} · out ${fmtTokens(t.outputTokens)}`;
    els.kpiSavings.textContent = fmtUsd(t.cacheSavingsUsd);
    const cacheShare = t.totalTokens > 0 ? Math.round((t.cachedInputTokens / t.totalTokens) * 100) : 0;
    els.kpiSavingsSub.textContent = `${cacheShare}% cached input`;
    els.kpiCoverage.textContent = `${data.providers.length} / ${data.models.length}`;
    els.kpiCoverageSub.textContent = `providers / models · ${t.sessions} sessions`;

    const pricing = data.pricing || {};
    els.pricingStatus.textContent = `Rates: ${pricing.status || "unavailable"} (${pricing.knownModels || 0} models)`;
    els.scanStatus.textContent = `Scan: ${data.scanDurationMs || 0}ms · TZ: ${data.window.timeZone}`;
  }

  function renderLimits(limits) {
    const list = limits?.providers || [];
    if (!list.length) {
      els.limitsGrid.innerHTML = `<div class="empty-inline">No enabled providers reporting quotas.</div>`;
      return;
    }
    els.limitsGrid.innerHTML = list
      .map((p) => {
        const ul = p.usageLimits || {};
        const windows = Array.isArray(ul.windows) ? ul.windows : [];
        let body = "";
        if (windows.length > 0) {
          body = windows
            .map((w) => {
              const pct = Math.max(0, Math.min(100, Math.round(Number(w.usedPercent) || 0)));
              const cls = pct >= 90 ? "is-high" : pct >= 70 ? "is-warn" : "";
              const reset = fmtResetIn(w.resetsAt);
              return `<div class="window-row">
                <div class="window-meta">
                  <span>${esc(w.label || w.kind)}</span>
                  <strong>${pct}% used</strong>
                </div>
                <div class="bar-track"><div class="bar-fill ${cls}" style="width:${pct}%"></div></div>
                ${reset ? `<div class="window-meta"><span>${esc(reset)}</span></div>` : ""}
              </div>`;
            })
            .join("");
        } else if (ul.unavailable?.message) {
          body = `<div class="meta-text">${esc(ul.unavailable.message)}</div>`;
        } else {
          body = `<div class="meta-text">No active quota windows.</div>`;
        }
        const credits = ul.resetCredits?.availableCount
          ? `<span class="pill pill-accent">${ul.resetCredits.availableCount} resets</span>`
          : "";
        return `<div class="limit-card">
          <div class="limit-card-head">
            <span class="limit-name">${esc(p.displayName || p.instanceId)}</span>
            <span class="pill">${esc(p.driver)}</span>
          </div>
          ${credits ? `<div>${credits}</div>` : ""}
          ${body}
        </div>`;
      })
      .join("");
  }

  function renderChart(data) {
    const isCost = state.metric === "cost";
    const isHourly = data.window.resolution === "hour";
    els.chartTitle.textContent = `${isHourly ? "Hourly" : "Daily"} ${isCost ? "Cost" : "Tokens"}`;

    const providers = data.providers.map((p) => p.provider);
    els.chartLegend.innerHTML = providers
      .map(
        (p) =>
          `<span class="legend-item"><span class="legend-dot" style="background:${colorForProvider(p)}"></span>${esc(p)}</span>`,
      )
      .join("");

    const series = data.series || [];
    if (!series.length) {
      els.chartContainer.innerHTML = `<div class="empty-inline">No usage recorded in this window.</div>`;
      return;
    }

    const width = Math.max(480, els.chartContainer.clientWidth || 720);
    const height = 190;
    const padL = 52;
    const padR = 12;
    const padT = 12;
    const padB = 26;
    const innerW = width - padL - padR;
    const innerH = height - padT - padB;
    const maxVal = Math.max(
      1e-9,
      ...series.map((s) => (isCost ? s.costUsd : s.totalTokens)),
    );
    const step = innerW / series.length;
    const barW = Math.max(4, Math.min(34, step * 0.72));

    let grid = "";
    for (let i = 0; i <= 3; i++) {
      const ratio = i / 3;
      const y = padT + innerH - innerH * ratio;
      const val = maxVal * ratio;
      grid += `<line x1="${padL}" y1="${y.toFixed(1)}" x2="${width - padR}" y2="${y.toFixed(1)}" stroke="var(--t3-border)" stroke-width="1" />`;
      grid += `<text x="${padL - 6}" y="${(y + 3).toFixed(1)}" text-anchor="end" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${esc(isCost ? fmtUsd(val) : fmtTokens(val))}</text>`;
    }

    const labelStep = Math.max(1, Math.ceil(series.length / 10));
    let bars = "";
    series.forEach((entry, idx) => {
      const x = padL + idx * step + (step - barW) / 2;
      let yCursor = padT + innerH;
      const segments = [];
      for (const p of providers) {
        const seg = entry.byProvider[p];
        if (!seg) continue;
        const v = isCost ? seg.costUsd : seg.totalTokens;
        if (v <= 0) continue;
        const h = (v / maxVal) * innerH;
        yCursor -= h;
        segments.push(
          `<rect x="${x.toFixed(1)}" y="${yCursor.toFixed(1)}" width="${barW.toFixed(1)}" height="${Math.max(1, h).toFixed(1)}" fill="${colorForProvider(p)}" rx="1.5" />`,
        );
      }
      const totalStr = isCost ? fmtUsd(entry.costUsd) : fmtTokens(entry.totalTokens);
      bars += `<g class="bar-group" data-label="${esc(entry.label)}" data-total="${esc(totalStr)}" data-idx="${idx}">
        <rect x="${(padL + idx * step).toFixed(1)}" y="${padT}" width="${step.toFixed(1)}" height="${innerH}" fill="transparent" />
        ${segments.join("")}
      </g>`;
      if (idx % labelStep === 0 || idx === series.length - 1) {
        bars += `<text x="${(x + barW / 2).toFixed(1)}" y="${height - 8}" text-anchor="middle" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${esc(entry.label)}</text>`;
      }
    });

    els.chartContainer.innerHTML = `<svg class="chart-svg" viewBox="0 0 ${width} ${height}" preserveAspectRatio="none">${grid}${bars}</svg>`;
    els.chartContainer.querySelectorAll(".bar-group").forEach((g) => {
      g.addEventListener("mouseenter", () => {
        const idx = Number(g.dataset.idx);
        const item = series[idx];
        const lines = [`<strong>${esc(item.label)}</strong> · ${esc(g.dataset.total)}`];
        for (const p of providers) {
          const seg = item.byProvider[p];
          if (!seg) continue;
          const v = isCost ? fmtUsd(seg.costUsd) : fmtTokens(seg.totalTokens);
          lines.push(`${esc(p)}: ${esc(v)}`);
        }
        els.tooltip.innerHTML = lines.join("<br/>");
        els.tooltip.classList.remove("hidden");
      });
      g.addEventListener("mousemove", (ev) => {
        const rect = els.chartContainer.parentElement.getBoundingClientRect();
        const left = Math.min(rect.width - 140, Math.max(8, ev.clientX - rect.left + 12));
        const top = Math.max(8, ev.clientY - rect.top - 10);
        els.tooltip.style.left = `${left}px`;
        els.tooltip.style.top = `${top}px`;
      });
      g.addEventListener("mouseleave", () => {
        els.tooltip.classList.add("hidden");
      });
    });
  }

  function renderChips(data) {
    const all = ["", ...(data.availableProviders || [])];
    els.providerChips.innerHTML = all
      .map((p) => {
        const label = p || "All";
        const active = p === state.provider ? "is-active" : "";
        return `<button type="button" class="chip ${active}" data-provider="${esc(p)}">${esc(label)}</button>`;
      })
      .join("");
    els.providerChips.querySelectorAll(".chip").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.provider = btn.dataset.provider || "";
        pushRoute();
        void loadOverview();
      });
    });
  }

  function renderModels(data) {
    const models = data.models || [];
    if (!models.length) {
      els.modelsTbody.innerHTML = `<tr><td colspan="8" class="empty-cell">No model usage in this window.</td></tr>`;
      return;
    }
    els.modelsTbody.innerHTML = models
      .map((m) => {
        const key = `${m.provider}/${m.model}`;
        const pillCls =
          m.costSource === "override"
            ? "pill-accent"
            : m.costSource === "unpriced"
              ? "pill-warn"
              : "";
        return `<tr>
          <td><span class="legend-dot" style="background:${colorForProvider(m.provider)};margin-right:6px"></span>${esc(m.provider)}</td>
          <td class="mono">${esc(m.model)}</td>
          <td class="num">${fmtTokens(m.totalTokens)}</td>
          <td class="num">${fmtTokens(m.cachedInputTokens)}</td>
          <td class="num">${fmtTokens(m.outputTokens)}</td>
          <td class="num">${fmtUsd(m.costUsd)}</td>
          <td><span class="pill ${pillCls}">${esc(m.costSource)}</span></td>
          <td class="num"><button type="button" class="btn btn-sm" data-price-key="${esc(key)}" data-price-model="${esc(m.model)}">${m.hasOverride ? "Edit" : "Set price"}</button></td>
        </tr>`;
      })
      .join("");

    els.modelsTbody.querySelectorAll("[data-price-key]").forEach((btn) => {
      btn.addEventListener("click", () => openPriceModal(btn.dataset.priceKey, btn.dataset.priceModel));
    });
  }

  function openPriceModal(qualifiedKey, bareModel) {
    const overrides = state.overview?.overrides || {};
    const existing = overrides[qualifiedKey] || overrides[bareModel] || null;
    const keyToEdit = overrides[bareModel] && !overrides[qualifiedKey] ? bareModel : qualifiedKey;
    els.priceModelKey.value = keyToEdit;
    els.priceIn.value = existing ? String(existing.inputPer1M ?? "") : "";
    els.priceOut.value = existing ? String(existing.outputPer1M ?? "") : "";
    els.priceRead.value = existing && existing.cacheReadPer1M !== undefined ? String(existing.cacheReadPer1M) : "";
    els.priceWrite.value = existing && existing.cacheWritePer1M !== undefined ? String(existing.cacheWritePer1M) : "";
    state.modalHasOverride = Boolean(existing);
    els.btnDeletePrice.classList.toggle("hidden", !existing);
    els.priceModal.classList.remove("hidden");
  }

  function closePriceModal() {
    els.priceModal.classList.add("hidden");
  }

  async function loadOverview() {
    if (!window.t3Plugin) return;
    state.loading = true;
    els.btnRefresh.disabled = true;
    try {
      const data = await window.t3Plugin.call("usage.overview", {
        period: state.period,
        provider: state.provider,
      });
      state.overview = data;
      showError("");
      renderKPIs(data);
      renderChart(data);
      renderChips(data);
      renderModels(data);
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    } finally {
      state.loading = false;
      els.btnRefresh.disabled = false;
    }
  }

  async function loadLimits(refresh) {
    if (!window.t3Plugin) return;
    els.btnRefreshLimits.disabled = true;
    try {
      const data = await window.t3Plugin.call("usage.limits", { refresh: Boolean(refresh) });
      state.limits = data;
      renderLimits(data);
    } catch (err) {
      els.limitsGrid.innerHTML = `<div class="empty-inline">${esc(err instanceof Error ? err.message : String(err))}</div>`;
    } finally {
      els.btnRefreshLimits.disabled = false;
    }
  }

  document.querySelectorAll("[data-period]").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.period = btn.dataset.period;
      syncButtons();
      pushRoute();
      void loadOverview();
    });
  });

  document.querySelectorAll("[data-metric]").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.metric = btn.dataset.metric;
      syncButtons();
      pushRoute();
      if (state.overview) renderChart(state.overview);
    });
  });

  els.btnRefresh.addEventListener("click", () => {
    void loadOverview();
    void loadLimits(false);
  });

  els.btnRefreshLimits.addEventListener("click", () => {
    void loadLimits(true);
  });

  els.btnRefreshRates.addEventListener("click", async () => {
    if (!window.t3Plugin) return;
    els.btnRefreshRates.disabled = true;
    try {
      await window.t3Plugin.call("usage.refreshRates", {});
      await loadOverview();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    } finally {
      els.btnRefreshRates.disabled = false;
    }
  });

  document.querySelectorAll("[data-close-modal]").forEach((el) => {
    el.addEventListener("click", closePriceModal);
  });

  els.priceForm.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (!window.t3Plugin) return;
    try {
      await window.t3Plugin.call("usage.setOverride", {
        modelKey: els.priceModelKey.value.trim(),
        inputPer1M: Number(els.priceIn.value),
        outputPer1M: Number(els.priceOut.value),
        cacheReadPer1M: els.priceRead.value === "" ? null : Number(els.priceRead.value),
        cacheWritePer1M: els.priceWrite.value === "" ? null : Number(els.priceWrite.value),
      });
      closePriceModal();
      await loadOverview();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  els.btnDeletePrice.addEventListener("click", async () => {
    if (!window.t3Plugin) return;
    try {
      await window.t3Plugin.call("usage.deleteOverride", {
        modelKey: els.priceModelKey.value.trim(),
      });
      closePriceModal();
      await loadOverview();
    } catch (err) {
      showError(err instanceof Error ? err.message : String(err));
    }
  });

  let resizeTimer = null;
  window.addEventListener("resize", () => {
    if (resizeTimer) clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => {
      if (state.overview) renderChart(state.overview);
    }, 120);
  });

  let booted = false;
  function applyRoute(route) {
    const p = route?.params || {};
    if (p.period && ["24h", "7d", "30d", "90d"].includes(p.period)) state.period = p.period;
    if (p.metric && ["cost", "tokens"].includes(p.metric)) state.metric = p.metric;
    if (typeof p.provider === "string") state.provider = p.provider;
    syncButtons();
  }

  function boot() {
    if (booted) return;
    booted = true;
    if (window.t3Plugin?.onContextChange) {
      window.t3Plugin.onContextChange((ctx) => {
        if (ctx?.isMobileNativeHeader) {
          document.body.classList.add("has-native-header");
        }
        if (ctx?.route) applyRoute(ctx.route);
      });
    }
    if (window.t3Plugin?.onRouteChange) {
      window.t3Plugin.onRouteChange((route) => {
        applyRoute(route);
        if (state.overview) renderChart(state.overview);
      });
    }
    void loadOverview();
    void loadLimits(false);
  }

  if (window.t3Plugin) {
    boot();
  } else {
    window.addEventListener("DOMContentLoaded", boot);
  }
})();
