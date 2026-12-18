"use strict";

const get = (id) => document.getElementById(id);
const view = get("view");
const sidebar = get("sidebar");
const search = get("search");
const suggestions = get("suggestions");
const dialog = get("bookmark-dialog");
const form = get("bookmark-form");
const menu = get("card-menu");
const collapsedKey = "navbargo-folder-collapse";
let revision = null;
let saving = false;
let library = { folders: [], bookmarks: [], pins: [], collapsed: [] };
let selecting = false;
let selected = new Set();
let toastTimer;
let matches = [];
let activeSuggestion = -1;
let showSuggestions = false;

function rememberedFolders() {
  try {
    const value = JSON.parse(localStorage.getItem(collapsedKey));
    if (Array.isArray(value)) return value;
  } catch {
    // A local display preference is optional.
  }
  return [];
}

function setCollapsed(ids) {
  library.collapsed = ids;
  try {
    localStorage.setItem(collapsedKey, JSON.stringify(ids));
  } catch {
    // The preference remains in memory for this page.
  }
}

library.collapsed = rememberedFolders();

function escapeHtml(value) {
  return String(value).replace(/[&<>"']/g, (character) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  })[character]);
}

function safeUrl(value) {
  try {
    const parsed = new URL(value.trim());
    if (parsed.protocol === "https:" || parsed.protocol === "http:") return parsed;
  } catch {
    return null;
  }
  return null;
}

function isEmbeddedIcon(value) {
  return typeof value === "string" &&
    /^data:image\/(?:png|jpeg|gif|webp|x-icon|vnd\.microsoft\.icon);base64,[a-z0-9+/]+={0,2}$/i.test(value);
}

function isSafeIconVersion(value) {
  return typeof value === "string" && /^[A-Za-z0-9_-]+$/.test(value);
}

function isSafeBookmarkId(id) {
  return typeof id === "string" && id.length > 0 && id !== "." && id !== ".." && !/[\\/]/.test(id);
}

function hasEmbeddedBookmarkIcon(bookmark) {
  if (!bookmark || typeof bookmark.icon !== "string") return false;
  return isEmbeddedIcon(bookmark.icon) || (isSafeBookmarkId(bookmark.id) && bookmark.icon === "/api/icons/" + bookmark.id);
}

function localIconSrc(bookmark) {
  if (!bookmark) return "";
  if (isSafeBookmarkId(bookmark.id) && isSafeIconVersion(bookmark.iconVersion)) {
    return `/api/icons/${encodeURIComponent(bookmark.id)}?v=${bookmark.iconVersion}`;
  }
  if (typeof bookmark.icon === "string") {
    if (isEmbeddedIcon(bookmark.icon)) return bookmark.icon;
    if (isSafeBookmarkId(bookmark.id) && bookmark.icon === "/api/icons/" + bookmark.id) {
      return `/api/icons/${encodeURIComponent(bookmark.id)}`;
    }
  }
  return "";
}

function safeIcon(value) {
  return isEmbeddedIcon(value) ? value : safeUrl(value)?.href || "";
}

function domain(url) {
  return safeUrl(url)?.hostname.replace(/^www\./, "") || "";
}

function findFolder(id) {
  return folderById.get(id);
}

function findBookmark(id) {
  return bookmarkById.get(id);
}

function folderPath(folderId) {
  const folder = findFolder(folderId);
  if (!folder) return "未归类";
  return folder.parent ? `${folderPath(folder.parent)} / ${folder.name}` : folder.name;
}

function folderContents(id, result = new Set([id])) {
  (childrenByParent.get(id) || []).forEach((folder) => {
    if (result.has(folder.id)) return;
    result.add(folder.id);
    folderContents(folder.id, result);
  });
  return result;
}

const folderIcon = '<span class="folder-icon" aria-hidden="true"></span>';

function folderMark(folder) {
  return folder.emoji ? escapeHtml(folder.emoji) : folderIcon;
}

function currentPage() {
  const route = location.hash.slice(1);
  if (["home", "all", "inbox"].includes(route) || findFolder(route)) return route;
  return "home";
}

function navSymbol(shapes) {
  return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linejoin="round">${shapes}</svg>`;
}

const homeIcon = navSymbol('<path d="m3 10 9-7 9 7v10H15v-6H9v6H3z"/>');
const libraryIcon = navSymbol('<rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/><rect x="3" y="14" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/>');
const inboxIcon = navSymbol('<path d="M3 14 6 5h12l3 9v5H3z"/><path d="M3 14h5l2 3h4l2-3h5"/>');

function navLink(id, label, icon, active, count = "") {
  return `<a class="nav-link" href="#${id}" ${active === id ? 'aria-current="page"' : ""}>
    <span class="nav-icon" aria-hidden="true">${icon}</span><span class="nav-label">${escapeHtml(label)}</span>
    ${count === "" ? "" : `<span class="nav-count">${count}</span>`}
  </a>`;
}

function sidebarTree(parent, active, depth = 0) {
  return (childrenByParent.get(parent) || []).map((folder) => {
    const { id, name } = folder;
    const hasChildren = childrenByParent.has(id);
    const isOpen = !library.collapsed.includes(id);
    return `<div class="folder-row" data-folder-row="${id}" data-depth="${depth}" style="--depth:${Math.min(depth, 7)}">
      <button class="folder-toggle" type="button" data-toggle-folder="${id}" aria-label="${isOpen ? "收起" : "展开"} ${escapeHtml(name)}" aria-expanded="${isOpen}" ${hasChildren ? "" : "hidden"}><span class="chevron" aria-hidden="true"></span></button>
      ${navLink(id, name, folderMark(folder), active)}
      <button class="icon-button folder-menu-trigger" data-folder-menu="${id}" aria-label="管理文件夹 ${escapeHtml(name)}" type="button" draggable="true">⋯</button>
    </div>${hasChildren && isOpen ? sidebarTree(id, active, depth + 1) : ""}`;
  }).join("");
}

let lastNavigation;
function renderNavigation(active) {
  const state = [active, library.folders, library.collapsed, pageData.total, pageData.inbox];
  if (lastNavigation && state.every((value,i) => value === lastNavigation[i])) return;
  lastNavigation = state;
  patchHTML(get("nav"), [
    navLink("home", "首页", homeIcon, active),
    navLink("all", "全部收藏", libraryIcon, active, pageData.total),
    navLink("inbox", "未归类", inboxIcon, active, pageData.inbox),
  ].join(""));
  patchHTML(get("folder-nav"), sidebarTree("", active));
}

function siteBadge(bookmark) {
  const initials = Array.from(bookmark.title || "").slice(0, 2).join("").toUpperCase();
  const src = localIconSrc(bookmark);
  const image = src
    ? `<img class="site-favicon" src="${escapeHtml(src)}" alt="" loading="lazy" decoding="async">`
    : "";
  return `<span class="site-badge" aria-hidden="true">
    <span class="site-badge-label">${escapeHtml(initials)}</span>
    ${image}
  </span>`;
}

function bookmarkCard(bookmark, { home = false, withPath = false } = {}) {
  const url = safeUrl(bookmark.url);
  if (!url) return "";
  const id = bookmark.id;
  const secondary = withPath ? `${domain(bookmark.url)} · ${folderPath(bookmark.folder)}` : domain(bookmark.url);
  const title = escapeHtml(bookmark.title);
  const chosen = selected.has(id);
  const action = home
    ? `<button class="icon-button tile-action" aria-label="管理置顶书签 ${title}" title="管理置顶书签" data-pin-menu="${id}" type="button">⋯</button>`
    : `<button class="icon-button tile-action" aria-label="编辑 ${title}" title="编辑书签" data-edit="${id}" type="button">✎</button>`;
  return `<article class="tile bookmark-tile${chosen ? " is-selected" : ""}" data-bookmark="${id}" data-order-scope="${home ? "pins" : "library"}">
    <a class="tile-main" href="${escapeHtml(url.href)}" target="_blank" rel="noopener noreferrer" draggable="${!selecting}">
      ${siteBadge(bookmark)}
      <span class="tile-label"><span class="tile-title">${title}</span><span class="tile-meta">${escapeHtml(secondary)}</span></span>
    </a>
    ${selecting && !home
      ? `<input class="tile-select" type="checkbox" aria-label="选择 ${title}" data-select="${id}" ${chosen ? "checked" : ""}>`
      : action}
  </article>`;
}

function folderCard(folder, withPath = false) {
  const count = pageData.counts[folder.id] || 0;
  return `<article class="tile" data-folder-card="${folder.id}">
    <a class="tile-main folder-tile" href="#${folder.id}">
      <span class="folder-badge">${folderMark(folder)}</span>
      <span class="tile-label"><span class="tile-title">${escapeHtml(folder.name)}</span>
      <span class="tile-meta">${withPath ? escapeHtml(folderPath(folder.id)) : `${count} 条书签`}</span></span>
    </a>
  </article>`;
}

function homePage() {
  const pinned = library.pins.map(findBookmark).filter(Boolean);
  const roots = childrenByParent.get("") || [];
  return `<section class="pins-section" aria-labelledby="pinned-title">
    <header class="home-heading"><div><h1 id="pinned-title">常用网站</h1><p>${pinned.length} 个置顶 · ${pageData.total} 条收藏</p></div>
      <a class="section-link" href="#all">全部收藏 <span aria-hidden="true">→</span></a></header>
    ${pinned.length
      ? `<div class="tile-grid">${pinned.map((bookmark) => bookmarkCard(bookmark, { home: true })).join("")}</div>`
      : '<p class="empty"><a href="#all">打开收藏夹</a>，选一条书签置顶。</p>'}
  </section>
  ${roots.length ? `<section class="directory-section" aria-labelledby="directory-title">
    <div class="section-head"><h2 id="directory-title">收藏目录</h2></div>
    <div class="directory-grid">${roots.map((folder) => folderCard(folder)).join("")}</div>
  </section>` : ""}`;
}

function selectionBar(count) {
  if (!selecting) return count ? '<button class="secondary" data-command="select-mode" type="button">多选</button>' : "";
  return `<div class="batch-bar"><span aria-live="polite">已选 ${selected.size}</span>
    <button class="secondary" data-command="select-all" type="button" ${count ? "" : "disabled"}>${selected.size && selected.size === count ? "取消全选" : "全选"}</button>
    ${[["batch-move", "移动"], ["batch-copy", "复制链接"], ["batch-delete", "删除"]].map(([command, label]) =>
      `<button class="secondary" data-command="${command}" type="button" ${selected.size ? "" : "disabled"}>${label}</button>`).join("")}
    <button class="secondary" data-command="select-mode" type="button">完成</button></div>`;
}

function libraryPage(active) {
  const title = active === "all" ? "全部收藏" : active === "inbox" ? "未归类" : folderPath(active);
  const bookmarks = library.bookmarks;
  const children = childrenByParent.get(active === "all" ? "" : active) || [];
  return `<div class="page-title"><h1>${escapeHtml(title)}</h1><p>${pageData.bookmarkCount} 条书签</p></div>
  ${children.length ? `<div class="tile-grid">${children.map((folder) => folderCard(folder)).join("")}</div>` : ""}
  <section class="section" aria-label="书签">
    <div class="section-head library-actions">
      ${findFolder(active) && !selecting ? `<button class="secondary" data-command="folder-child" data-id="${active}" type="button">新建子文件夹</button>` : ""}
      ${selectionBar(pageData.bookmarkCount)}
    </div>
    ${bookmarks.length
      ? `<div class="tile-grid">${bookmarks.map((bookmark) => bookmarkCard(bookmark, { withPath: active === "all" })).join("")}</div>`
      : '<p class="empty">这个位置还没有书签。点击「新增书签」保存一个网址。</p>'}
  </section>`;
}

function searchPage() {
  const count = pageData.resultCount;
  return `<div class="page-title"><h1 tabindex="-1">搜索结果</h1><p>找到 ${count} 项</p></div>
  <div class="section-head library-actions">${selectionBar(pageData.bookmarkCount)}</div>
  ${count
    ? `<div class="tile-grid">${matches.map(({ type, item }) => type === "bookmark" ? bookmarkCard(item, { withPath: true }) : folderCard(item, true)).join("")}</div>`
    : '<p class="empty">没有匹配的收藏。试试标题、域名或备注。</p>'}`;
}

function renderSuggestions() {
  const shown = showSuggestions && matches.length > 0;
  suggestions.hidden = !shown;
  search.setAttribute("aria-expanded", String(shown));
  if (!shown || activeSuggestion < 0) search.removeAttribute("aria-activedescendant");
  else search.setAttribute("aria-activedescendant", `suggestion-${activeSuggestion}`);
  suggestions.innerHTML = shown ? matches.slice(0, 8).map(({ item, type }, index) => `<div role="option" aria-selected="${index === activeSuggestion}" id="suggestion-${index}" data-suggestion="${index}">
    <strong>${escapeHtml(item.title || item.name)}</strong><span>${escapeHtml(type === "bookmark" ? `${domain(item.url)} · ${folderPath(item.folder)}` : folderPath(item.id))}</span>
  </div>`).join("") : "";
}

function render() {
  closeBookmarkPreview();
  menu.hidden = true;
  if (revision === null) return;
  const active = currentPage();
  const query = search.value.trim();
  matches = query ? [
    ...library.bookmarks.map(item => ({type: "bookmark", item})),
    ...pageData.matchedFolders.map(findFolder).filter(Boolean).map(item => ({type: "folder", item})),
  ] : [];
  get("location").textContent = query ? "搜索" : ({
    home: "首页", all: "收藏夹", inbox: "收藏夹 / 未归类",
  })[active] || `收藏夹 / ${folderPath(active)}`;
  renderNavigation(query ? "" : active);
  patchHTML(view, (query ? searchPage() : active === "home" ? homePage() : libraryPage(active)) + pagination());
  renderSuggestions();
}

function showToast(message) {
  clearTimeout(toastTimer);
  const toast = get("toast");
  toast.textContent = message;
  toast.hidden = false;
  toastTimer = setTimeout(() => { toast.hidden = true; }, 3800);
}
