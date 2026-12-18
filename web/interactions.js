"use strict";

const bookmarkPreview = get("bookmark-preview");
const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)");
let previewCard;
let previewTimer;

function closeBookmarkPreview() {
  clearTimeout(previewTimer);
  previewCard?.querySelector(".tile-main").removeAttribute("aria-describedby");
  previewCard = undefined;
  bookmarkPreview.hidden = true;
}

function showBookmarkPreview(card) {
  if (!card.isConnected || selecting || dialog.open || !menu.hidden) return;
  const bookmark = findBookmark(card.dataset.bookmark);
  if (!bookmark) return;
  previewCard = card;
  bookmarkPreview.querySelector("strong").textContent = bookmark.title;
  bookmarkPreview.querySelector(".preview-url").textContent = bookmark.url;
  bookmarkPreview.querySelector(".preview-path").textContent = folderPath(bookmark.folder);
  const note = bookmarkPreview.querySelector(".preview-note");
  note.textContent = bookmark.note || "";
  note.hidden = !bookmark.note;
  bookmarkPreview.hidden = false;
  bookmarkPreview.scrollTop = 0;
  card.querySelector(".tile-main").setAttribute("aria-describedby", bookmarkPreview.id);

  const bounds = card.getBoundingClientRect();
  const padding = 12;
  const gap = 6;
  const below = bounds.bottom + gap;
  const above = bounds.top - bookmarkPreview.offsetHeight - gap;
  const limit = innerHeight - bookmarkPreview.offsetHeight - padding;
  const top = below <= limit || above < padding ? below : above;
  bookmarkPreview.style.top = Math.max(padding, Math.min(top, limit)) + "px";
  bookmarkPreview.style.left = Math.max(padding, Math.min(bounds.left, innerWidth - bookmarkPreview.offsetWidth - padding)) + "px";
}

view.addEventListener("pointerover", (event) => {
  const card = event.target.closest("[data-bookmark]");
  if (!card || event.pointerType === "touch" || card.contains(event.relatedTarget)) return;
  if (card === previewCard) {
    clearTimeout(previewTimer);
    return;
  }
  closeBookmarkPreview();
  previewTimer = setTimeout(() => showBookmarkPreview(card), 280);
});
view.addEventListener("pointerout", (event) => {
  const card = event.target.closest("[data-bookmark]");
  if (!card || card.contains(event.relatedTarget)) return;
  clearTimeout(previewTimer);
  previewTimer = setTimeout(closeBookmarkPreview, 180);
});
bookmarkPreview.addEventListener("pointerenter", () => clearTimeout(previewTimer));
bookmarkPreview.addEventListener("pointerleave", (event) => {
  if (!previewCard?.contains(event.relatedTarget)) closeBookmarkPreview();
});
view.addEventListener("focusin", (event) => {
  const link = event.target;
  if (!link.matches(".bookmark-tile .tile-main:focus-visible")) return;
  closeBookmarkPreview();
  showBookmarkPreview(link.closest("[data-bookmark]"));
});
view.addEventListener("focusout", (event) => {
  if (event.target.matches(".bookmark-tile .tile-main")) closeBookmarkPreview();
});
window.addEventListener("scroll", closeBookmarkPreview, { passive: true });
window.addEventListener("resize", closeBookmarkPreview);



function modal(title, content, submitLabel, submit) {
  const openedRevision = revision;
  closeBookmarkPreview();
  form.innerHTML = `<div class="dialog-heading"><h2 id="dialog-title">${escapeHtml(title)}</h2>
    <button class="icon-button" data-close type="button" aria-label="关闭">×</button></div>
    <div class="dialog-body">${content}<p id="form-error" class="form-error" role="alert" hidden></p></div>
    <div class="dialog-actions"><button class="secondary" data-close type="button">${submit ? "取消" : "关闭"}</button>
    ${submit ? `<button class="primary" type="submit">${escapeHtml(submitLabel)}</button>` : ""}</div>`;
  form.onsubmit = async (event) => {
    event.preventDefault();
    if (!submit || form.dataset.busy) return;
    get("form-error").hidden = true;
    form.dataset.busy = "true";
    const button = event.submitter || form.querySelector('[type="submit"]');
    button.disabled = true;
    try {
      if (openedRevision !== revision && ["保存书签", "保存文件夹", "移动", "确认删除", "确认清空", "开始导入"].includes(submitLabel)) throw new Error("收藏已更新，请重新打开并确认");
      const close = await submit(new FormData(form));
      if (close !== false) dialog.close();
    } catch (error) {
      const errorEl = get("form-error");
      errorEl.textContent = error.message;
      errorEl.hidden = false;
      errorEl.scrollIntoView?.({ block: "nearest" });
    } finally {
      delete form.dataset.busy;
      button.disabled = false;
    }
  };
  if (!dialog.open) dialog.showModal();
  (form.querySelector("[autofocus]") || form.querySelector("input, textarea, select") || form.querySelector("[data-close]"))?.focus();
}

function folderOptions(selectedId, { rootLabel = "未归类", excluded = new Set() } = {}) {
  return [`<option value="" ${selectedId ? "" : "selected"}>${rootLabel}</option>`,
    ...library.folders.filter(({ id }) => !excluded.has(id)).map(({ id }) =>
      `<option value="${id}" ${selectedId === id ? "selected" : ""}>${escapeHtml(folderPath(id))}</option>`),
  ].join("");
}

function createBookmark({ title, url, folder, note = "", icon = "" }) {
  const parsed = safeUrl(url);
  if (!parsed) throw new Error("请输入以 http:// 或 https:// 开头的有效网址。");
  return { id: crypto.randomUUID(), title: title.trim() || domain(parsed.href), url: parsed.href, folder, note, icon };
}



