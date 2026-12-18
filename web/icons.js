"use strict";

const MAX_ICON_UPLOAD_BYTES = 512 * 1024;
const ALLOWED_ICON_MIMES = new Set([
  "image/png",
  "image/jpeg",
  "image/gif",
  "image/webp",
  "image/x-icon",
  "image/vnd.microsoft.icon",
]);
const ICON_EXTENSION_MIMES = {
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".gif": "image/gif",
  ".webp": "image/webp",
  ".ico": "image/x-icon",
};

function resolveIconUploadMime(file) {
  const type = (file.type || "").toLowerCase().trim();
  if (type) {
    if (ALLOWED_ICON_MIMES.has(type)) return type;
    if (type !== "application/octet-stream") return "";
  }
  const match = /\.[a-z0-9]+$/i.exec(file.name || "");
  return match ? ICON_EXTENSION_MIMES[match[0].toLowerCase()] || "" : "";
}

function bytesToBase64(bytes) {
  let binary = "";
  const chunkSize = 0x8000;
  for (let i = 0; i < bytes.length; i += chunkSize) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunkSize));
  }
  return btoa(binary);
}

async function readIconUploadFile(file) {
  if (!file || !file.size) throw new Error("请选择有效的图片文件。");
  if (file.size > MAX_ICON_UPLOAD_BYTES) throw new Error("图片文件不能超过 512 KiB。");
  const mime = resolveIconUploadMime(file);
  if (!mime) throw new Error("仅支持 PNG、JPEG、GIF、WebP 或 ICO 格式的图片。");
  const bytes = new Uint8Array(await file.arrayBuffer());
  const dataUrl = `data:${mime};base64,${bytesToBase64(bytes)}`;
  if (!isEmbeddedIcon(dataUrl)) throw new Error("图片格式不受支持。");
  return dataUrl;
}

let iconJobPollTimer = null;
let iconJobToken = 0;
let lastReloadedIconJobId = "";

function stopIconJobPolling() {
  clearTimeout(iconJobPollTimer);
  iconJobPollTimer = null;
  iconJobToken++;
}

function iconJobReasonEntries(reasons) {
  return Object.entries(reasons || {})
    .filter(([label, count]) => label && Number(count) > 0)
    .sort((a, b) => Number(b[1]) - Number(a[1]));
}

function renderIconJobReasons(reasons) {
  const entries = iconJobReasonEntries(reasons);
  if (!entries.length) return "";
  return `<div class="icon-job-reasons">
    <h3>跳过与失败分类</h3>
    <ul class="reason-list">${entries.map(([reason, count]) =>
      `<li><span>${escapeHtml(reason)}</span><strong>${Number(count)}</strong></li>`).join("")}</ul>
  </div>`;
}

function renderIconJobStats(job) {
  const total = Number(job?.total) || 0;
  const succeeded = Number(job?.succeeded) || 0;
  const skipped = Number(job?.skipped) || 0;
  const failed = Number(job?.failed) || 0;
  return `<div class="icon-stats-grid icon-stats-4">
    <div class="icon-stat"><span>总计</span><strong>${total}</strong></div>
    <div class="icon-stat"><span>成功</span><strong>${succeeded}</strong></div>
    <div class="icon-stat"><span>跳过</span><strong>${skipped}</strong></div>
    <div class="icon-stat"><span>失败</span><strong>${failed}</strong></div>
  </div>`;
}

function renderRunningBody(job) {
  const total = Number(job?.total) || 0;
  const succeeded = Number(job?.succeeded) || 0;
  const skipped = Number(job?.skipped) || 0;
  const failed = Number(job?.failed) || 0;
  const done = Math.min(total, succeeded + skipped + failed);
  return `<p class="dialog-copy" role="status">正在补全图标（${done} / ${total}）… 可关闭窗口，稍后可再次打开查看进度。</p>
    <progress class="icon-job-progress" max="${Math.max(1, total)}" value="${done}"></progress>
    ${renderIconJobStats(job)}
    ${renderIconJobReasons(job?.reasons)}`;
}

