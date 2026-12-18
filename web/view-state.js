"use strict";

const pageSize = 48;
const pageCache = new Map();
const selectedUrls = new Map();
let folderById = new Map();
let bookmarkById = new Map();
let childrenByParent = new Map();
let pageData;
let requestNumber = 0;
let loadedKey = "";
let pendingOffset = 0;

function indexFolders(folders) {
  folderById = new Map();
  childrenByParent = new Map();
  for (const folder of folders) {
    folderById.set(folder.id, folder);
    if (!childrenByParent.has(folder.parent)) childrenByParent.set(folder.parent, []);
    childrenByParent.get(folder.parent).push(folder);
  }
}

let lastIndexedFolders;
function displayed(state) {
  pageData = state;
  revision = state.revision;
  library = {folders: state.folders, bookmarks: state.bookmarks, pins: state.pins, collapsed: library.collapsed};
  if (lastIndexedFolders !== library.folders) { indexFolders(library.folders); lastIndexedFolders = library.folders; }
  bookmarkById = new Map(library.bookmarks.map(b => [b.id,b]));
}

function routeParams(offset = 0) {
  return new URLSearchParams({route: location.hash.slice(1) || "home", q: search.value.trim(), offset: String(offset)});
}

function resetSelection() {
  selected.clear();
  selectedUrls.clear();
  selecting = false;
}

async function loadView({offset = 0, force = false, guarded = false} = {}) {
  const number = ++requestNumber;
  pendingOffset = offset;
  const params = routeParams(offset);
  const key = params.toString();
  const cached = pageCache.get(key);
  if (guarded && revision !== null) params.set("revision", String(revision));
  let state;
  try {
    state = !force && cached?.revision === revision ? cached : await navAPI.view(params);
  } catch (error) {
    if (number !== requestNumber) return;
    if (guarded && error.status === 409) {
      resetSelection();
      pageCache.clear();
      return loadView({force: true});
    }
    throw error;
  }
  if (number !== requestNumber || key !== routeParams(offset).toString() || state.revision < (revision ?? 0)) return;
  if (state.revision !== revision) {
    pageCache.clear();
    resetSelection();
  }
  if (state.route !== params.get("route")) {
    history.replaceState(null, "", "#" + state.route);
  }
  displayed(state);
  loadedKey = routeParams(state.offset).toString();
  pendingOffset = state.offset;
  pageCache.set(loadedKey, state);
  if (pageCache.size > 16) pageCache.delete(pageCache.keys().next().value);
  activeSuggestion = -1;
  render();
}

function pagination() {
  if (!pageData || (currentPage() === "home" && !search.value.trim()) || pageData.resultCount <= pageSize) return "";
  const first = pageData.offset + 1;
  const last = Math.min(pageData.offset + pageSize, pageData.resultCount);
  return `<nav class="section-head" aria-label="分页">
    <button class="secondary" data-command="previous-page" ${first === 1 ? "disabled" : ""}>上一页</button>
    <span>${first}–${last} / ${pageData.resultCount}</span>
    <button class="secondary" data-command="next-page" ${last === pageData.resultCount ? "disabled" : ""}>下一页</button></nav>`;
}

function nodeKey(node) {
  if (node.nodeType !== 1) return null;
  for (const name of ["data-bookmark", "data-folder-card", "data-folder-row", "data-command", "id"]) {
    if (node.hasAttribute(name)) return name + ":" + node.getAttribute(name);
  }
  return null;
}