function openEditor(bookmark) {
  const active = currentPage();
  const editorRevision = revision;
  const origUrl = bookmark?.url || "";
  const origParsedUrl = safeUrl(origUrl);
  const origUrlHref = origParsedUrl?.href || origUrl.trim();
  const origIcon = bookmark?.icon || "";
  const hasEmbeddedIcon = hasEmbeddedBookmarkIcon(bookmark);
  const origRemoteIconUrl = hasEmbeddedIcon ? "" : origIcon.trim();
  const origRemoteIconUrlHref = origRemoteIconUrl ? (safeUrl(origRemoteIconUrl)?.href || origRemoteIconUrl) : "";
  let currentIconVersion = isSafeIconVersion(bookmark?.iconVersion) ? bookmark.iconVersion : "";
  let currentLocalSrc = localIconSrc(bookmark);
  let uploadedDataUrl = "";
  let uploadedFileName = "";
  let uploadReadToken = 0;
  let readingUploadFile = false;
  let refreshingIcon = false;
  let editorStale = false;
  let feedbackMessage = "";
  let feedbackIsError = false;
  let lastPreviewKey = "";

  const hasAnyIconInitially = Boolean(hasEmbeddedIcon || currentLocalSrc || origRemoteIconUrl);

  modal(bookmark ? "编辑书签" : "新增书签", `
    <label>网址<input name="url" type="text" inputmode="url" placeholder="https://example.com" value="${escapeHtml(origUrl)}" required autofocus></label>
    <div class="editor-row-2">
      <label>标题<input name="title" value="${escapeHtml(bookmark?.title || "")}" placeholder="留空使用域名"></label>
      <label>文件夹<select name="folder">${folderOptions(bookmark?.folder ?? (findFolder(active) ? active : ""))}</select></label>
    </div>
    <label>备注<textarea name="note" rows="2" placeholder="可选备注">${escapeHtml(bookmark?.note || "")}</textarea></label>
    <section class="editor-icon-panel" aria-label="网站图标">
      <div class="editor-icon-row">
        <div class="editor-icon-preview" id="editor-icon-preview"></div>
        <div class="editor-icon-main">
          <p class="editor-icon-status" id="editor-icon-status"></p>
          <div class="editor-icon-actions">
            ${bookmark && !hasEmbeddedIcon ? `<button class="secondary" type="button" id="editor-icon-refresh">${currentLocalSrc ? "刷新图标" : "获取图标"}</button>` : ""}
            <button class="secondary" type="button" id="editor-upload-trigger">上传图标</button>
            <input name="iconFile" id="editor-icon-file" class="sr-only" type="file" accept="image/png,image/jpeg,image/gif,image/webp,image/x-icon,.ico" tabindex="-1">
          </div>
        </div>
      </div>
      <div class="editor-upload-staged" id="editor-upload-staged" hidden>
        <span id="editor-upload-name"></span>
        <button class="secondary" type="button" id="editor-upload-cancel">取消上传</button>
      </div>
      <p id="editor-icon-feedback" class="dialog-copy editor-icon-feedback" role="status" hidden></p>
      <details class="editor-icon-more" id="editor-icon-more" ${origRemoteIconUrl ? "open" : ""}>
        <summary>图标网址与更多设置</summary>
        <div class="editor-icon-more-body">
          <label>网站图标网址<input name="icon" type="text" inputmode="url" value="${escapeHtml(origRemoteIconUrl)}" placeholder="${hasEmbeddedIcon ? "填写新网址可替换内嵌图标" : "留空按站点获取，或填写图片网址"}"></label>
          <fieldset class="icon-cross-origin" id="editor-cross-origin" hidden>
            <legend>网址已跨站变更，如何处理旧图标网址？</legend>
            <label class="check"><input type="radio" name="crossOriginIcon" value="keep"> 保留旧图标网址</label>
            <label class="check"><input type="radio" name="crossOriginIcon" value="clear"> 清除旧图标网址</label>
          </fieldset>
          <label class="check" id="editor-reset-icon-wrap"><input name="resetIcon" type="checkbox"> <span id="editor-reset-icon-label">${hasAnyIconInitially ? "清除图标并停用自动补图" : "停用自动补图（仅显示名称缩写）"}</span></label>
        </div>
      </details>
    </section>
    <div class="editor-meta-row">
      <label class="check"><input name="pinned" type="checkbox" ${library.pins.includes(bookmark?.id) ? "checked" : ""}> 置顶到首页</label>
      ${bookmark ? `<div class="editor-tools"><button class="secondary" data-command="copy" data-id="${bookmark.id}" type="button">复制网址</button>
      <button class="secondary" data-command="bookmark-up" data-id="${bookmark.id}" type="button">上移</button>
      <button class="secondary" data-command="bookmark-down" data-id="${bookmark.id}" type="button">下移</button>
      <button class="secondary danger" data-command="delete" data-id="${bookmark.id}" type="button">删除</button></div>` : ""}
    </div>`, "保存书签", async (data) => {
    if (readingUploadFile) throw new Error("正在读取上传图片，请稍候再保存。");
    if (editorStale || editorRevision !== revision) throw new Error("收藏已更新，请重新打开并确认");
    const rawUrl = String(data.get("url") ?? "");
    const parsedUrl = safeUrl(rawUrl);
    if (!parsedUrl) throw new Error("请输入以 http:// 或 https:// 开头的有效网址。");

    let iconValue = "";
    let iconAction;
    let keepIcon = false;

    if (uploadedDataUrl) {
      iconValue = uploadedDataUrl;
      iconAction = "upload";
    } else if (data.has("resetIcon")) {
      iconValue = "";
      iconAction = "clear";
    } else {
      const custom = String(data.get("icon") ?? "").trim();
      if (custom && !safeUrl(custom)) throw new Error("图标网址需要使用 HTTP 或 HTTPS。");
      const customHref = custom ? safeUrl(custom).href : "";
      if (!bookmark) {
        if (customHref) {
          iconValue = customHref;
          iconAction = "set";
        }
      } else if (!crossOriginBox.hidden) {
        const choice = data.get("crossOriginIcon");
        if (!choice) throw new Error("目标网址已更换站点，请先选择保留或清除旧图标网址。");
        if (choice === "clear") {
          iconValue = "";
          iconAction = "clear";
        } else {
          iconValue = origRemoteIconUrlHref;
          iconAction = "keep";
        }
      } else if (hasEmbeddedIcon) {
        if (customHref) {
          iconValue = customHref;
          iconAction = "set";
        } else {
          iconValue = "";
          iconAction = "keep";
          keepIcon = true;
        }
      } else if (customHref) {
        iconValue = customHref;
        iconAction = origRemoteIconUrl && customHref === origRemoteIconUrlHref ? "keep" : "set";
      } else {
        iconValue = "";
        iconAction = origRemoteIconUrl ? "clear" : "keep";
      }
    }

    const updated = createBookmark({
      title: String(data.get("title") ?? ""),
      url: parsedUrl.href,
      folder: String(data.get("folder") ?? ""),
      note: String(data.get("note") ?? "").trim(),
      icon: iconValue,
    });
    if (bookmark) updated.id = bookmark.id;
    const payload = {
      kind: bookmark ? "edit-bookmark" : "create-bookmark",
      item: updated,
      keepIcon,
      pinned: data.has("pinned"),
    };
    if (iconAction) payload.iconAction = iconAction;
    await sendCommand(payload, { expectedRevision: editorRevision, message: `已保存到${folderPath(updated.folder)}` });
  });

  const urlInput = form.elements.url;
  const titleInput = form.elements.title;
  const iconInput = form.elements.icon;
  const fileInput = form.elements.iconFile;
  const resetCheckbox = form.elements.resetIcon || null;
  const resetLabel = get("editor-reset-icon-label");
  const iconMore = get("editor-icon-more");
  const previewBox = get("editor-icon-preview");
  const statusEl = get("editor-icon-status");
  const feedbackEl = get("editor-icon-feedback");
  const refreshBtn = get("editor-icon-refresh");
  const uploadTrigger = get("editor-upload-trigger");
  const crossOriginBox = get("editor-cross-origin");
  const uploadStaged = get("editor-upload-staged");
  const uploadName = get("editor-upload-name");
  const uploadCancel = get("editor-upload-cancel");
  const submitBtn = form.querySelector('[type="submit"]');

  dialog.addEventListener("close", () => {
    uploadReadToken++;
    readingUploadFile = false;
  }, { once: true });

  previewBox.addEventListener("load", (event) => {
    if (event.target.matches?.(".site-favicon")) {
      event.target.parentElement?.classList.toggle("has-favicon", event.target.naturalWidth > 0);
    }
  }, true);
  previewBox.addEventListener("error", (event) => {
    if (event.target.matches?.(".site-favicon")) {
      event.target.parentElement?.classList.remove("has-favicon");
    }
  }, true);

  function hasUnsavedIconOrUrlChange() {
    if (!bookmark) return false;
    const parsedUrl = safeUrl(urlInput.value.trim());
    const urlChanged = !parsedUrl || parsedUrl.href !== origUrlHref;
    const rawIcon = iconInput.value.trim();
    const iconChanged = hasEmbeddedIcon
      ? rawIcon !== ""
      : (rawIcon ? (safeUrl(rawIcon)?.href || rawIcon) : "") !== origRemoteIconUrlHref;
    return urlChanged || iconChanged || Boolean(uploadedDataUrl) || readingUploadFile || Boolean(resetCheckbox?.checked);
  }

  function updateIconUI() {
    const clearing = Boolean(resetCheckbox?.checked);
    const hasUploadOrReading = Boolean(uploadedDataUrl) || readingUploadFile;
    iconInput.disabled = hasUploadOrReading || clearing;
    uploadTrigger.disabled = refreshingIcon || readingUploadFile || editorStale;
    if (submitBtn && !form.dataset.busy) {
      submitBtn.disabled = readingUploadFile || refreshingIcon;
    }

    uploadStaged.hidden = !hasUploadOrReading;
    if (readingUploadFile) {
      uploadName.textContent = "正在读取图片…";
    } else if (uploadedDataUrl) {
      uploadName.textContent = `${uploadedFileName}（保存后替换原图标）`;
    }

    if (resetLabel) {
      const hasAny = Boolean(hasEmbeddedIcon || currentLocalSrc || origRemoteIconUrl);
      resetLabel.textContent = hasAny ? "清除图标并停用自动补图" : "停用自动补图（仅显示名称缩写）";
    }

    const parsedUrl = safeUrl(urlInput.value.trim());
    const rawIcon = iconInput.value.trim();
    const currentIconNorm = rawIcon ? (safeUrl(rawIcon)?.href || rawIcon) : "";
    const crossOrigin = Boolean(
      bookmark && !hasEmbeddedIcon && origRemoteIconUrl &&
      parsedUrl && origParsedUrl && parsedUrl.origin !== origParsedUrl.origin &&
      !hasUploadOrReading && !clearing && currentIconNorm === origRemoteIconUrlHref
    );
    crossOriginBox.hidden = !crossOrigin;
    if (crossOrigin) iconMore.open = true;
    else {
      for (const radio of crossOriginBox.querySelectorAll('input[name="crossOriginIcon"]')) radio.checked = false;
    }

    const previewTitle = titleInput.value.trim() || domain(urlInput.value) || bookmark?.title || "?";
    const previewSrc = uploadedDataUrl ? uploadedDataUrl : (clearing ? "" : currentLocalSrc);
    const previewInitials = Array.from(previewTitle).slice(0, 2).join("").toUpperCase();
    const previewKey = `${previewInitials}\n${previewSrc}`;
    if (previewKey !== lastPreviewKey) {
      lastPreviewKey = previewKey;
      const img = previewSrc
        ? `<img class="site-favicon" src="${escapeHtml(previewSrc)}" alt="" decoding="async">`
        : "";
      previewBox.innerHTML = `<span class="site-badge" aria-hidden="true"><span class="site-badge-label">${escapeHtml(previewInitials)}</span>${img}</span>`;
    }

    if (readingUploadFile) {
      statusEl.textContent = "正在读取上传图片…";
    } else if (uploadedDataUrl) {
      statusEl.textContent = "已选新图片，保存后替换原图标";
    } else if (clearing) {
      statusEl.textContent = "保存后停用图标，显示名称缩写";
    } else if (hasEmbeddedIcon) {
      statusEl.textContent = "内嵌图标（不会被自动覆盖）";
    } else if (currentLocalSrc) {
      statusEl.textContent = "已缓存图标";
    } else if (bookmark) {
      statusEl.textContent = "名称缩写";
    } else {
      statusEl.textContent = "保存后尝试获取公网图标，也可上传";
    }

    const unsaved = hasUnsavedIconOrUrlChange();
    if (refreshBtn) {
      refreshBtn.disabled = refreshingIcon || readingUploadFile || editorStale || unsaved;
      refreshBtn.textContent = refreshingIcon ? "获取中…" : (currentLocalSrc ? "刷新图标" : "获取图标");
    }

    if (feedbackMessage) {
      feedbackEl.textContent = feedbackMessage;
      feedbackEl.classList.toggle("form-error", feedbackIsError);
      feedbackEl.setAttribute("role", feedbackIsError ? "alert" : "status");
      feedbackEl.hidden = false;
    } else if (refreshBtn && unsaved && !refreshingIcon && !readingUploadFile) {
      feedbackEl.textContent = "网址或图标已改动，请先保存后再获取。";
      feedbackEl.classList.remove("form-error");
      feedbackEl.setAttribute("role", "status");
      feedbackEl.hidden = false;
    } else {
      feedbackEl.hidden = true;
    }
  }

  urlInput.addEventListener("input", () => {
    if (!feedbackIsError) feedbackMessage = "";
    updateIconUI();
  });
  titleInput.addEventListener("input", updateIconUI);
  iconInput.addEventListener("input", () => {
    if (!feedbackIsError) feedbackMessage = "";
    updateIconUI();
  });

  uploadTrigger.addEventListener("click", () => {
    if (!uploadTrigger.disabled) fileInput.click();
  });

  fileInput.addEventListener("change", async () => {
    const file = fileInput.files?.[0];
    const readToken = ++uploadReadToken;
    feedbackMessage = "";
    feedbackIsError = false;
    uploadedDataUrl = "";
    uploadedFileName = "";
    if (!file) {
      readingUploadFile = false;
      updateIconUI();
      return;
    }
    readingUploadFile = true;
    updateIconUI();
    try {
      const dataUrl = await readIconUploadFile(file);
      if (readToken !== uploadReadToken || !dialog.open) return;
      uploadedDataUrl = dataUrl;
      uploadedFileName = file.name;
      if (resetCheckbox) resetCheckbox.checked = false;
    } catch (error) {
      if (readToken !== uploadReadToken || !dialog.open) return;
      fileInput.value = "";
      uploadedDataUrl = "";
      uploadedFileName = "";
      feedbackMessage = error.message;
      feedbackIsError = true;
    } finally {
      if (readToken === uploadReadToken && dialog.open) {
        readingUploadFile = false;
        updateIconUI();
      }
    }
  });

  uploadCancel.addEventListener("click", () => {
    uploadReadToken++;
    readingUploadFile = false;
    fileInput.value = "";
    uploadedDataUrl = "";
    uploadedFileName = "";
    feedbackMessage = "";
    feedbackIsError = false;
    updateIconUI();
    uploadTrigger.focus();
  });

  resetCheckbox?.addEventListener("change", () => {
    if (resetCheckbox.checked) {
      uploadReadToken++;
      readingUploadFile = false;
      fileInput.value = "";
      uploadedDataUrl = "";
      uploadedFileName = "";
    }
    feedbackMessage = "";
    feedbackIsError = false;
    updateIconUI();
  });

  refreshBtn?.addEventListener("click", async () => {
    if (refreshingIcon || readingUploadFile || editorStale || form.dataset.busy || hasUnsavedIconOrUrlChange()) return;
    refreshingIcon = true;
    form.dataset.busy = "true";
    if (submitBtn) submitBtn.disabled = true;
    feedbackMessage = "";
    feedbackIsError = false;
    updateIconUI();
    try {
      await sessionReady;
      const result = await navAPI.refreshIcon(bookmark.id, editorRevision);
      if (!isSafeIconVersion(result?.iconVersion)) throw new Error("服务端返回了无效的图标版本");
      currentIconVersion = result.iconVersion;
      currentLocalSrc = localIconSrc({ id: bookmark.id, iconVersion: currentIconVersion });
      feedbackMessage = "图标已更新";
      feedbackIsError = false;
      await reloadIconsView();
      if (revision !== editorRevision) {
        editorStale = true;
        feedbackMessage = "图标已更新，但收藏已在其他位置修改，请重新打开编辑后再保存";
        feedbackIsError = true;
      }
    } catch (error) {
      feedbackMessage = error.message || "获取图标失败，已保留原图标";
      feedbackIsError = true;
      if (error.status === 409) {
        editorStale = true;
        feedbackMessage = error.message || "收藏已在其他位置更新，请关闭并重新打开编辑窗口";
        await reloadIconsView().catch(() => {});
      }
    } finally {
      refreshingIcon = false;
      delete form.dataset.busy;
      if (submitBtn) submitBtn.disabled = readingUploadFile;
      updateIconUI();
    }
  });

  updateIconUI();
}