async function openIconBackfill() {
  stopIconJobPolling();
  showNavigation(false);
  const token = ++iconJobToken;
  let activePreview = null;

  modal("补全图标", '<p class="dialog-copy" role="status">正在读取全库图标统计…</p>');

  async function finishJobView(job) {
    if (token !== iconJobToken || !dialog.open) return;
    if (job?.status === "completed" || job?.status === "interrupted") {
      if (!job.id || job.id !== lastReloadedIconJobId) {
        if (job.id) lastReloadedIconJobId = job.id;
        await reloadIconsView().catch(() => {});
      }
    }
    const freshPreview = await navAPI.iconJobPreview().catch(() => null);
    if (token !== iconJobToken || !dialog.open) return;
    renderState(job, freshPreview);
  }

  function schedulePoll() {
    clearTimeout(iconJobPollTimer);
    iconJobPollTimer = setTimeout(async () => {
      iconJobPollTimer = null;
      if (token !== iconJobToken || !dialog.open) return;
      try {
        const current = await navAPI.iconJobCurrent();
        if (token !== iconJobToken || !dialog.open) return;
        if (current?.status === "running") {
          const runningBody = form.querySelector("[data-icon-job-running]");
          if (runningBody) runningBody.innerHTML = renderRunningBody(current);
          else renderState(current, null);
          schedulePoll();
        } else {
          await finishJobView(current);
        }
      } catch (error) {
        if (token !== iconJobToken || !dialog.open) return;
        const errEl = get("form-error");
        if (errEl) {
          errEl.textContent = error.message;
          errEl.hidden = false;
        }
      }
    }, 400);
  }

  function renderState(job, preview, errorMessage = "") {
    if (token !== iconJobToken || !dialog.open) return;
    activePreview = preview;
    const status = job?.status || "idle";

    if (status === "running") {
      modal("补全图标", `<div class="icon-job-panel" data-icon-job-running>${renderRunningBody(job)}</div>`);
      schedulePoll();
      return;
    }

    const summary = status === "completed" || status === "interrupted"
      ? `<section class="icon-job-section" aria-label="最近一次补图结果">
          <h3 class="icon-section-title">${status === "completed" ? "最近一次补图已完成" : "上次补图已中断（已保存成功项）"}</h3>
          ${renderIconJobStats(job)}
          ${renderIconJobReasons(job?.reasons)}
        </section>`
      : "";

    const candidates = Number(preview?.candidates) || 0;
    const existing = Number(preview?.existing) || 0;
    const cleared = Number(preview?.cleared) || 0;
    const previewHtml = preview
      ? `<section class="icon-job-section" aria-label="全库图标预览">
          <h3 class="icon-section-title">全库预览</h3>
          <div class="icon-stats-grid icon-stats-3">
            <div class="icon-stat"><span>待补全</span><strong>${candidates}</strong></div>
            <div class="icon-stat"><span>已有图标</span><strong>${existing}</strong></div>
            <div class="icon-stat"><span>已清除</span><strong>${cleared}</strong></div>
          </div>
          <p class="dialog-copy">${candidates > 0
            ? "确认后实例将直连公网取图（目标站点可见实例 IP），跳过内网、已有图和已清除项。"
            : "当前没有待补全书签；内网或需登录站点可在编辑中手动上传。"}</p>
        </section>`
      : "";

    const canStart = Boolean(preview && candidates > 0);
    closeBookmarkPreview();
    form.innerHTML = `<div class="dialog-heading"><h2 id="dialog-title">补全图标</h2>
      <button class="icon-button" data-close type="button" aria-label="关闭">×</button></div>
      <div class="dialog-body"><div class="icon-job-panel">${summary}${previewHtml}</div>
      <p id="form-error" class="form-error" role="alert" ${errorMessage ? "" : "hidden"}>${escapeHtml(errorMessage)}</p></div>
      <div class="dialog-actions">
        <button class="secondary" type="button" data-icon-repreview>重新预览</button>
        <button class="secondary" data-close type="button">${canStart ? "取消" : "关闭"}</button>
        <button class="primary" type="submit" ${canStart ? "" : "disabled"}>开始补全</button>
      </div>`;

    form.querySelector("[data-icon-repreview]")?.addEventListener("click", async () => {
      if (form.dataset.busy) return;
      form.dataset.busy = "true";
      const repreviewBtn = form.querySelector("[data-icon-repreview]");
      const submitBtn = form.querySelector('[type="submit"]');
      if (repreviewBtn) repreviewBtn.disabled = true;
      if (submitBtn) submitBtn.disabled = true;
      try {
        const [latestJob, freshPreview] = await Promise.all([
          navAPI.iconJobCurrent(),
          navAPI.iconJobPreview(),
        ]);
        delete form.dataset.busy;
        renderState(latestJob, freshPreview);
      } catch (error) {
        delete form.dataset.busy;
        if (repreviewBtn) repreviewBtn.disabled = false;
        if (submitBtn) submitBtn.disabled = !canStart;
        const errEl = get("form-error");
        if (errEl) {
          errEl.textContent = error.message;
          errEl.hidden = false;
        }
      }
    });

    form.onsubmit = async (event) => {
      event.preventDefault();
      if (!activePreview || form.dataset.busy) return;
      get("form-error").hidden = true;
      form.dataset.busy = "true";
      const submitBtn = form.querySelector('[type="submit"]');
      const repreviewBtn = form.querySelector("[data-icon-repreview]");
      if (submitBtn) submitBtn.disabled = true;
      if (repreviewBtn) repreviewBtn.disabled = true;
      try {
        await sessionReady;
        const started = await navAPI.startIconJob(activePreview.digest);
        delete form.dataset.busy;
        if (token !== iconJobToken || !dialog.open) return;
        if (started?.status === "running") {
          renderState(started, null);
        } else {
          await finishJobView(started);
        }
      } catch (error) {
        delete form.dataset.busy;
        if (repreviewBtn) repreviewBtn.disabled = false;
        if (submitBtn) submitBtn.disabled = !canStart;
        const errEl = get("form-error");
        if (errEl) {
          errEl.textContent = error.status === 409
            ? (error.message || "候选书签已变化，请先点击「重新预览」后再确认。")
            : error.message;
          errEl.hidden = false;
        }
        if (error.status === 409) repreviewBtn?.focus();
      }
    };

    (form.querySelector('[type="submit"]:not(:disabled)') || form.querySelector("[data-icon-repreview]") || form.querySelector("[data-close]"))?.focus();
  }

  try {
    const [current, preview] = await Promise.all([
      navAPI.iconJobCurrent(),
      navAPI.iconJobPreview(),
    ]);
    if (token !== iconJobToken || !dialog.open) return;
    if ((current?.status === "completed" || current?.status === "interrupted") && current.id && current.id !== lastReloadedIconJobId) {
      lastReloadedIconJobId = current.id;
      reloadIconsView().catch(() => {});
    }
    renderState(current, preview);
  } catch (error) {
    if (token !== iconJobToken || !dialog.open) return;
    modal("补全图标", `<p class="form-error" role="alert">${escapeHtml(error.message)}</p>`);
  }
}

dialog.addEventListener("close", stopIconJobPolling);