// Reconcile siblings in place. Stable card and folder IDs preserve links, focus and loaded images.
function patchChildren(parent, desired) {
  const keyed = new Map();
  for (const child of parent.children) {
    const key = nodeKey(child);
    if (key) keyed.set(key, child);
  }
  let cursor = parent.firstChild;
  for (const next of Array.from(desired.childNodes)) {
    const key = nodeKey(next);
    const old = key ? keyed.get(key) : cursor && !nodeKey(cursor) ? cursor : null;
    if (!old || old.nodeName !== next.nodeName) {
      parent.insertBefore(next, cursor);
      continue;
    }
    if (old !== cursor) parent.insertBefore(old, cursor);
    if (old.nodeType === 1) {
      if (old.classList.contains("has-favicon") && next.classList.contains("site-badge")) {
        const oldImg = old.querySelector("img");
        const nextSrc = next.querySelector("img")?.getAttribute("src");
        if (nextSrc && oldImg?.getAttribute("src") === nextSrc && (!oldImg.complete || oldImg.naturalWidth > 0)) {
          next.classList.add("has-favicon");
        }
      }
      for (const attr of old.getAttributeNames()) if (!next.hasAttribute(attr)) old.removeAttribute(attr);
      for (const attr of next.attributes) if (old.getAttribute(attr.name) !== attr.value) old.setAttribute(attr.name, attr.value);
      if (old.matches('input[type="checkbox"]')) old.checked = next.checked;
      patchChildren(old, next);
    } else if (old.nodeValue !== next.nodeValue) old.nodeValue = next.nodeValue;
    cursor = old.nextSibling;
  }
  while (cursor) {
    const after = cursor.nextSibling;
    cursor.remove();
    cursor = after;
  }
}

const lastMarkup = new WeakMap();
function patchHTML(parent, html) {
  if (lastMarkup.get(parent) === html) return;
  const template = document.createElement("template");
  template.innerHTML = html;
  patchChildren(parent, template.content);
  lastMarkup.set(parent, html);
}

function requireView() {
  if (!pageData || loadedKey !== routeParams(pendingOffset).toString()) throw new Error("请等当前收藏视图加载完成");
}

async function writeChange(write, {preview, message, foldersChanged = false, reload = true, expectedRevision} = {}) {
  requireView();
  if (saving) throw new Error("上一项修改正在保存，请稍后重试");
  saving = true;
  const before = pageData;
  const targetRevision = expectedRevision ?? before.revision;
  const previousCollapsed = library.collapsed;
  const originalKey = loadedKey;
  const generation = ++requestNumber;
  try {
    await sessionReady;
    if (expectedRevision !== undefined && (before.revision !== expectedRevision || revision !== expectedRevision)) {
      throw new Error("收藏已更新，请重新打开并确认");
    }
    if (before.revision !== revision || originalKey !== routeParams(pendingOffset).toString()) throw new Error("视图已更新，请重新操作");
    if (preview) preview();
    let result;
    try {
      result = await write(targetRevision);
    } catch (error) {
      if (preview && pageData.revision === before.revision && loadedKey === originalKey && originalKey === routeParams(pendingOffset).toString()) {
        setCollapsed(previousCollapsed);
        displayed(before);
        render();
      }
      if (error.status === 409 || !error.status || error.status >= 500) {
        pageCache.clear();
        try { await loadView({force:true, offset:pendingOffset}); }
        catch { loadedKey = ""; throw new Error("无法核对服务器状态，请刷新后再操作"); }
      }
      throw error;
    }
    pageCache.clear();
    if (foldersChanged) syncExtensionFolders();
    revision = Math.max(revision, result.revision);
    if (reload || generation !== requestNumber || loadedKey !== originalKey || originalKey !== routeParams(pendingOffset).toString() || revision !== result.revision) {
      try { await loadView({force:true, offset:pendingOffset}); }
      catch { loadedKey = ""; throw new Error("已保存，当前视图未能更新，请刷新"); }
    } else {
      pageData = {...pageData, revision};
      pageCache.set(loadedKey, pageData);
    }
    if (message) showToast(message);
    return result;
  } finally {
    saving = false;
  }
}

function sendCommand(command, options) {
  return writeChange(revision => navAPI.command({...command, revision}), options);
}

function refreshLibrary() {
  pageCache.clear();
  resetSelection();
  return loadView({force: true, offset: pendingOffset});
}

function reloadIconsView() {
  pageCache.clear();
  return loadView({force: true, offset: pendingOffset});
}

function viewError(error) {
  showToast(error.message);
  if (!pageData) view.textContent = error.message;
}