function openFolderEditor(folder, parent = "") {
  const excluded = folder ? folderContents(folder.id) : new Set();
  modal(folder ? "编辑文件夹" : "新建文件夹", `
    <label>文件夹名称<input name="name" value="${escapeHtml(folder?.name || "")}" maxlength="100" required autofocus></label>
    <label>Emoji 图标<input name="emoji" value="${escapeHtml(folder?.emoji || "")}" placeholder="例如 📚，留空用默认图标" maxlength="24" list="folder-emojis"></label>
    <datalist id="folder-emojis"><option value="📚"><option value="💼"><option value="🛠️"><option value="📌"><option value="🎨"><option value="🏠"></datalist>
    <label>所属文件夹<select name="parent">${folderOptions(folder?.parent ?? parent, { rootLabel: "根目录", excluded })}</select></label>`, "保存文件夹", async (data) => {
    const name = data.get("name").trim();
    const target = data.get("parent");
    if (!name) throw new Error("请输入文件夹名称。");
    if (excluded.has(target)) throw new Error("不能把文件夹移入自身或子文件夹。");
    const updated = { id: folder?.id || crypto.randomUUID(), name, emoji: data.get("emoji").trim(), parent: target };
    await sendCommand({kind: folder ? "edit-folder" : "create-folder", folder: updated},
      {foldersChanged: true, message: folder ? "文件夹已更新" : "已新建文件夹"});
    setCollapsed(library.collapsed.filter(id => id !== target));

    navigate(updated.id);
  });
}

