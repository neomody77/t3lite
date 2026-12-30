(function () {
  const SERIES_COLORS = ["#2563eb", "#16a34a", "#d97706", "#7c3aed", "#dc2626", "#0d9488"];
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

  const assetCache = new Map();
  const assetMetaCache = new Map();
  const assetFullCache = new Map();
  const MAX_UPLOAD_BYTES = 10 * 1024 * 1024;
  const MAX_TEXT_PREVIEW_BYTES = 512 * 1024;
  const RASTER_IMAGE_MIMES = new Set(["image/png", "image/jpeg", "image/webp", "image/gif"]);
  let activePreviewAsset = null;
  let slashState = { open: false, range: null, items: [], selectedIndex: 0, editor: null };
  let usageState = {
    period: "7d",
    metric: "cost",
    provider: "",
    overview: null,
    limits: null,
    loading: false,
    error: "",
  };
  let tooltipEl = null;

  function esc(val) {
    return String(val ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
  }

  function colorForProvider(name) {
    const key = String(name || "").toLowerCase();
    if (PROVIDER_COLORS[key]) return PROVIDER_COLORS[key];
    let hash = 0;
    for (let i = 0; i < key.length; i += 1) hash = (hash * 31 + key.charCodeAt(i)) | 0;
    return FALLBACK_COLORS[Math.abs(hash) % FALLBACK_COLORS.length];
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

  function fmtShortTime(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "";
    return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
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

  function ensureTooltip() {
    if (tooltipEl) return tooltipEl;
    tooltipEl = document.createElement("div");
    tooltipEl.className = "ws-chart-tooltip hidden";
    document.body.appendChild(tooltipEl);
    return tooltipEl;
  }

  function wireTooltips(root) {
    root.querySelectorAll("[data-tip]").forEach((el) => {
      el.addEventListener("pointerenter", (ev) => {
        const tip = ensureTooltip();
        tip.textContent = el.getAttribute("data-tip") || "";
        tip.classList.remove("hidden");
        tip.style.left = `${Math.min(window.innerWidth - 260, ev.clientX + 12)}px`;
        tip.style.top = `${Math.max(8, ev.clientY - 30)}px`;
      });
      el.addEventListener("pointermove", (ev) => {
        const tip = ensureTooltip();
        tip.style.left = `${Math.min(window.innerWidth - 260, ev.clientX + 12)}px`;
        tip.style.top = `${Math.max(8, ev.clientY - 30)}px`;
      });
      el.addEventListener("pointerleave", () => {
        if (tooltipEl) tooltipEl.classList.add("hidden");
      });
    });
  }

  function getApi() {
    return window.t3Plugin;
  }

  function notify(msg, tone = "info") {
    getApi()?.host?.notify?.({ message: msg, tone }).catch(() => {});
  }

  function normalizeAssetId(rawSrc) {
    return String(rawSrc || "").replace(/^t3-asset:\/\//, "").trim();
  }

  function isRasterImageMime(mime) {
    return RASTER_IMAGE_MIMES.has(String(mime || "").split(";", 1)[0].trim().toLowerCase());
  }

  function formatBytes(bytes) {
    const n = Number(bytes) || 0;
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
    return `${(n / (1024 * 1024)).toFixed(2)} MB`;
  }

  function fileExt(filename) {
    const s = String(filename || "").toLowerCase();
    const dot = s.lastIndexOf(".");
    return dot >= 0 ? s.slice(dot) : "";
  }

  function isTextPreviewable(mimeType, filename) {
    const mime = String(mimeType || "").split(";", 1)[0].trim().toLowerCase();
    if (mime.startsWith("text/")) return true;
    if (
      [
        "application/json",
        "application/xml",
        "application/yaml",
        "application/toml",
        "application/javascript",
        "application/x-sh",
        "image/svg+xml",
      ].includes(mime)
    ) {
      return true;
    }
    const ext = fileExt(filename);
    return [
      ".txt",
      ".md",
      ".markdown",
      ".csv",
      ".tsv",
      ".json",
      ".yaml",
      ".yml",
      ".xml",
      ".html",
      ".htm",
      ".svg",
      ".js",
      ".mjs",
      ".cjs",
      ".ts",
      ".tsx",
      ".jsx",
      ".py",
      ".go",
      ".rs",
      ".java",
      ".c",
      ".cpp",
      ".h",
      ".sh",
      ".sql",
      ".log",
      ".toml",
      ".ini",
      ".conf",
    ].includes(ext);
  }

  function fileBadgeFor(mimeType, filename) {
    const mime = String(mimeType || "").split(";", 1)[0].trim().toLowerCase();
    const ext = fileExt(filename);
    if (mime === "application/pdf" || ext === ".pdf") return { label: "PDF", cls: "is-pdf" };
    if (
      [".zip", ".tar", ".gz", ".tgz", ".7z", ".rar"].includes(ext) ||
      /zip|tar|gzip|compressed|rar/.test(mime)
    ) {
      return { label: "ZIP", cls: "is-archive" };
    }
    if (ext === ".csv" || ext === ".tsv" || mime === "text/csv") return { label: "CSV", cls: "is-doc" };
    if ([".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx"].includes(ext)) {
      return { label: ext.slice(1).toUpperCase().slice(0, 4), cls: "is-doc" };
    }
    if (mime.startsWith("audio/") || [".mp3", ".wav", ".m4a", ".ogg"].includes(ext)) {
      return { label: "AUD", cls: "is-media" };
    }
    if (mime.startsWith("video/") || [".mp4", ".mov", ".webm"].includes(ext)) {
      return { label: "VID", cls: "is-media" };
    }
    if (isRasterImageMime(mime)) return { label: "IMG", cls: "is-media" };
    if (isTextPreviewable(mime, filename)) {
      if (ext === ".txt" || ext === ".log") return { label: "TXT", cls: "is-code" };
      if (ext === ".md" || ext === ".markdown") return { label: "MD", cls: "is-code" };
      if (ext === ".json") return { label: "JSON", cls: "is-code" };
      return { label: ext ? ext.slice(1).toUpperCase().slice(0, 4) : "TXT", cls: "is-code" };
    }
    return { label: ext ? ext.slice(1).toUpperCase().slice(0, 4) : "FILE", cls: "" };
  }

  function decodeBase64ToBytes(base64) {
    const clean = String(base64 || "").replace(/\s+/g, "");
    const binary = atob(clean);
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i += 1) {
      bytes[i] = binary.charCodeAt(i);
    }
    return bytes;
  }

  function decodeBase64Utf8(base64) {
    return new TextDecoder("utf-8", { fatal: false }).decode(decodeBase64ToBytes(base64));
  }

  async function resolveAssetMeta(rawSrc) {
    const id = normalizeAssetId(rawSrc);
    if (!id) return null;
    if (assetMetaCache.has(id)) return assetMetaCache.get(id);
    const api = getApi();
    if (!api) return null;
    const res = await api.call("workspace.assetMeta", { id });
    const meta = res?.asset || null;
    if (meta) assetMetaCache.set(id, meta);
    return meta;
  }

  async function readAssetFull(rawSrc) {
    const id = normalizeAssetId(rawSrc);
    if (!id) return null;
    if (assetFullCache.has(id)) return assetFullCache.get(id);
    const api = getApi();
    if (!api) return null;
    const res = await api.call("workspace.assetRead", { id });
    const asset = res?.asset || null;
    if (asset) {
      assetFullCache.set(id, asset);
      assetMetaCache.set(id, {
        id: asset.id,
        url: asset.url || `t3-asset://${asset.id}`,
        mimeType: asset.mimeType,
        filename: asset.filename,
        sizeBytes: asset.sizeBytes,
        kind: asset.kind,
        createdAt: asset.createdAt,
      });
      if (asset.dataUrl) assetCache.set(id, asset.dataUrl);
    }
    return asset;
  }

  async function resolveAssetUrl(rawSrc) {
    const id = normalizeAssetId(rawSrc);
    if (!id) return "";
    if (assetCache.has(id)) return assetCache.get(id);
    const asset = await readAssetFull(id);
    return asset?.dataUrl || "";
  }

  async function uploadAttachmentFile(file) {
    const api = getApi();
    if (!api || !file) return null;
    if (file.size <= 0) {
      throw new Error("File is empty");
    }
    if (file.size > MAX_UPLOAD_BYTES) {
      throw new Error(`File exceeds 10 MB limit (${formatBytes(file.size)})`);
    }
    const base64 = await new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => {
        const str = String(reader.result || "");
        const comma = str.indexOf(",");
        resolve(comma >= 0 ? str.slice(comma + 1) : str);
      };
      reader.onerror = () => reject(reader.error || new Error("Failed to read file"));
      reader.readAsDataURL(file);
    });
    const res = await api.call("workspace.assetUpload", {
      base64,
      mimeType: file.type || "application/octet-stream",
      filename: file.name || "attachment",
    });
    const asset = res?.asset;
    if (!asset?.url) return null;
    assetMetaCache.set(asset.id, asset);
    if (asset.kind === "image" || isRasterImageMime(asset.mimeType)) {
      assetCache.set(asset.id, `data:${asset.mimeType};base64,${base64}`);
    }
    notify(`Saved ${asset.filename || file.name || "file"} to Workspace`, "success");
    return asset;
  }

  function uploadImageFile(file) {
    return uploadAttachmentFile(file);
  }

  async function triggerBrowserDownload(filename, mimeType, base64) {
    const bytes = decodeBase64ToBytes(base64);
    const url = URL.createObjectURL(new Blob([bytes], { type: mimeType || "application/octet-stream" }));
    try {
      const a = document.createElement("a");
      a.href = url;
      a.download = filename || "attachment";
      document.body.appendChild(a);
      a.click();
      a.remove();
    } finally {
      setTimeout(() => URL.revokeObjectURL(url), 30_000);
    }
  }

  async function downloadAttachment(rawSrc, fallbackName = "") {
    const asset = await readAssetFull(rawSrc);
    if (!asset?.base64) throw new Error("Attachment not found");
    const filename = asset.filename || fallbackName || asset.id;
    const mimeType = asset.mimeType || "application/octet-stream";
    const api = getApi();
    if (api?.host && typeof api.host.saveFile === "function") {
      try {
        await api.host.saveFile({ filename, mimeType, base64: asset.base64 });
        return;
      } catch (err) {
        const msg = err?.message || String(err || "");
        if (!/Unsupported host action/i.test(msg)) {
          throw err;
        }
      }
    }
    await triggerBrowserDownload(filename, mimeType, asset.base64);
  }

  function closeFilePreview() {
    const box = document.getElementById("file-preview-backdrop");
    if (box) box.classList.add("hidden");
    activePreviewAsset = null;
    window.t3WorkspaceSyncBack?.();
  }

  function openFilePreview({ id, filename, mimeType, sizeBytes, text }) {
    const box = document.getElementById("file-preview-backdrop");
    const title = document.getElementById("file-preview-title");
    const meta = document.getElementById("file-preview-meta");
    const pre = document.getElementById("file-preview-pre");
    if (!box || !title || !meta || !pre) return;
    activePreviewAsset = { id, filename, mimeType, sizeBytes, text };
    title.textContent = filename || id;
    meta.textContent = `${mimeType || "text/plain"} · ${formatBytes(sizeBytes)}`;
    pre.textContent = text;
    box.classList.remove("hidden");
    window.t3WorkspaceSyncBack?.();
  }

  async function openAttachment(rawSrc, fallbackName = "") {
    try {
      const meta = await resolveAssetMeta(rawSrc);
      if (!meta) {
        notify("Attachment not found", "error");
        return;
      }
      if (meta.kind === "image" || isRasterImageMime(meta.mimeType)) {
        const url = await resolveAssetUrl(rawSrc);
        if (url) openLightbox({ src: url, alt: meta.filename || fallbackName });
        return;
      }
      if (isTextPreviewable(meta.mimeType, meta.filename) && meta.sizeBytes <= MAX_TEXT_PREVIEW_BYTES) {
        const full = await readAssetFull(rawSrc);
        if (full?.base64) {
          openFilePreview({
            id: full.id,
            filename: full.filename || fallbackName || full.id,
            mimeType: full.mimeType,
            sizeBytes: full.sizeBytes,
            text: decodeBase64Utf8(full.base64),
          });
          return;
        }
      }
      await downloadAttachment(rawSrc, fallbackName || meta.filename);
    } catch (err) {
      notify(err?.message || String(err), "error");
    }
  }

  function mountAttachmentBlock(dom, attrs, ctrl) {
    const src = String(attrs?.src || "");
    const fallbackLabel = String(attrs?.label || "") || normalizeAssetId(src) || "attachment";
    let disposed = false;

    const renderCard = (meta, errText = "") => {
      if (disposed) return;
      const filename = meta?.filename || fallbackLabel;
      const mimeType = meta?.mimeType || "";
      const badge = fileBadgeFor(mimeType, filename);
      const previewable = Boolean(
        meta &&
          (meta.kind === "image" ||
            isRasterImageMime(mimeType) ||
            (isTextPreviewable(mimeType, filename) && meta.sizeBytes <= MAX_TEXT_PREVIEW_BYTES)),
      );
      const metaText = errText
        ? errText
        : meta
          ? `${formatBytes(meta.sizeBytes)} · ${mimeType}`
          : "Loading metadata…";

      dom.innerHTML = `<div class="ws-attachment-card" data-attachment-interactive="1">
        <span class="ws-attachment-badge ${badge.cls}">${esc(badge.label)}</span>
        <div class="ws-attachment-info">
          <div class="ws-attachment-name" title="${esc(filename)}">${esc(filename)}</div>
          <div class="ws-attachment-meta">${esc(metaText)}</div>
        </div>
        <div class="ws-attachment-actions">
          ${previewable ? `<button type="button" class="ws-mini-btn" data-att-preview="1">Preview</button>` : ""}
          <button type="button" class="ws-mini-btn" data-att-download="1">Download</button>
          ${typeof ctrl?.deleteBlock === "function" ? `<button type="button" class="ws-mini-btn is-danger" data-att-delete="1" title="Remove attachment">×</button>` : ""}
        </div>
      </div>`;

      dom.querySelector("[data-att-preview]")?.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        void openAttachment(src, filename);
      });
      dom.querySelector("[data-att-download]")?.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        void downloadAttachment(src, filename).catch((err) => notify(err?.message || String(err), "error"));
      });
      dom.querySelector("[data-att-delete]")?.addEventListener("click", (ev) => {
        ev.preventDefault();
        ev.stopPropagation();
        ctrl.deleteBlock();
      });
    };

    renderCard(null);
    void resolveAssetMeta(src)
      .then((meta) => {
        if (!meta) renderCard(null, "Missing attachment");
        else renderCard(meta);
      })
      .catch((err) => renderCard(null, err?.message || "Failed to load metadata"));

    return () => {
      disposed = true;
    };
  }

  function openLightbox({ src, alt = "" }) {
    const box = document.getElementById("lightbox");
    const img = document.getElementById("lightbox-img");
    const cap = document.getElementById("lightbox-caption");
    if (!box || !img) return;
    img.src = src;
    img.alt = alt;
    if (cap) cap.textContent = alt;
    box.classList.remove("hidden");
    window.t3WorkspaceSyncBack?.();
  }

  function closeLightbox() {
    const box = document.getElementById("lightbox");
    if (box) box.classList.add("hidden");
    window.t3WorkspaceSyncBack?.();
  }

  function renderSparklineSvg(history, status) {
    if (!Array.isArray(history) || history.length < 2) return "";
    const w = 240;
    const h = 40;
    const vals = history.map((p) => Number(p.value)).filter(Number.isFinite);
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
        ? "#16a34a"
        : status === "warn"
          ? "#d97706"
          : status === "error"
            ? "#dc2626"
            : "var(--t3-accent)";
    return `<svg class="ws-sparkline" viewBox="0 0 ${w} ${h}" preserveAspectRatio="none"><polyline fill="none" stroke="${stroke}" stroke-width="1.8" points="${pts.join(" ")}" /></svg>`;
  }

  function renderTimeseriesSvg(data, boardId, widgetId) {
    const series = Array.isArray(data.series) ? data.series : [];
    const allPoints = series.flatMap((s) => (Array.isArray(s.points) ? s.points : []));
    if (allPoints.length === 0) {
      return `<div class="muted">No points yet. Push data via <code>wiki/cli.mjs push ${esc(boardId)} ${esc(widgetId)} --type timeseries --series CPU --value 42</code>.</div>`;
    }
    const W = 680;
    const H = 190;
    const padL = 44;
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
          shapes += `<rect x="${x.toFixed(1)}" y="${y.toFixed(1)}" width="${bw.toFixed(1)}" height="${Math.max(1, h).toFixed(1)}" fill="${color}" opacity="0.88" data-tip="${esc(`${s.name}: ${p.value}${data.unit || ""} @ ${fmtShortTime(p.ts)}`)}"/>`;
        });
      } else {
        const coords = pts.map((p, i) => {
          const x = padL + (pts.length === 1 ? innerW / 2 : (i / (pts.length - 1)) * innerW);
          const y = padT + innerH - ((Number(p.value) - vMin) / vSpan) * innerH;
          return { x, y, p };
        });
        shapes += `<polyline fill="none" stroke="${color}" stroke-width="1.8" points="${coords.map((c) => `${c.x.toFixed(1)},${c.y.toFixed(1)}`).join(" ")}" />`;
        coords.forEach((c) => {
          shapes += `<circle cx="${c.x.toFixed(1)}" cy="${c.y.toFixed(1)}" r="4.5" fill="${color}" opacity="0.01" data-tip="${esc(`${s.name}: ${c.p.value}${data.unit || ""} @ ${fmtShortTime(c.p.ts)}`)}"/>`;
        });
      }
    });

    const firstTs = allPoints[0]?.ts;
    const lastTs = allPoints[allPoints.length - 1]?.ts;
    const legend = series
      .map(
        (s, si) =>
          `<span class="ws-legend-item"><span class="ws-legend-dot" style="background:${SERIES_COLORS[si % SERIES_COLORS.length]}"></span>${esc(s.name)}</span>`,
      )
      .join("");
    return `<div class="ws-legend">${legend}</div>
      <svg class="ws-ts-svg" viewBox="0 0 ${W} ${H}">
        ${gridLines}${shapes}
        <text x="${padL}" y="${H - 6}" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${esc(fmtShortTime(firstTs))}</text>
        <text x="${W - padR}" y="${H - 6}" text-anchor="end" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${esc(fmtShortTime(lastTs))}</text>
      </svg>`;
  }

  function renderQuotaCells(limits, singleCol = false) {
    const list = limits?.providers || [];
    if (!list.length) {
      return `<div class="muted">${limits ? "No enabled providers reporting quotas." : "Loading quotas…"}</div>`;
    }
    return `<div class="ws-quota-grid ${singleCol ? "is-single" : ""}">${list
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
              return `<div class="ws-window-row">
                <div class="ws-window-meta"><span>${esc(w.label || w.kind)}</span><strong>${pct}%</strong></div>
                <div class="ws-bar-track"><div class="ws-bar-fill ${cls}" style="width:${pct}%"></div></div>
                ${reset ? `<div class="ws-window-meta"><span>${esc(reset)}</span></div>` : ""}
              </div>`;
            })
            .join("");
        } else if (ul.unavailable?.message) {
          body = `<div class="muted">${esc(ul.unavailable.message)}</div>`;
        } else {
          body = `<div class="muted">No active quota windows.</div>`;
        }
        return `<div class="ws-quota-cell">
          <div class="ws-quota-head"><strong>${esc(p.displayName || p.instanceId)}</strong><span class="ws-pill">${esc(p.driver)}</span></div>
          ${body}
        </div>`;
      })
      .join("")}</div>`;
  }

  function renderUsageChartSvg(data) {
    const isCost = usageState.metric === "cost";
    const providers = (data.providers || []).map((p) => p.provider);
    const series = data.series || [];
    if (!series.length) return `<div class="muted">No usage recorded in this window.</div>`;
    const width = 760;
    const height = 190;
    const padL = 52;
    const padR = 12;
    const padT = 12;
    const padB = 26;
    const innerW = width - padL - padR;
    const innerH = height - padT - padB;
    const maxVal = Math.max(1e-9, ...series.map((s) => (isCost ? s.costUsd : s.totalTokens)));
    const step = innerW / series.length;
    const barW = Math.max(4, Math.min(34, step * 0.72));

    let grid = "";
    for (let i = 0; i <= 3; i += 1) {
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
      const segs = [];
      const tipLines = [`${entry.label} · ${isCost ? fmtUsd(entry.costUsd) : fmtTokens(entry.totalTokens)}`];
      for (const p of providers) {
        const seg = entry.byProvider?.[p];
        if (!seg) continue;
        const v = isCost ? seg.costUsd : seg.totalTokens;
        if (v <= 0) continue;
        const h = (v / maxVal) * innerH;
        yCursor -= h;
        segs.push(`<rect x="${x.toFixed(1)}" y="${yCursor.toFixed(1)}" width="${barW.toFixed(1)}" height="${Math.max(1, h).toFixed(1)}" fill="${colorForProvider(p)}" rx="1.5" />`);
        tipLines.push(`${p}: ${isCost ? fmtUsd(seg.costUsd) : fmtTokens(seg.totalTokens)}`);
      }
      bars += `<g data-tip="${esc(tipLines.join(" | "))}"><rect x="${(padL + idx * step).toFixed(1)}" y="${padT}" width="${step.toFixed(1)}" height="${innerH}" fill="transparent" />${segs.join("")}</g>`;
      if (idx % labelStep === 0 || idx === series.length - 1) {
        bars += `<text x="${(x + barW / 2).toFixed(1)}" y="${height - 8}" text-anchor="middle" fill="var(--t3-muted)" font-size="10" font-family="var(--t3-font-mono)">${esc(entry.label)}</text>`;
      }
    });
    const legend = providers
      .map((p) => `<span class="ws-legend-item"><span class="ws-legend-dot" style="background:${colorForProvider(p)}"></span>${esc(p)}</span>`)
      .join("");
    return `<div class="ws-legend">${legend}</div><svg class="ws-ts-svg" viewBox="0 0 ${width} ${height}">${grid}${bars}</svg>`;
  }

  function renderWidgetContent(container, widget, spec, refreshNow) {
    const bodyEl = container.querySelector(".ws-widget-body");
    const titleEl = container.querySelector(".ws-widget-title");
    const metaEl = container.querySelector(".ws-widget-meta");
    if (!bodyEl) return;
    if (titleEl) titleEl.textContent = widget.title || spec.widgetId || widget.type;
    if (metaEl) {
      metaEl.textContent = widget.updatedAt ? fmtShortTime(widget.updatedAt) : "";
    }
    const d = widget.data || {};
    const api = getApi();

    if (widget.type === "metric") {
      const statusCls = d.status === "ok" ? "is-ok" : d.status === "warn" ? "is-warn" : d.status === "error" ? "is-error" : "";
      bodyEl.innerHTML = `<div class="ws-metric-row">
          <div class="ws-metric-val ${statusCls}">${esc(d.value ?? "—")}<span class="ws-metric-unit">${esc(d.unit || "")}</span></div>
          ${d.delta ? `<span class="ws-pill">${esc(d.delta)}</span>` : ""}
        </div>
        ${d.subtitle ? `<div class="muted">${esc(d.subtitle)}</div>` : ""}
        ${renderSparklineSvg(d.history, d.status)}`;
      return;
    }

    if (widget.type === "timeseries") {
      bodyEl.innerHTML = renderTimeseriesSvg(d, spec.boardId || widget.boardId, spec.widgetId || widget.id);
      wireTooltips(bodyEl);
      return;
    }

    if (widget.type === "table") {
      const cols = Array.isArray(d.columns) ? d.columns : [];
      const rows = Array.isArray(d.rows) ? d.rows : [];
      if (cols.length === 0 && rows.length === 0) {
        bodyEl.innerHTML = `<div class="muted">No table rows yet.</div>`;
        return;
      }
      bodyEl.innerHTML = `<div class="ws-table-wrap"><table class="ws-table"><thead><tr>${cols.map((c) => `<th>${esc(c)}</th>`).join("")}</tr></thead><tbody>${rows
        .map((r) => `<tr>${(Array.isArray(r) ? r : cols.map((c) => r?.[c] ?? "")).map((v) => `<td>${esc(v)}</td>`).join("")}</tr>`)
        .join("")}</tbody></table></div>`;
      return;
    }

    if (widget.type === "status") {
      const items = Array.isArray(d.items) ? d.items : [];
      if (items.length === 0) {
        bodyEl.innerHTML = `<div class="muted">No status items yet.</div>`;
        return;
      }
      bodyEl.innerHTML = `<div class="ws-status-list">${items
        .map(
          (item) => `<div class="ws-status-row"><span class="ws-dot is-${esc(item.status || "info")}"></span><strong>${esc(item.name || item.id)}</strong><span class="muted">${esc(item.detail || "")}</span></div>`,
        )
        .join("")}</div>`;
      return;
    }

    if (widget.type === "kanban") {
      const cols = Array.isArray(d.columns) && d.columns.length ? d.columns : [{ id: "todo", title: "To Do" }, { id: "in-progress", title: "In Progress" }, { id: "done", title: "Done" }];
      const cards = Array.isArray(d.cards) ? d.cards : [];
      bodyEl.innerHTML = `<div class="ws-kanban">${cols
        .map((col, ci) => {
          const colCards = cards.filter((c) => c.columnId === col.id);
          return `<div class="ws-kanban-col" data-col="${esc(col.id)}">
            <div class="ws-kanban-head"><span>${esc(col.title)}</span><span class="ws-pill">${colCards.length}</span></div>
            <div class="ws-kanban-cards">${colCards
              .map((c) => {
                const nextCol = cols[(ci + 1) % cols.length];
                return `<div class="ws-kanban-card" data-widget-interactive="1">
                  <div class="ws-kanban-card-title">${esc(c.title)}</div>
                  ${c.description ? `<div class="muted">${esc(c.description)}</div>` : ""}
                  <div class="ws-kanban-card-actions">
                    <span class="ws-pill">${esc(c.priority || "medium")}</span>
                    <button type="button" class="ws-mini-btn" data-move-card="${esc(c.id)}" data-target-col="${esc(nextCol.id)}" title="Move to ${esc(nextCol.title)}">→ ${esc(nextCol.title)}</button>
                    <button type="button" class="ws-mini-btn is-danger" data-del-card="${esc(c.id)}" title="Delete">×</button>
                  </div>
                </div>`;
              })
              .join("")}</div>
            <button type="button" class="ws-mini-btn ws-kanban-add" data-widget-interactive="1" data-add-col="${esc(col.id)}">+ Add card</button>
          </div>`;
        })
        .join("")}</div>`;

      bodyEl.querySelectorAll("[data-add-col]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          const title = window.prompt("Card title:");
          if (!title || !title.trim()) return;
          try {
            await api.call("board.upsertCard", {
              boardId: spec.boardId || widget.boardId,
              widgetId: spec.widgetId || widget.id,
              card: { title: title.trim(), columnId: btn.dataset.addCol },
            });
            refreshNow();
          } catch (err) {
            notify(err.message || String(err), "error");
          }
        });
      });
      bodyEl.querySelectorAll("[data-move-card]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          try {
            await api.call("board.moveCard", {
              boardId: spec.boardId || widget.boardId,
              widgetId: spec.widgetId || widget.id,
              cardId: btn.dataset.moveCard,
              columnId: btn.dataset.targetCol,
            });
            refreshNow();
          } catch (err) {
            notify(err.message || String(err), "error");
          }
        });
      });
      bodyEl.querySelectorAll("[data-del-card]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          try {
            await api.call("board.deleteCard", {
              boardId: spec.boardId || widget.boardId,
              widgetId: spec.widgetId || widget.id,
              cardId: btn.dataset.delCard,
            });
            refreshNow();
          } catch (err) {
            notify(err.message || String(err), "error");
          }
        });
      });
      return;
    }

    if (widget.type === "markdown") {
      bodyEl.innerHTML = `<div class="muted">${esc(d.content || "")}</div>`;
      return;
    }

    bodyEl.innerHTML = `<div class="muted">Unsupported widget type: ${esc(widget.type)}</div>`;
  }

  function mountOverviewSessionsCard(dom, bodyEl, spec) {
    const api = getApi();
    let filter = spec?.filter === "all" ? "all" : "active";
    let disposed = false;

    const load = async () => {
      if (disposed || !api) return;
      try {
        let res = await listWorkingSessionsFromHost();
        if (!res || !Array.isArray(res.sessions)) {
          res = await api.call("workspace.overview.sessions", { limit: 60 });
        }
        if (disposed) return;
        const sessions = Array.isArray(res?.sessions) ? res.sessions : [];
        const counts = res?.counts || { running: 0, waiting: 0, total: sessions.length };
        const visible =
          filter === "active"
            ? sessions.filter((s) => s.isWorking || ["running", "starting", "preparing", "queued", "waiting"].includes(s.status) || s.hasPendingApproval)
            : sessions;
        const metaEl = dom.querySelector(".ws-widget-meta");
        if (metaEl) metaEl.textContent = `${counts.running || 0} running · ${counts.waiting || 0} waiting`;
        const rowsHtml =
          visible.length === 0
            ? `<div class="muted">${filter === "active" ? "No active sessions right now." : "No sessions found."}</div>`
            : visible
                .slice(0, 16)
                .map((s) => {
                  const dotCls =
                    s.status === "waiting" || s.hasPendingApproval
                      ? "is-warn"
                      : ["running", "starting", "preparing", "queued"].includes(s.status)
                        ? "is-ok"
                        : "is-info";
                  return `<div class="ws-ov-row" data-ov-thread="${esc(s.id)}" data-ov-env="${esc(s.environmentId || "")}">
                    <span class="ws-dot ${dotCls}"></span>
                    <div class="ws-ov-main">
                      <div class="ws-ov-title">${esc(s.title || "Untitled")}</div>
                      <div class="ws-ov-sub muted">${esc([s.projectTitle, s.model, s.branch].filter(Boolean).join(" · ") || s.status)}</div>
                    </div>
                    <span class="ws-pill">${esc(s.hasPendingApproval ? "approval" : s.status || "idle")}</span>
                  </div>`;
                })
                .join("");
        bodyEl.innerHTML = `
          <div class="ws-ov-toolbar">
            <div class="ws-seg">
              <button type="button" class="ws-seg-btn ${filter === "active" ? "is-active" : ""}" data-sess-filter="active">Working (${(counts.running || 0) + (counts.waiting || 0)})</button>
              <button type="button" class="ws-seg-btn ${filter === "all" ? "is-active" : ""}" data-sess-filter="all">All (${sessions.length})</button>
            </div>
            <button type="button" class="ws-mini-btn" data-sess-new="1">+ New Thread</button>
          </div>
          <div class="ws-ov-list">${rowsHtml}</div>`;
        bodyEl.querySelectorAll("[data-sess-filter]").forEach((btn) => {
          btn.addEventListener("click", () => {
            filter = btn.dataset.sessFilter || "active";
            void load();
          });
        });
        bodyEl.querySelector("[data-sess-new]")?.addEventListener("click", () => {
          api.host?.startThread?.({}).catch((err) => notify(err?.message || String(err), "error"));
        });
        bodyEl.querySelectorAll("[data-ov-thread]").forEach((row) => {
          row.addEventListener("click", () => {
            const payload = { threadId: row.dataset.ovThread };
            if (row.dataset.ovEnv) payload.environmentId = row.dataset.ovEnv;
            api.host?.openThread?.(payload).catch((err) => notify(err?.message || String(err), "error"));
          });
        });
      } catch (err) {
        if (!disposed) bodyEl.innerHTML = `<div class="muted">Failed to load sessions: ${esc(err?.message || String(err))}</div>`;
      }
    };
    return {
      load,
      dispose: () => {
        disposed = true;
      },
      intervalMs: 15_000,
    };
  }

  function postHostActionFallback(action, payload) {
    return new Promise((resolve) => {
      const id = `ov_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`;
      let done = false;
      const finish = (val) => {
        if (done) return;
        done = true;
        clearTimeout(timer);
        window.removeEventListener("message", onMsg);
        resolve(val);
      };
      const onMsg = (ev) => {
        const msg = ev?.data;
        if (msg && msg.__t3Plugin === 1 && msg.type === "hostActionResult" && msg.id === id) {
          finish(msg.error ? null : msg.result ?? null);
        }
      };
      const timer = setTimeout(() => finish(null), 4000);
      window.addEventListener("message", onMsg);
      const message = {
        __t3Plugin: 1,
        type: "hostAction",
        id,
        pluginId: getApi()?.pluginId || "wiki",
        pageId: getApi()?.pageId || "wiki",
        action,
        payload: payload || {},
      };
      try {
        if (window.ReactNativeWebView?.postMessage) {
          window.ReactNativeWebView.postMessage(JSON.stringify(message));
        } else if (window.parent && window.parent !== window) {
          window.parent.postMessage(message, "*");
        } else {
          finish(null);
        }
      } catch {
        finish(null);
      }
    });
  }

  function openPluginInHost(payload) {
    const api = getApi();
    if (api?.host && typeof api.host.openPlugin === "function") {
      return api.host.openPlugin(payload).catch(() => postHostActionFallback("openPlugin", payload));
    }
    return postHostActionFallback("openPlugin", payload);
  }

  function listWorkingSessionsFromHost() {
    const api = getApi();
    if (api?.host && typeof api.host.listWorkingSessions === "function") {
      return api.host.listWorkingSessions({ limit: 60 }).catch(() => null);
    }
    return postHostActionFallback("listWorkingSessions", { limit: 60 });
  }

  function mountOverviewGitHubCard(dom, bodyEl, spec, kind) {
    const api = getApi();
    let repoFilter = spec?.repo || "all";
    let stateFilter = spec?.state || "open";
    let showAllNotifs = Boolean(spec?.showAll);
    let disposed = false;

    const load = async (forceRefresh = false) => {
      if (disposed || !api) return;
      try {
        const res = await api.call("workspace.overview.github", {
          kind,
          repo: repoFilter,
          state: stateFilter,
          showAll: showAllNotifs,
          limit: 20,
          refresh: Boolean(forceRefresh),
        });
        if (disposed) return;
        if (!res?.available) {
          bodyEl.innerHTML = `<div class="muted">GitHub plugin unavailable: ${esc(res?.reason || "enable GitHub plugin in Settings")}</div>`;
          return;
        }
        const repos = Array.isArray(res.repos) ? res.repos : [];
        const items = Array.isArray(res.items) ? res.items : [];
        const metaEl = dom.querySelector(".ws-widget-meta");
        if (metaEl) metaEl.textContent = `${items.length} item${items.length === 1 ? "" : "s"}`;

        const repoOptions = [
          `<option value="all"${repoFilter === "all" ? " selected" : ""}>All repos</option>`,
          ...repos.map((r) => `<option value="${esc(r)}"${repoFilter === r ? " selected" : ""}>${esc(r)}</option>`),
        ].join("");

        let toolbarHtml = "";
        if (kind === "notifications") {
          toolbarHtml = `<div class="ws-ov-toolbar">
            <select class="ws-ov-select" data-gh-repo="1">${repoOptions}</select>
            <div class="ws-seg">
              <button type="button" class="ws-seg-btn ${!showAllNotifs ? "is-active" : ""}" data-notif-all="0">Unread</button>
              <button type="button" class="ws-seg-btn ${showAllNotifs ? "is-active" : ""}" data-notif-all="1">All</button>
            </div>
            <button type="button" class="ws-mini-btn" data-notif-read-all="1">Mark all read</button>
          </div>`;
        } else {
          const secondState = kind === "prs" ? "merged" : "closed";
          const secondLabel = kind === "prs" ? "Merged" : "Closed";
          toolbarHtml = `<div class="ws-ov-toolbar">
            <select class="ws-ov-select" data-gh-repo="1">${repoOptions}</select>
            <div class="ws-seg">
              <button type="button" class="ws-seg-btn ${stateFilter === "open" ? "is-active" : ""}" data-gh-state="open">Open</button>
              <button type="button" class="ws-seg-btn ${stateFilter === secondState ? "is-active" : ""}" data-gh-state="${secondState}">${secondLabel}</button>
            </div>
          </div>`;
        }

        const listHtml =
          items.length === 0
            ? `<div class="muted">No ${kind === "notifications" ? (showAllNotifs ? "notifications" : "unread notifications") : kind === "prs" ? "pull requests" : "issues"}.</div>`
            : items
                .slice(0, 15)
                .map((it) => {
                  if (kind === "notifications") {
                    return `<div class="ws-ov-row" data-gh-plugin-path="${esc(it.pluginPath || "")}" data-gh-url="${esc(it.url || "")}">
                      <span class="ws-dot ${it.unread ? "is-ok" : "is-info"}"></span>
                      <div class="ws-ov-main">
                        <div class="ws-ov-title">${esc(it.title || "(untitled)")}</div>
                        <div class="ws-ov-sub muted">${esc([it.repo, it.reason, fmtShortTime(it.updatedAt)].filter(Boolean).join(" · "))}</div>
                      </div>
                      <div class="ws-ov-actions">
                        ${it.unread ? `<button type="button" class="ws-mini-btn" data-notif-read="${esc(it.id)}" title="Mark read">✓</button>` : ""}
                        ${it.url ? `<button type="button" class="ws-mini-btn" data-gh-ext="${esc(it.url)}" title="Open on GitHub">↗</button>` : ""}
                      </div>
                    </div>`;
                  }
                  const itemType = kind === "prs" ? "pr" : "issue";
                  const pluginPath = it.repo && it.number ? `${it.repo}/${itemType}/${it.number}` : "";
                  const badge = kind === "prs" ? (it.isDraft ? "draft" : it.reviewDecision || it.state || "open") : it.state || "open";
                  const agentLabel = kind === "prs" ? "Review" : "Solve";
                  return `<div class="ws-ov-row" data-gh-plugin-path="${esc(pluginPath)}" data-gh-url="${esc(it.url || "")}">
                    <span class="ws-dot ${it.state === "OPEN" ? "is-ok" : "is-info"}"></span>
                    <div class="ws-ov-main">
                      <div class="ws-ov-title">${esc(it.title || "(untitled)")}</div>
                      <div class="ws-ov-sub muted">${esc([it.repo, it.number ? `#${it.number}` : "", it.author].filter(Boolean).join(" · "))}</div>
                    </div>
                    <div class="ws-ov-actions">
                      <span class="ws-pill">${esc(String(badge).toLowerCase())}</span>
                      <button type="button" class="ws-mini-btn" data-gh-agent="${agentLabel}" data-gh-repo-name="${esc(it.repo || "")}" data-gh-num="${esc(it.number || "")}" data-gh-title="${esc(it.title || "")}">${agentLabel}</button>
                      ${it.url ? `<button type="button" class="ws-mini-btn" data-gh-ext="${esc(it.url)}" title="Open on GitHub">↗</button>` : ""}
                    </div>
                  </div>`;
                })
                .join("");

        bodyEl.innerHTML = `${toolbarHtml}<div class="ws-ov-list">${listHtml}</div>`;

        bodyEl.querySelector("[data-gh-repo]")?.addEventListener("change", (ev) => {
          repoFilter = ev.target.value || "all";
          void load(false);
        });
        bodyEl.querySelectorAll("[data-gh-state]").forEach((btn) => {
          btn.addEventListener("click", () => {
            stateFilter = btn.dataset.ghState || "open";
            void load(false);
          });
        });
        bodyEl.querySelectorAll("[data-notif-all]").forEach((btn) => {
          btn.addEventListener("click", () => {
            showAllNotifs = btn.dataset.notifAll === "1";
            void load(false);
          });
        });
        bodyEl.querySelector("[data-notif-read-all]")?.addEventListener("click", async () => {
          try {
            await api.call("workspace.overview.githubMarkRead", {
              all: true,
              repo: repoFilter === "all" ? "" : repoFilter,
            });
            void load(true);
          } catch (err) {
            notify(err?.message || String(err), "error");
          }
        });
        bodyEl.querySelectorAll("[data-notif-read]").forEach((btn) => {
          btn.addEventListener("click", async (ev) => {
            ev.stopPropagation();
            try {
              await api.call("workspace.overview.githubMarkRead", { threadId: btn.dataset.notifRead });
              void load(true);
            } catch (err) {
              notify(err?.message || String(err), "error");
            }
          });
        });
        bodyEl.querySelectorAll("[data-gh-ext]").forEach((btn) => {
          btn.addEventListener("click", (ev) => {
            ev.stopPropagation();
            const url = btn.dataset.ghExt;
            if (url) api.host?.openExternal?.(url).catch(() => {});
          });
        });
        bodyEl.querySelectorAll("[data-gh-agent]").forEach((btn) => {
          btn.addEventListener("click", (ev) => {
            ev.stopPropagation();
            const action = btn.dataset.ghAgent;
            const repoName = btn.dataset.ghRepoName;
            const num = btn.dataset.ghNum;
            const title = btn.dataset.ghTitle;
            const prompt =
              action === "Review"
                ? `Review GitHub PR ${repoName}#${num} ("${title}") using the GitHub plugin CLI and summarize findings and concrete suggestions.`
                : `Investigate and solve GitHub Issue ${repoName}#${num} ("${title}") using the GitHub plugin CLI.`;
            api.host?.startThread?.({ prompt }).catch((err) => notify(err?.message || String(err), "error"));
          });
        });
        bodyEl.querySelectorAll("[data-gh-plugin-path]").forEach((row) => {
          row.addEventListener("click", () => {
            const p = row.dataset.ghPluginPath;
            const url = row.dataset.ghUrl;
            if (p) {
              void openPluginInHost({ pluginId: "github", pageId: "github", path: p });
            } else if (url) {
              api.host?.openExternal?.(url).catch(() => {});
            }
          });
        });
      } catch (err) {
        if (!disposed) bodyEl.innerHTML = `<div class="muted">Failed to load GitHub ${esc(kind)}: ${esc(err?.message || String(err))}</div>`;
      }
    };
    return {
      load,
      dispose: () => {
        disposed = true;
      },
      intervalMs: 30_000,
    };
  }

  function mountWidgetBlock(dom, spec, ctrl) {
    let disposed = false;
    let timer = null;
    const api = getApi();
    const kind = spec?.type || "";
    const boardId = spec?.boardId || "";
    const widgetId = spec?.widgetId || "";
    const badgeLabel =
      kind === "usage-summary"
        ? "USAGE"
        : kind === "usage-quotas"
          ? "QUOTAS"
          : kind === "working-sessions"
            ? "SESSIONS"
            : kind === "github-prs"
              ? "GITHUB PR"
              : kind === "github-issues"
                ? "ISSUES"
                : kind === "github-notifications"
                  ? "INBOX"
                  : "LIVE";

    dom.innerHTML = `<div class="ws-widget-card" data-widget-interactive="1">
      <div class="ws-widget-head">
        <div class="ws-widget-title-wrap">
          <span class="ws-widget-badge">${esc(badgeLabel)}</span>
          <strong class="ws-widget-title">${esc(spec?.title || widgetId || kind || "Widget")}</strong>
          <span class="ws-widget-meta muted"></span>
        </div>
        <div class="ws-widget-actions">
          <button type="button" class="ws-mini-btn" data-ws-refresh="1" title="Refresh">↻</button>
          <button type="button" class="ws-mini-btn is-danger" data-ws-delete="1" title="Remove block">×</button>
        </div>
      </div>
      <div class="ws-widget-body"><div class="muted">Loading…</div></div>
    </div>`;

    let customCtrl = null;
    if (kind === "working-sessions") {
      customCtrl = mountOverviewSessionsCard(dom, dom.querySelector(".ws-widget-body"), spec);
    } else if (kind === "github-prs") {
      customCtrl = mountOverviewGitHubCard(dom, dom.querySelector(".ws-widget-body"), spec, "prs");
    } else if (kind === "github-issues") {
      customCtrl = mountOverviewGitHubCard(dom, dom.querySelector(".ws-widget-body"), spec, "issues");
    } else if (kind === "github-notifications") {
      customCtrl = mountOverviewGitHubCard(dom, dom.querySelector(".ws-widget-body"), spec, "notifications");
    }

    async function load(forceRefresh = false) {
      if (disposed || !api) return;
      if (customCtrl) {
        await customCtrl.load(forceRefresh);
        if (!timer && customCtrl.intervalMs >= 5000) {
          timer = setInterval(() => {
            if (!document.hidden && !disposed) void customCtrl.load(false);
          }, customCtrl.intervalMs);
        }
        return;
      }
      const bodyEl = dom.querySelector(".ws-widget-body");
      try {
        if (kind === "usage-summary") {
          const period = spec.period || "7d";
          const ov = await api.call("usage.overview", { period, provider: spec.provider || "" });
          if (disposed || !bodyEl) return;
          const t = ov?.totals || {};
          bodyEl.innerHTML = `<div class="ws-kpi-grid is-compact">
            <div class="ws-kpi-cell"><div class="ws-kpi-label">Cost (${esc(period)})</div><div class="ws-kpi-val">${esc(fmtUsd(t.costUsd))}</div></div>
            <div class="ws-kpi-cell"><div class="ws-kpi-label">Tokens</div><div class="ws-kpi-val">${esc(fmtTokens(t.totalTokens))}</div></div>
            <div class="ws-kpi-cell"><div class="ws-kpi-label">Cache Savings</div><div class="ws-kpi-val">${esc(fmtUsd(t.cacheSavingsUsd))}</div></div>
          </div>`;
          return;
        }
        if (kind === "usage-quotas") {
          const limits = await api.call("usage.limits", { refresh: false });
          if (disposed || !bodyEl) return;
          bodyEl.innerHTML = renderQuotaCells(limits, false);
          return;
        }
        if (!boardId || !widgetId) {
          if (bodyEl) bodyEl.innerHTML = `<div class="muted">Configure <code>boardId</code> and <code>widgetId</code> in this <code>t3-widget</code> block.</div>`;
          return;
        }
        const res = await api.call("workspace.widgetGet", { boardId, widgetId });
        if (disposed || !res?.widget) return;
        renderWidgetContent(dom, res.widget, spec, () => void load());
        const refreshSec = Number(res.widget.refreshSec);
        const intervalMs = Number.isFinite(refreshSec) && refreshSec > 0 ? refreshSec * 1000 : 30000;
        if (!timer && intervalMs >= 5000) {
          timer = setInterval(() => {
            if (!document.hidden && !disposed) void load();
          }, intervalMs);
        }
      } catch (err) {
        if (!disposed && bodyEl) {
          bodyEl.innerHTML = `<div class="muted">No live data yet for <code>${esc(boardId)}/${esc(widgetId)}</code> (${esc(err.message || String(err))}).</div>`;
        }
      }
    }

    dom.querySelector("[data-ws-refresh]")?.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      void load(true);
    });
    dom.querySelector("[data-ws-delete]")?.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      ctrl?.deleteBlock?.();
    });

    void load();
    return () => {
      disposed = true;
      customCtrl?.dispose?.();
      if (timer) clearInterval(timer);
    };
  }

  function makeWidgetId(prefix) {
    return `${prefix}-${Date.now().toString(36).slice(-5)}`;
  }

  async function ensureQuickWidget(boardId, widgetId, type, title, seedPayload) {
    const api = getApi();
    if (!api) return;
    await api.call("board.upsertWidget", {
      boardId,
      widget: { id: widgetId, type, title, data: seedPayload || {} },
    });
  }

  const SLASH_ITEMS = [
    { id: "working-sessions", label: "Working sessions", desc: "Live running & waiting threads", run: ({ editor, range }) => editor.commands.insertWidgetBlock({ type: "working-sessions", title: "Working Sessions", filter: "active" }, range) },
    { id: "github-prs", label: "GitHub PRs", desc: "Live pull requests card", run: ({ editor, range }) => editor.commands.insertWidgetBlock({ type: "github-prs", title: "Pull Requests", state: "open" }, range) },
    { id: "github-issues", label: "GitHub Issues", desc: "Live open issues card", run: ({ editor, range }) => editor.commands.insertWidgetBlock({ type: "github-issues", title: "Open Issues", state: "open" }, range) },
    { id: "github-notifications", label: "GitHub Notifications", desc: "Unread inbox & mark read", run: ({ editor, range }) => editor.commands.insertWidgetBlock({ type: "github-notifications", title: "GitHub Notifications" }, range) },
    { id: "file", label: "File attachment", desc: "Attach any file (PDF, ZIP, doc, ≤10 MB)", run: ({ editor, range }) => pickAndInsertFiles(editor, range) },
    { id: "image", label: "Image", desc: "Upload & store image in SQLite", run: ({ editor, range }) => pickAndInsertImage(editor, range) },
    {
      id: "metric",
      label: "Metric card",
      desc: "Live KPI value + sparkline (SQLite)",
      run: async ({ editor, range }) => {
        const wId = makeWidgetId("metric");
        await ensureQuickWidget("workspace", wId, "metric", "Key Metric", { value: 0, status: "info", subtitle: "Push live data via CLI" });
        editor.commands.insertWidgetBlock({ boardId: "workspace", widgetId: wId }, range);
      },
    },
    {
      id: "chart",
      label: "Live chart",
      desc: "Multi-series SVG timeseries (SQLite)",
      run: async ({ editor, range }) => {
        const wId = makeWidgetId("chart");
        await ensureQuickWidget("workspace", wId, "timeseries", "Live Timeseries", { chartType: "line" });
        editor.commands.insertWidgetBlock({ boardId: "workspace", widgetId: wId }, range);
      },
    },
    {
      id: "kanban",
      label: "Kanban board",
      desc: "Interactive task columns (SQLite)",
      run: async ({ editor, range }) => {
        const wId = makeWidgetId("kanban");
        await ensureQuickWidget("workspace", wId, "kanban", "Tasks", {});
        editor.commands.insertWidgetBlock({ boardId: "workspace", widgetId: wId }, range);
      },
    },
    {
      id: "table",
      label: "Data table",
      desc: "Live structured table (SQLite)",
      run: async ({ editor, range }) => {
        const wId = makeWidgetId("table");
        await ensureQuickWidget("workspace", wId, "table", "Live Table", { columns: ["Name", "Value"], rows: [] });
        editor.commands.insertWidgetBlock({ boardId: "workspace", widgetId: wId }, range);
      },
    },
    {
      id: "status",
      label: "Status checks",
      desc: "Health dots list (SQLite)",
      run: async ({ editor, range }) => {
        const wId = makeWidgetId("status");
        await ensureQuickWidget("workspace", wId, "status", "Status Checks", { items: [] });
        editor.commands.insertWidgetBlock({ boardId: "workspace", widgetId: wId }, range);
      },
    },
    { id: "usage", label: "Usage summary", desc: "Live cost & token KPIs", run: ({ editor, range }) => editor.commands.insertWidgetBlock({ type: "usage-summary", title: "Usage (7d)", period: "7d" }, range) },
    { id: "quotas", label: "Provider quotas", desc: "Live provider rate limit bars", run: ({ editor, range }) => editor.commands.insertWidgetBlock({ type: "usage-quotas", title: "Provider Quotas" }, range) },
    { id: "h2", label: "Heading 2", desc: "Section heading", run: ({ editor, range }) => editor.commands.applySlashBlock("h2", range) },
    { id: "h3", label: "Heading 3", desc: "Sub-section heading", run: ({ editor, range }) => editor.commands.applySlashBlock("h3", range) },
    { id: "todo", label: "To-do list", desc: "Checklist item", run: ({ editor, range }) => editor.commands.applySlashBlock("todo", range) },
    { id: "table-md", label: "Markdown table", desc: "Editable 3×3 text table", run: ({ editor, range }) => editor.commands.applySlashBlock("table", range) },
    { id: "code", label: "Code block", desc: "Monospace code snippet", run: ({ editor, range }) => editor.commands.applySlashBlock("code", range) },
    { id: "divider", label: "Divider", desc: "Horizontal rule", run: ({ editor, range }) => editor.commands.applySlashBlock("divider", range) },
  ];

  function pickAndInsertImage(editor, range) {
    const input = document.getElementById("image-file-input");
    if (!input) return;
    input.onchange = async () => {
      const file = input.files?.[0];
      input.value = "";
      if (!file) return;
      try {
        const asset = await uploadAttachmentFile(file);
        if (asset?.url) {
          editor.commands.insertImage({ src: asset.url, alt: asset.filename || file.name }, range);
        }
      } catch (err) {
        notify(err.message || String(err), "error");
      }
    };
    input.click();
  }

  function pickAndInsertFiles(editor, range) {
    const input = document.getElementById("attachment-file-input");
    if (!input) return;
    input.onchange = async () => {
      const files = [...(input.files || [])];
      input.value = "";
      if (files.length === 0) return;
      let currentRange = range;
      for (const file of files) {
        try {
          const asset = await uploadAttachmentFile(file);
          if (!asset?.url) continue;
          if (asset.kind === "image" || isRasterImageMime(asset.mimeType)) {
            editor.commands.insertImage({ src: asset.url, alt: asset.filename || file.name }, currentRange);
          } else {
            editor.commands.insertAttachment({ src: asset.url, label: asset.filename || file.name }, currentRange);
          }
          currentRange = null;
        } catch (err) {
          notify(err.message || String(err), "error");
        }
      }
    };
    input.click();
  }

  function pickAndInsertFilesIntoTextarea(textarea, onAfterInsert) {
    const input = document.getElementById("attachment-file-input");
    if (!input || !textarea) return;
    input.onchange = async () => {
      const files = [...(input.files || [])];
      input.value = "";
      if (files.length === 0) return;
      const snippets = [];
      for (const file of files) {
        try {
          const asset = await uploadAttachmentFile(file);
          if (!asset?.url) continue;
          const label = asset.filename || file.name || "attachment";
          snippets.push(
            asset.kind === "image" || isRasterImageMime(asset.mimeType)
              ? `![${label}](${asset.url})`
              : `[${label}](${asset.url})`,
          );
        } catch (err) {
          notify(err.message || String(err), "error");
        }
      }
      if (!snippets.length) return;
      const start = typeof textarea.selectionStart === "number" ? textarea.selectionStart : textarea.value.length;
      const end = typeof textarea.selectionEnd === "number" ? textarea.selectionEnd : textarea.value.length;
      const before = textarea.value.slice(0, start);
      const after = textarea.value.slice(end);
      const prefix = before && !before.endsWith("\n") ? "\n\n" : "";
      const suffix = after && !after.startsWith("\n") ? "\n\n" : "\n";
      const inserted = `${prefix}${snippets.join("\n\n")}${suffix}`;
      textarea.value = `${before}${inserted}${after}`;
      const cursor = before.length + inserted.length;
      textarea.setSelectionRange?.(cursor, cursor);
      textarea.focus?.();
      if (typeof onAfterInsert === "function") onAfterInsert();
    };
    input.click();
  }

  function renderSlashMenu() {
    const el = document.getElementById("slash-menu");
    if (!el) return;
    if (!slashState.open || slashState.items.length === 0) {
      el.classList.add("hidden");
      return;
    }
    el.innerHTML = slashState.items
      .map(
        (item, idx) => `<button type="button" class="slash-item ${idx === slashState.selectedIndex ? "is-active" : ""}" data-slash-idx="${idx}">
          <strong>${esc(item.label)}</strong>
          <span class="muted">${esc(item.desc)}</span>
        </button>`,
      )
      .join("");
    el.classList.remove("hidden");
    el.querySelectorAll("[data-slash-idx]").forEach((btn) => {
      btn.addEventListener("mousedown", (ev) => ev.preventDefault());
      btn.addEventListener("click", () => {
        const idx = Number(btn.dataset.slashIdx);
        const picked = slashState.items[idx];
        const editor = slashState.editor;
        const range = slashState.range;
        slashState.open = false;
        el.classList.add("hidden");
        if (picked && editor) {
          Promise.resolve(picked.run({ editor, range })).catch((err) => {
            notify(err.message || String(err), "error");
          });
        }
      });
    });
  }

  function updateSlashMenu(info, editor) {
    const el = document.getElementById("slash-menu");
    if (!el || !info?.open) {
      slashState.open = false;
      if (el) el.classList.add("hidden");
      return;
    }
    const q = String(info.query || "").trim().toLowerCase();
    const items = q
      ? SLASH_ITEMS.filter((it) => it.id.includes(q) || it.label.toLowerCase().includes(q) || it.desc.toLowerCase().includes(q))
      : SLASH_ITEMS;
    slashState = { open: items.length > 0, range: info.range, items, selectedIndex: 0, editor };
    if (info.rect) {
      el.style.left = `${Math.min(window.innerWidth - 280, Math.max(8, info.rect.left))}px`;
      el.style.top = `${Math.min(window.innerHeight - 280, Math.max(8, info.rect.bottom + 6))}px`;
    }
    renderSlashMenu();
  }

  function openBlockPickerAtCursor(editor, anchorEl) {
    if (!editor) return;
    const rect = anchorEl?.getBoundingClientRect?.() || { left: 100, bottom: 80 };
    updateSlashMenu({ open: true, query: "", range: null, rect }, editor);
  }

  async function renderUsageView(container) {
    const api = getApi();
    if (!api || !container) return;
    container.innerHTML = `<div class="muted">Loading usage analytics…</div>`;
    try {
      const [overview, limits] = await Promise.all([
        api.call("usage.overview", { period: usageState.period, provider: usageState.provider }),
        api.call("usage.limits", { refresh: false }),
      ]);
      usageState.overview = overview;
      usageState.limits = limits;
      drawUsageView(container);
    } catch (err) {
      container.innerHTML = `<div class="muted">Failed to load usage: ${esc(err.message || String(err))}</div>`;
    }
  }

  function drawUsageView(container) {
    const data = usageState.overview;
    const t = data?.totals || {};
    const providers = data?.availableProviders || [];
    const models = data?.models || [];
    const pricing = data?.pricing || {};
    const isCost = usageState.metric === "cost";
    const cacheShare = t.totalTokens > 0 ? Math.round((t.cachedInputTokens / t.totalTokens) * 100) : 0;

    container.innerHTML = `
      <div class="ws-usage-controls">
        <div class="ws-seg">
          ${["24h", "7d", "30d", "90d"].map((p) => `<button type="button" class="ws-seg-btn ${usageState.period === p ? "is-active" : ""}" data-u-period="${p}">${p}</button>`).join("")}
        </div>
        <div class="ws-seg">
          <button type="button" class="ws-seg-btn ${usageState.metric === "cost" ? "is-active" : ""}" data-u-metric="cost">Cost</button>
          <button type="button" class="ws-seg-btn ${usageState.metric === "tokens" ? "is-active" : ""}" data-u-metric="tokens">Tokens</button>
        </div>
        <button type="button" id="ws-u-refresh-rates" class="btn btn-sm">Refresh Rates</button>
      </div>

      <div class="ws-kpi-grid">
        <div class="ws-kpi-cell"><div class="ws-kpi-label">Estimated Cost</div><div class="ws-kpi-val">${esc(fmtUsd(t.costUsd))}</div><div class="muted">${t.records || 0} records</div></div>
        <div class="ws-kpi-cell"><div class="ws-kpi-label">Total Tokens</div><div class="ws-kpi-val">${esc(fmtTokens(t.totalTokens))}</div><div class="muted">in ${fmtTokens(t.uncachedInputTokens)} · cache ${fmtTokens(t.cachedInputTokens)} · out ${fmtTokens(t.outputTokens)}</div></div>
        <div class="ws-kpi-cell"><div class="ws-kpi-label">Cache Savings</div><div class="ws-kpi-val">${esc(fmtUsd(t.cacheSavingsUsd))}</div><div class="muted">${cacheShare}% cached</div></div>
        <div class="ws-kpi-cell"><div class="ws-kpi-label">Coverage</div><div class="ws-kpi-val">${(data?.providers || []).length} / ${models.length}</div><div class="muted">providers / models</div></div>
      </div>

      <div class="ws-usage-section">
        <div class="ws-usage-head"><h3>Provider Quotas</h3><button type="button" id="ws-u-refresh-limits" class="btn btn-sm">Refresh</button></div>
        ${renderQuotaCells(usageState.limits, false)}
      </div>

      <div class="ws-usage-section">
        <div class="ws-usage-head"><h3>${isCost ? "Cost" : "Tokens"} Over Time</h3></div>
        ${data ? renderUsageChartSvg(data) : ""}
      </div>

      <div class="ws-usage-section">
        <div class="ws-usage-head">
          <h3>Models</h3>
          <div class="ws-chips">
            ${["", ...providers].map((p) => `<button type="button" class="ws-chip ${usageState.provider === p ? "is-active" : ""}" data-u-provider="${esc(p)}">${esc(p || "All")}</button>`).join("")}
          </div>
        </div>
        <div class="ws-table-wrap">
          <table class="ws-table">
            <thead><tr><th>Provider</th><th>Model</th><th>Tokens</th><th>Cached</th><th>Output</th><th>Cost</th><th>Pricing</th></tr></thead>
            <tbody>${
              models.length === 0
                ? `<tr><td colspan="7" class="muted">No model usage in this window.</td></tr>`
                : models
                    .map(
                      (m) => `<tr><td><span class="ws-legend-dot" style="background:${colorForProvider(m.provider)};margin-right:6px"></span>${esc(m.provider)}</td><td class="mono">${esc(m.model)}</td><td>${fmtTokens(m.totalTokens)}</td><td>${fmtTokens(m.cachedInputTokens)}</td><td>${fmtTokens(m.outputTokens)}</td><td>${fmtUsd(m.costUsd)}</td><td><span class="ws-pill">${esc(m.costSource)}</span></td></tr>`,
                    )
                    .join("")
            }</tbody>
          </table>
        </div>
      </div>
      <div class="muted">Rates: ${esc(pricing.status || "unavailable")} (${pricing.knownModels || 0} models) · Scan: ${data?.scanDurationMs || 0}ms</div>
    `;

    container.querySelectorAll("[data-u-period]").forEach((btn) => {
      btn.addEventListener("click", () => {
        usageState.period = btn.dataset.uPeriod;
        void renderUsageView(container);
      });
    });
    container.querySelectorAll("[data-u-metric]").forEach((btn) => {
      btn.addEventListener("click", () => {
        usageState.metric = btn.dataset.uMetric;
        drawUsageView(container);
      });
    });
    container.querySelectorAll("[data-u-provider]").forEach((btn) => {
      btn.addEventListener("click", () => {
        usageState.provider = btn.dataset.uProvider || "";
        void renderUsageView(container);
      });
    });
    container.querySelector("#ws-u-refresh-limits")?.addEventListener("click", async () => {
      usageState.limits = await getApi().call("usage.limits", { refresh: true });
      drawUsageView(container);
    });
    container.querySelector("#ws-u-refresh-rates")?.addEventListener("click", async () => {
      await getApi().call("usage.refreshRates", {});
      void renderUsageView(container);
    });
    wireTooltips(container);
  }

  document.addEventListener("click", (ev) => {
    const slashEl = document.getElementById("slash-menu");
    if (slashEl && !slashEl.classList.contains("hidden") && !slashEl.contains(ev.target)) {
      slashState.open = false;
      slashEl.classList.add("hidden");
    }
    const lb = document.getElementById("lightbox");
    if (lb && !lb.classList.contains("hidden") && ev.target === lb) {
      closeLightbox();
    }
    const fp = document.getElementById("file-preview-backdrop");
    if (fp && !fp.classList.contains("hidden") && ev.target === fp) {
      closeFilePreview();
    }
  });
  document.getElementById("file-preview-close")?.addEventListener("click", closeFilePreview);
  document.getElementById("file-preview-copy")?.addEventListener("click", async () => {
    if (!activePreviewAsset?.text) return;
    try {
      await navigator.clipboard.writeText(activePreviewAsset.text);
      notify("Copied file contents", "success");
    } catch {
      notify("Copy failed", "error");
    }
  });
  document.getElementById("file-preview-download")?.addEventListener("click", () => {
    if (!activePreviewAsset?.id) return;
    void downloadAttachment(activePreviewAsset.id, activePreviewAsset.filename).catch((err) =>
      notify(err?.message || String(err), "error"),
    );
  });
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape") {
      closeLightbox();
      closeFilePreview();
      const slashEl = document.getElementById("slash-menu");
      if (slashEl && !slashEl.classList.contains("hidden")) {
        slashState.open = false;
        slashEl.classList.add("hidden");
      }
    }
  });

  window.t3WorkspaceAddons = {
    resolveAssetUrl,
    resolveAssetMeta,
    uploadImageFile,
    uploadAttachmentFile,
    downloadAttachment,
    openAttachment,
    closeFilePreview,
    mountAttachmentBlock,
    pickAndInsertFilesIntoTextarea,
    openLightbox,
    closeLightbox,
    mountWidgetBlock,
    updateSlashMenu,
    openBlockPickerAtCursor,
    renderUsageView,
  };
})();