function confirmRemove(bookmarkIds, folder) {
  const descendants = folder ? folderContents(folder.id) : new Set();
  const ids = [...bookmarkIds];
  const confirmedRevision = revision;
  const deletingCurrent = folder && descendants.has(currentPage());
  const message = folder
    ? `将删除「${folder.name}」、${descendants.size - 1} 个子文件夹和 ${pageData.counts[folder.id] || 0} 条书签。`
    : `将删除 ${ids.length} 条书签。`;
  modal(folder ? "删除文件夹" : "删除书签", `<p class="dialog-copy">${escapeHtml(message)}</p>`, "确认删除", async () => {
    if (revision !== confirmedRevision) throw new Error("收藏已更新，请重新确认要删除的内容");
    await writeChange(() => navAPI.deleteItems(confirmedRevision, ids, folder?.id || ""), {foldersChanged: Boolean(folder), message:"已删除"});
    setCollapsed(library.collapsed.filter(id => !descendants.has(id)));
    resetSelection();
    if (deletingCurrent && currentPage() === "home") navigate(findFolder(folder.parent) ? folder.parent : "all");
    else render();
  });
}

function moveBookmarks(ids) {
  const moving = [...ids];
  modal("移动书签", `<label>目标文件夹<select name="folder">${folderOptions("")}</select></label>`, "移动", async data => {
    const parent = data.get("folder");
    await sendCommand({kind:"move", ids:moving, parent}, {preview:() => {
      const changed = new Set(moving);
      const rows = library.bookmarks.map(b => changed.has(b.id) ? {...b,folder:parent} : b);
      const scoped = !search.value.trim() && !["all","home"].includes(currentPage());
      const visible = scoped ? rows.filter(b => b.folder === (currentPage() === "inbox" ? "" : currentPage())) : rows;
      previewOrder({...pageData, bookmarks:visible});
    }, message:`已移动到${folderPath(parent)}`});
    resetSelection();
    render();
  });
}


async function copyUrls(ids) {
  requireView();
  const version = revision;
  const list = [...ids];
  let urls = list.map(id => selectedUrls.get(id) || findBookmark(id)?.url);
  if (urls.some(url => !url)) {
    await sessionReady;
    try { urls = await navAPI.urls(version, list); }
    catch (error) { if (error.status === 409) await refreshLibrary(); throw error; }
  }
  const text = urls.join("\n");
  try {
    await navigator.clipboard.writeText(text);
    showToast(`已复制 ${ids.size} 条链接`);
  } catch {
    modal("复制链接", `<label>选中的网址<textarea rows="5" readonly autofocus>${escapeHtml(text)}</textarea></label>`);
    form.querySelector("textarea").select();
  }
}

function navigate(id) {
  search.value = "";
  resetSelection();
  activeSuggestion = -1;
  showSuggestions = false;
  if (location.hash === "#" + id) loadView().catch(viewError);
  else location.hash = id;
}

function showNavigation(open) {
  sidebar.classList.toggle("is-open", open);
  get("scrim").hidden = !open;
  get("toggle-nav").setAttribute("aria-expanded", String(open));
  if (open) sidebar.querySelector("a").focus();
}

function setupSidebarResize() {
  const handle = get("sidebar-resizer");
  const app = handle.parentElement;
  const preferenceKey = "navbargo-sidebar-width";
  const layout = getComputedStyle(app);
  const minimum = parseFloat(layout.getPropertyValue("--sidebar-min-width"));
  const maximum = parseFloat(layout.getPropertyValue("--sidebar-max-width"));
  const viewportLimit = parseFloat(layout.getPropertyValue("--sidebar-max-viewport")) / 100;
  const widthLimit = () => Math.floor(Math.min(maximum, innerWidth * viewportLimit));
  let preferred;
  let drag;

  function updateRange() {
    handle.setAttribute("aria-valuemin", String(minimum));
    handle.setAttribute("aria-valuemax", String(widthLimit()));
    handle.setAttribute("aria-valuenow", String(sidebar.offsetWidth));
  }

  function applyWidth(width) {
    if (width === undefined) app.style.removeProperty("--sidebar-user-width");
    else app.style.setProperty("--sidebar-user-width", width + "px");
    updateRange();
  }

  function rememberWidth(width) {
    preferred = width;
    applyWidth(width);
    try {
      if (width === undefined) localStorage.removeItem(preferenceKey);
      else localStorage.setItem(preferenceKey, String(width));
    } catch {
      // The width can still change for the current session.
    }
  }

  const clampWidth = (width) => Math.max(minimum, Math.min(widthLimit(), Math.round(width)));
  try {
    const saved = Number(localStorage.getItem(preferenceKey));
    if (saved >= minimum && saved <= maximum) preferred = saved;
  } catch {
    // Use the default when storage is unavailable.
  }
  applyWidth(preferred);

  handle.addEventListener("pointerdown", (event) => {
    if (!event.isPrimary || event.button !== 0) return;
    drag = { pointerId: event.pointerId, start: event.clientX, width: sidebar.offsetWidth };
    closeBookmarkPreview();
    handle.setPointerCapture(event.pointerId);
    app.classList.add("is-resizing");
  });
  handle.addEventListener("pointermove", (event) => {
    if (event.pointerId !== drag?.pointerId) return;
    applyWidth(clampWidth(drag.width + event.clientX - drag.start));
  });
  handle.addEventListener("pointerup", (event) => {
    if (event.pointerId !== drag?.pointerId) return;
    const width = event.clientX === drag.start ? preferred : clampWidth(drag.width + event.clientX - drag.start);
    drag = undefined;
    app.classList.remove("is-resizing");
    rememberWidth(width);
  });
  handle.addEventListener("lostpointercapture", () => {
    if (!drag) return;
    drag = undefined;
    app.classList.remove("is-resizing");
    applyWidth(preferred);
  });
  handle.addEventListener("dblclick", () => rememberWidth(undefined));
  handle.addEventListener("keydown", (event) => {
    const adjustments = { ArrowLeft: sidebar.offsetWidth - 16, ArrowRight: sidebar.offsetWidth + 16, Home: minimum, End: widthLimit() };
    if (!Object.hasOwn(adjustments, event.key)) return;
    event.preventDefault();
    rememberWidth(clampWidth(adjustments[event.key]));
  });
  window.addEventListener("resize", updateRange);
}

let menuOpener;

function popup(event, actions) {
  closeBookmarkPreview();
  menuOpener = event.target.closest("button, a");
  menu.innerHTML = actions.map(([command, label, id]) => `<button type="button" data-command="${command}" data-id="${id}">${escapeHtml(label)}</button>`).join("");
  menu.hidden = false;
  const rect = event.target.getBoundingClientRect();
  const point = event.type === "contextmenu" ? { x: event.clientX, y: event.clientY } : { x: rect.left, y: rect.bottom };
  menu.style.left = Math.max(4, Math.min(point.x, innerWidth - menu.offsetWidth - 6)) + "px";
  menu.style.top = Math.max(4, Math.min(point.y, innerHeight - menu.offsetHeight - 6)) + "px";
  menu.querySelector("button").focus();
}

function folderMenu(event, folder) {
  popup(event, [
    ["folder-child", "新建子文件夹", folder.id], ["folder-edit", "重命名或换图标", folder.id],
    ["folder-up", "上移", folder.id], ["folder-down", "下移", folder.id],
    ["folder-delete", "删除文件夹", folder.id],
  ]);
}

function bookmarkMenu(event, bookmark, home) {
  popup(event, [
    ["edit", "编辑书签", bookmark.id], ["note", bookmark.note ? "查看备注" : "添加备注", bookmark.id],
    ["copy", "复制网址", bookmark.id], [home ? "pin-up" : "bookmark-up", "上移", bookmark.id],
    [home ? "pin-down" : "bookmark-down", "下移", bookmark.id],
    ...(home ? [["unpin", "取消置顶", bookmark.id]] : []), ["delete", "删除", bookmark.id],
  ]);
}

function toggleSelected(id) {
  if (selected.has(id)) { selected.delete(id); selectedUrls.delete(id); }
  else { selected.add(id); selectedUrls.set(id, findBookmark(id).url); }
  const input = view.querySelector(`[data-select="${id}"]`);
  if (input) {
    const chosen = selected.has(id);
    input.checked = chosen;
    input.closest("[data-bookmark]").classList.toggle("is-selected", chosen);
    const bar = view.querySelector(".batch-bar");
    bar.querySelector("[aria-live]").textContent = `已选 ${selected.size}`;
    bar.querySelector('[data-command="select-all"]').textContent = selected.size === pageData.bookmarkCount ? "取消全选" : "全选";
    for (const button of bar.querySelectorAll('[data-command^="batch-"]')) button.disabled = !selected.size;
    lastMarkup.delete(view);
  } else render();
  view.querySelector(`[data-select="${id}"]`)?.focus({ preventScroll: true });
}

function goSuggestion(index) {
  const result = matches[index];
  if (!result) return;
  if (result.type === "folder") navigate(result.item.id);
  else {
    showSuggestions = false;
    renderSuggestions();
    window.open(result.item.url, "_blank", "noopener,noreferrer");
  }
}

function showPreviewNote(bookmark) {
  if (!bookmark.note) {
    openEditor(bookmark);
    form.querySelector("[name=note]").focus();
    return;
  }
  modal(bookmark.title, `<p class="note-preview">${escapeHtml(bookmark.note)}</p>
    <button class="secondary" data-command="edit" data-id="${bookmark.id}" type="button">编辑备注</button>`);
}

function importedLibrary(tree, overwrite) {
  const folders = [];
  const bookmarks = [];
  let skipped = 0;
  function collect(node, parent) {
    const addresses = new Set(bookmarks.filter((item) => item.folder === parent).map(({ url }) => safeUrl(url)?.href));
    for (const entry of node.bookmarks) {
      const url = safeUrl(entry.url);
      if (!url || addresses.has(url.href)) {
        skipped++;
        continue;
      }
      addresses.add(url.href);
      bookmarks.push(createBookmark({
        title: entry.title || "", url: url.href, folder: parent, note: entry.note, icon: safeIcon(entry.icon),
      }));
    }
    for (const entry of node.folders) {
      const existing = !overwrite && folders.find((folder) => folder.parent === parent && folder.name === entry.name);
      if (existing) {
        collect(entry, existing.id);
        continue;
      }
      const folder = { id: crypto.randomUUID(), name: entry.name, emoji: entry.emoji, parent };
      folders.push(folder);
      collect(entry, folder.id);
    }
  }
  collect(tree, "");
  return {folders, bookmarks, skipped};
}

function downloadBookmarks(display) {
  const link = document.createElement("a");
  link.href = "/api/library/export?format=" + (display ? "display" : "standard");
  link.download = "";
  link.click();
}

function clearLibrary() {
  modal("清空当前收藏", `<p class="dialog-copy">将删除服务端的 ${library.folders.length} 个文件夹和 ${pageData.total} 条书签，同时清空备注和置顶。</p>`, "确认清空", async () => {
    await sendCommand({kind:"clear"}, {foldersChanged:true});
    setCollapsed([]);
    navigate("all");
    showToast("当前收藏已清空，可以重新导入书签。");
  });
}

function openTransfer() {
  const appendHint = "直接追加到根目录。同一位置的同名目录会合并，已收录的网址会跳过。";
  modal("导入 / 导出书签", `
    <label>导入书签 HTML<input name="file" type="file" accept=".html,.htm,text/html" required></label>
    <p class="dialog-copy">支持标准浏览器书签文件和旧版导航栏展示页。</p>
    <fieldset class="import-modes" aria-describedby="import-mode-note"><legend>导入方式</legend>
      <label class="check"><input type="radio" name="importMode" value="append" checked> 追加到现有收藏</label>
      <label class="check"><input type="radio" name="importMode" value="overwrite"> 覆盖全部收藏</label>
      <p id="import-mode-note" class="dialog-copy">${appendHint}</p>
    </fieldset>
    <div class="editor-tools"><button class="secondary" data-command="export-standard" type="button">导出标准 HTML</button>
    <button class="secondary" data-command="export-display" type="button">导出展示页</button>
    <button class="secondary danger" data-command="clear-library" type="button">清空当前收藏</button></div>`, "开始导入", async (data) => {
    const file = data.get("file");
    if (!file.size) throw new Error("请选择书签 HTML 文件。");
    if (file.size > 12 * 1024 * 1024) throw new Error("书签 HTML 不能超过 12 MiB。");
    const overwrite = data.get("importMode") === "overwrite";
    const result = importedLibrary(readBookmarkHtml(await file.text()), overwrite);
    if (overwrite && !result.folders.length && !result.bookmarks.length) throw new Error("该文件中没有可导入的内容，已保留现有收藏。");
    const existingIds = new Set(library.folders.map(f => f.id));
    const saved = await writeChange(revision => navAPI.importItems({revision, overwrite, folders:result.folders, bookmarks:result.bookmarks}), {foldersChanged:true});
    const nested = library.folders.filter(f => (overwrite || !existingIds.has(f.id)) && findFolder(f.parent)?.parent);
    setCollapsed([...new Set([...(overwrite ? [] : library.collapsed), ...nested.map(f => f.id)])]);

    navigate("all");
    showToast(`已导入 ${saved.folders} 个文件夹、${saved.bookmarks} 条书签，跳过 ${result.skipped + saved.skipped} 条`);
  });
  form.querySelector(".import-modes").addEventListener("change", (event) => {
    const overwrite = event.target.value === "overwrite";
    get("import-mode-note").textContent = overwrite ? "将替换全部文件夹和书签，并清空当前置顶。" : appendHint;
    form.querySelector('[type="submit"]').textContent = overwrite ? "覆盖并导入" : "开始导入";
  });
}

function askExtension(action, origin, { token, timeout = 9000 } = {}) {
  return new Promise((resolve, reject) => {
    const id = crypto.randomUUID();
    function finish() {
      clearTimeout(timer);
      window.removeEventListener("message", receive);
    }
    function receive(event) {
      const reply = event.data;
      if (event.source !== window || event.origin !== origin ||
          reply?.from !== "navbargo-extension" || reply.id !== id) return;
      finish();
      if (reply.error) reject(new Error(reply.error));
      else resolve(reply.state);
    }
    const timer = setTimeout(() => {
      finish();
      reject(new Error("扩展未响应，请确认扩展已更新并刷新网页。"));
    }, timeout);
    window.addEventListener("message", receive);
    window.postMessage({ from: "navbargo-web", id, action, origin, token }, origin);
  });
}

function syncExtensionFolders() {
  const origin = navAPI.extensionOrigin();
  if (location.protocol === "https:" && location.origin === origin) {
    void askExtension("sync-folders", origin, { timeout: 1000 }).catch(() => {});
  }
}

async function openExtensionAccess() {
  const origin = navAPI.extensionOrigin() || location.origin;
  const onPublicPage = location.protocol === "https:" && location.origin === origin;
  const [keys, extension] = await Promise.all([
    navAPI.keys(),
    onPublicPage ? askExtension("detect", origin, { timeout: 900 }).catch(() => null) : null,
  ]);
  const connected = extension === "ready";
  const existing = keys.map((key) => `<div class="section-head">
    <span>${escapeHtml(key.name)}</span><button class="secondary danger" type="button" data-command="revoke-key" data-id="${escapeHtml(key.id)}">撤销</button>
  </div>`).join("");
  const note = onPublicPage ? "未检测到可一键授权的扩展。若直接加载源码目录，请先在扩展面板启用此实例的一键授权，再刷新网页。也可以生成授权码手动填写。" : "请在 HTTPS 实例中打开扩展授权，或生成授权码手动填写。";
  modal("浏览器扩展授权", `<p id="browser-authorization" class="dialog-copy" role="status">${connected ? "正在检查当前浏览器的授权…" : note}</p>
    <a class="section-link" href="/api/extension/package" download>下载扩展包</a>
    ${existing}<label>扩展名称<input name="name" maxlength="60" value="${connected ? "此浏览器" : ""}" placeholder="例如 家里的 Chrome" required></label>
    ${connected ? '<label class="check"><input name="manual" type="checkbox">手动复制授权码</label>' : ""}`,
  connected ? "一键授权此浏览器" : "生成授权码", async (data) => {
    const key = await navAPI.issueKey(data.get("name"));
    let manualNote = "";
    if (connected && !data.has("manual")) {
      try {
        if (await askExtension("authorize", origin, { token: key.token }) !== "authorized") {
          throw new Error("扩展没有确认授权。");
        }
        showToast("当前浏览器已授权");
        return;
      } catch (error) {
        manualNote = `<p class="dialog-copy" role="status">${escapeHtml(error.message)} 也可以把下方信息手动填入扩展。</p>`;
      }
    }
    modal("复制授权码", `${manualNote}<label>实例地址<input value="${escapeHtml(origin)}" readonly></label>
      <label>授权码<textarea rows="2" readonly autofocus>${escapeHtml(key.token)}</textarea></label>`);
    form.querySelector("textarea").select();
    return false;
  });
  if (connected) {
    const manual = form.elements.manual;
    const submit = form.querySelector('button[type="submit"]');
    manual.addEventListener("change", () => { submit.textContent = manual.checked ? "生成授权码" : "一键授权此浏览器"; });
    const status = get("browser-authorization");
    const states = {
      unconfigured: "当前浏览器未授权",
      authorized: "当前浏览器已授权",
      expired: "当前浏览器的授权已失效",
      unverified: "暂时无法验证当前浏览器的授权",
    };
    void askExtension("status", origin).then(
      (state) => { status.textContent = states[state] || states.unverified; },
      () => { status.textContent = states.unverified; },
    );
  }
}

function insertRelative(items, item, targetId, after, key = (entry) => entry.id) {
  const next = items.filter((previous) => key(previous) !== key(item));
  const index = next.findIndex((previous) => key(previous) === targetId);
  next.splice(index < 0 ? next.length : index + Number(after), 0, item);
  return next;
}

function previewOrder(state, move) {
  const positions = new Map();
  if (move?.pins && !reducedMotion.matches) {
    for (const tile of view.querySelectorAll('[data-order-scope="pins"]')) positions.set(tile, tile.getBoundingClientRect());
  }
  displayed(state);
  if (move && !search.value.trim()) {
    const tile = view.querySelector(`[data-bookmark="${move.id}"]`);
    const anchor = view.querySelector(`[data-bookmark="${move.targetId}"]`);
    if (move.after) anchor.after(tile);
    else anchor.before(tile);
    lastMarkup.delete(view);
    menu.hidden = true;
    closeBookmarkPreview();
  } else render();
  for (const [tile, before] of positions) {
    const after = tile.getBoundingClientRect();
    const dx = before.left - after.left, dy = before.top - after.top;
    if (dx || dy) tile.animate([{transform:`translate(${dx}px,${dy}px)`},{transform:"none"}],{duration:180,easing:"ease-out"});
  }
}

function reorderBookmark(id, targetId, scope, after) {
  if (id === targetId) return;
  const pins = scope === "pins";
  const item = findBookmark(id);
  if (!pins && item.folder !== findBookmark(targetId).folder) throw new Error("书签可以在同一文件夹内拖动排序。跨目录移动可使用编辑或多选。");
  const state = {...pageData};
  if (pins) state.pins = insertRelative(library.pins, id, targetId, after, entry => entry);
  else state.bookmarks = insertRelative(library.bookmarks, item, targetId, after);
  return sendCommand({kind:pins ? "order-pin" : "order-bookmark", id, anchor:targetId, position:after ? "after" : "before"},
    {preview:()=>previewOrder(state,{id,targetId,after,pins}), reload:!pins && (currentPage()==="all" || Boolean(search.value.trim())),
     message:pins ? "常用顺序已更新" : "书签顺序已更新"});
}

function reorderFolder(id, targetId, position) {
  const item = findFolder(id), target = findFolder(targetId);
  if (!target || id === targetId) return;
  const parent = position === "inside" ? targetId : target.parent;
  if (folderContents(id).has(parent)) throw new Error("不能把文件夹移入自身或子文件夹。");
  const anchor = position === "inside" ? "" : targetId;
  const folders = insertRelative(library.folders, {...item,parent}, anchor, position === "after");
  const counts = {...pageData.counts};
  const amount = counts[id] || 0;
  for (let p = item.parent; p; p = findFolder(p).parent) counts[p] = (counts[p] || 0) - amount;
  for (let p = parent; p; p = findFolder(p).parent) counts[p] = (counts[p] || 0) + amount;
  return sendCommand({kind:"order-folder",id,parent,anchor,position:anchor ? position : "append"}, {
    preview:() => {
      setCollapsed(library.collapsed.filter(entry => entry !== parent));
      previewOrder({...pageData, folders, counts});
    }, reload:Boolean(search.value.trim()), foldersChanged:true, message:"文件夹顺序已更新"
  });
}

function stepOrder(id, scope, delta) {
  let siblings;
  if (scope === "pins") siblings = library.pins;
  else if (scope === "folder") siblings = (childrenByParent.get(findFolder(id).parent) || []).map(f => f.id);
  else if (currentPage() !== "all" && currentPage() !== "home" && !search.value.trim()) siblings = library.bookmarks.map(b => b.id);
  const target = siblings?.[siblings.indexOf(id) + delta];
  if (target) {
    if (scope === "folder") return reorderFolder(id,target,delta > 0 ? "after" : "before");
    return reorderBookmark(id,target,scope,delta > 0);
  }
  if (scope === "library") return sendCommand({kind:"order-bookmark", id, position:delta > 0 ? "down" : "up"}, {message:"书签顺序已更新"});
  showToast("已经在这个列表的边缘");
}
let dragged;

function dragDestination(event) {
  if (!dragged) return null;
  if (dragged.kind === "folder") {
    const row = event.target.closest("[data-folder-row]");
    if (!row || row.dataset.folderRow === dragged.id) return null;
    const rect = row.getBoundingClientRect();
    const ratio = (event.clientY - rect.top) / rect.height;
    return { node: row, id: row.dataset.folderRow, position: ratio < 0.25 ? "before" : ratio > 0.75 ? "after" : "inside" };
  }
  const tile = event.target.closest("[data-bookmark]");
  if (!tile || tile.dataset.bookmark === dragged.id || tile.dataset.orderScope !== dragged.scope) return null;
  const rect = tile.getBoundingClientRect();
  const singleColumn = tile.parentElement.clientWidth === tile.offsetWidth;
  const before = singleColumn ? event.clientY < rect.top + rect.height / 2 : event.clientX < rect.left + rect.width / 2;
  return { node: tile, id: tile.dataset.bookmark, position: before ? "before" : "after" };
}

function clearDropIndicator() {
  document.querySelector("[data-drop-position]")?.removeAttribute("data-drop-position");
}

document.addEventListener("dragstart", (event) => {
  closeBookmarkPreview();
  const row = event.target.closest("[data-folder-row]");
  const tile = event.target.closest("[data-bookmark]");
  if (row) dragged = { kind: "folder", id: row.dataset.folderRow };
  else if (tile && !selecting && event.target.matches("a.tile-main")) {
    dragged = { kind: "bookmark", id: tile.dataset.bookmark, scope: tile.dataset.orderScope };
  }
  if (!dragged) return;
  if (dragged.scope === "pins") tile.parentElement.classList.add("is-dragging");
  event.dataTransfer.effectAllowed = "move";
  event.dataTransfer.setData("text/plain", dragged.id);
});

function highlightDropTarget(event) {
  const destination = dragDestination(event);
  clearDropIndicator();
  if (!destination) return;
  event.preventDefault();
  event.dataTransfer.dropEffect = "move";
  destination.node.dataset.dropPosition = destination.position;
}

document.addEventListener("dragenter", highlightDropTarget);
document.addEventListener("dragover", highlightDropTarget);

document.addEventListener("drop", async (event) => {
  const destination = dragDestination(event);
  clearDropIndicator();
  if (!destination) return;
  event.preventDefault();
  const source = dragged;
  view.querySelector(".is-dragging")?.classList.remove("is-dragging");
  dragged = undefined;
  try {
    if (source.kind === "folder") await reorderFolder(source.id, destination.id, destination.position);
    else await reorderBookmark(source.id, destination.id, source.scope, destination.position === "after");
  } catch (error) {
    showToast(error.message);
  }
});

document.addEventListener("dragend", () => {
  view.querySelector(".is-dragging")?.classList.remove("is-dragging");
  dragged = undefined;
  clearDropIndicator();
});

const actions = {
  unpin: id => sendCommand({kind:"unpin", id}, {message:"已取消置顶，书签仍在收藏夹"}),
  edit: (id) => openEditor(findBookmark(id)),
  note: (id) => showPreviewNote(findBookmark(id)),
  copy: (id) => copyUrls(new Set([id])),
  delete: (id) => confirmRemove([id]),
  "folder-child": (id) => openFolderEditor(null, id),
  "folder-edit": (id) => openFolderEditor(findFolder(id)),
  "folder-delete": (id) => confirmRemove([], findFolder(id)),
  "folder-up": (id) => stepOrder(id, "folder", -1),
  "folder-down": (id) => stepOrder(id, "folder", 1),
  "pin-up": (id) => stepOrder(id, "pins", -1),
  "pin-down": (id) => stepOrder(id, "pins", 1),
  "bookmark-up": (id) => stepOrder(id, "library", -1),
  "bookmark-down": (id) => stepOrder(id, "library", 1),
  "batch-move": () => moveBookmarks(selected),
  "batch-copy": () => copyUrls(selected),
  "batch-delete": () => confirmRemove([...selected]),
  "select-mode": () => {
    selecting = !selecting;
    selected.clear();
    render();
  },
  "select-all": async () => {
    requireView();
    if (selected.size === pageData.bookmarkCount) { selected.clear(); selectedUrls.clear(); }
    else {
      const params = routeParams();
      params.set("revision", String(revision));
      params.set("select", "1");
      const version = revision, key = loadedKey;
      let items;
      try { items = await navAPI.selection(params); }
      catch (error) { if (error.status === 409) await refreshLibrary(); throw error; }
      if (key !== loadedKey || revision !== version || !selecting) return;
      selected.clear(); selectedUrls.clear();
      for (const id of items) selected.add(id);
    }
    render();
  },
  "previous-page": () => loadView({offset:Math.max(0,pageData.offset-pageSize),guarded:true}),
  "next-page": () => loadView({offset:pageData.offset+pageSize,guarded:true}),
  "export-standard": () => downloadBookmarks(false),
  "export-display": () => downloadBookmarks(true),
  "clear-library": clearLibrary,
  "revoke-key": async (id) => {
    await navAPI.revokeKey(id);
    await openExtensionAccess();
    showToast("扩展授权已撤销");
  },
};

document.addEventListener("click", async (event) => {
  const target = event.target;
  if (!target.closest(".search-wrap")) {
    showSuggestions = false;
    renderSuggestions();
  }
  if (!target.closest("#card-menu,[data-folder-menu]")) menu.hidden = true;

  const command = target.closest("[data-command]");
  const edit = target.closest("[data-edit]");
  const pinMenu = target.closest("[data-pin-menu]");
  const folderTrigger = target.closest("[data-folder-menu]");
  const folderToggle = target.closest("[data-toggle-folder]");
  const cardLink = target.closest(".bookmark-tile .tile-main");
  const suggestion = target.closest("[data-suggestion]");
  try {
    if (command) {
      menu.hidden = true;
      await actions[command.dataset.command](command.dataset.id);
      if (command.dataset.command === "pin-up" || command.dataset.command === "pin-down") {
        view.querySelector(`[data-pin-menu="${command.dataset.id}"]`)?.focus({ preventScroll: true });
      }
    } else if (edit) openEditor(findBookmark(edit.dataset.edit));
    else if (pinMenu) bookmarkMenu(event, findBookmark(pinMenu.dataset.pinMenu), true);
    else if (folderTrigger) folderMenu(event, findFolder(folderTrigger.dataset.folderMenu));
    else if (folderToggle) {
      const id = folderToggle.dataset.toggleFolder;
      const collapsed = library.collapsed.includes(id) ? library.collapsed.filter((item) => item !== id) : [...library.collapsed, id];
      setCollapsed(collapsed);
      const row = folderToggle.closest("[data-folder-row]");
      const depth = Number(row.dataset.depth);
      const open = !collapsed.includes(id);
      folderToggle.setAttribute("aria-expanded", String(open));
      folderToggle.setAttribute("aria-label", (open ? "收起 " : "展开 ") + findFolder(id).name);
      if (open) row.insertAdjacentHTML("afterend", sidebarTree(id, search.value.trim() ? "" : currentPage(), depth+1));
      else {
        let sibling = row.nextElementSibling;
        while (sibling && Number(sibling.dataset.depth) > depth) {
          const next = sibling.nextElementSibling;
          sibling.remove();
          sibling = next;
        }
      }
      lastMarkup.delete(get("folder-nav"));
      const toggle = sidebar.querySelector(`[data-toggle-folder="${id}"]`);
      toggle?.focus({ preventScroll: true });
      if (toggle && !reducedMotion.matches) {
        const opening = toggle.getAttribute("aria-expanded") === "true";
        toggle.querySelector(".chevron").animate([
          { transform: opening ? "rotate(45deg)" : "rotate(135deg)" },
          { transform: opening ? "rotate(135deg)" : "rotate(45deg)" },
        ], { duration: 140, easing: "ease-out" });
      }
    } else if (suggestion) goSuggestion(Number(suggestion.dataset.suggestion));
    else if (cardLink && (currentPage() !== "home" || search.value.trim()) && (selecting || event.ctrlKey || event.metaKey)) {
      event.preventDefault();
      selecting = true;
      toggleSelected(cardLink.closest("[data-bookmark]").dataset.bookmark);
    } else if (target.closest("[data-close]") && !form.dataset.busy) dialog.close();
  } catch (error) {
    showToast(error.message);
  }
});

document.addEventListener("contextmenu", (event) => {
  const target = event.target;
  const row = target.closest("[data-folder-row]");
  const tile = target.closest("[data-bookmark]");
  if (row) {
    event.preventDefault();
    folderMenu(event, findFolder(row.dataset.folderRow));
  } else if (tile && !selecting) {
    event.preventDefault();
    bookmarkMenu(event, findBookmark(tile.dataset.bookmark), tile.dataset.orderScope === "pins");
  }
});

dialog.addEventListener("cancel", (event) => {
  if (form.dataset.busy) event.preventDefault();
});

view.addEventListener("change", (event) => {
  if (event.target.matches("[data-select]")) toggleSelected(event.target.dataset.select);
});

view.addEventListener("load", (event) => {
  if (event.target.matches?.(".site-favicon")) {
    event.target.parentElement?.classList.toggle("has-favicon", event.target.naturalWidth > 0);
  }
}, true);
view.addEventListener("error", (event) => {
  if (event.target.matches?.(".site-favicon")) {
    event.target.parentElement?.classList.remove("has-favicon");
  }
}, true);

get("add").addEventListener("click", () => { if (pageData) openEditor(); });
get("refresh").addEventListener("click", async () => {
  try {
    sessionReady = navAPI.session();
    await sessionReady;
    await refreshLibrary();
    showToast("书签已刷新");
  } catch (error) {
    showToast(error.message);
  }
});
get("new-folder").addEventListener("click", () => { if (pageData) openFolderEditor(); });
get("icon-backfill-open").addEventListener("click", () => { if (pageData) openIconBackfill(); });
get("transfer-open").addEventListener("click", () => { if (pageData) openTransfer(); });
get("extension-open").addEventListener("click", () => openExtensionAccess().catch((error) => showToast(error.message)));
get("logout").addEventListener("click", async () => {
  try {
    await navAPI.logout();
    location.replace("/login");
  } catch (error) {
    showToast(error.message);
  }
});
get("toggle-nav").addEventListener("click", () => showNavigation(get("scrim").hidden));
get("scrim").addEventListener("click", () => {
  showNavigation(false);
  get("toggle-nav").focus();
});

sidebar.addEventListener("click", (event) => {
  const link = event.target.closest('a[href^="#"]');
  if (!link) return;
  event.preventDefault();
  showNavigation(false);
  navigate(link.hash.slice(1));
});

let searchTimer;
search.addEventListener("input", () => {
  resetSelection();
  ++requestNumber;
  clearTimeout(searchTimer);
  matches = [];
  activeSuggestion = -1;
  showSuggestions = true;
  renderSuggestions();
  searchTimer = setTimeout(() => loadView().catch(viewError), 90);
});
search.addEventListener("focus", () => {
  showSuggestions = true;
  renderSuggestions();
});
search.addEventListener("keydown", (event) => {
  if (event.isComposing) return;
  const count = Math.min(8, matches.length);
  if (count && (event.key === "ArrowDown" || event.key === "ArrowUp")) {
    event.preventDefault();
    showSuggestions = true;
    activeSuggestion = activeSuggestion < 0
      ? (event.key === "ArrowDown" ? 0 : count - 1)
      : (activeSuggestion + (event.key === "ArrowDown" ? 1 : -1) + count) % count;
    renderSuggestions();
  } else if (event.key === "Enter" && search.value.trim()) {
    event.preventDefault();
    if (showSuggestions && activeSuggestion >= 0) goSuggestion(activeSuggestion);
    else {
      showSuggestions = false;
      renderSuggestions();
      view.querySelector("h1")?.focus();
    }
  } else if (event.key === "Escape" || event.key === "Tab") {
    showSuggestions = false;
    activeSuggestion = -1;
    renderSuggestions();
  }
});

document.addEventListener("keydown", (event) => {
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "k" && !dialog.open) {
    event.preventDefault();
    search.focus();
    search.select();
  }
  if (event.key === "Escape") {
    closeBookmarkPreview();
    if (!menu.hidden && menu.contains(document.activeElement)) menuOpener?.focus({ preventScroll: true });
    menu.hidden = true;
    if (!dialog.open && !get("scrim").hidden) {
      showNavigation(false);
      get("toggle-nav").focus();
    }
  }
});

window.addEventListener("hashchange", () => {
  clearTimeout(searchTimer);
  search.value = "";
  resetSelection();
  loadView().catch(viewError);
});
setupSidebarResize();
let sessionReady = navAPI.session();
sessionReady.catch(viewError);
loadView().catch(viewError);
