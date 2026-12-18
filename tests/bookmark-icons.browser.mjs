// Run after npm run build. Uses a loopback-only mock API server and real Chromium via playwright-core.
// Verifies zero external requests, single-item icon maintenance, batch backfill, and desktop/narrow layouts.
import assert from "node:assert/strict";
import { once } from "node:events";
import { readFile } from "node:fs/promises";
import http from "node:http";
import path from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { chromium } from "playwright-core";

const distDir = path.resolve("dist/web");
const pngA = await readFile(path.resolve("web/favicon-16.png"));
// A distinct valid 1x1 blue PNG for verifying icon replacement.
const pngB = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkWPjfDwAEfQHzbpFsPDAAAAAElFTkSuQmCC",
  "base64",
);
const mimeTypes = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
};

function createMockServer() {
  const csrf = "test-csrf-token";
  let revision = 1;
  const folders = [
    { id: "work", name: "工作台", parent: "" },
    { id: "other", name: "其他", parent: "" },
  ];
  const bookmarks = [
    { id: "pin-embedded", title: "EmbeddedApp", url: "https://embedded.example.test/", folder: "work", note: "needle pin", icon: "/api/icons/pin-embedded", iconVersion: "emb0", embedded: true, cleared: false },
    { id: "pin-cached", title: "CachedApp", url: "https://cached.example.test/app", folder: "work", note: "needle cached", icon: "https://cdn.example.test/cached.png", iconVersion: "c1", embedded: false, cleared: false },
    { id: "pin-remote", title: "RemoteOnly", url: "https://remote.example.test/admin", folder: "work", note: "needle remote", icon: "https://remote.example.test/logo.png", iconVersion: "", embedded: false, cleared: false },
    { id: "pin-missing", title: "MissingIcon", url: "https://missing.example.test/", folder: "work", note: "needle missing", icon: "", iconVersion: "", embedded: false, cleared: false },
    { id: "pin-broken", title: "BrokenLocal", url: "https://broken.example.test/", folder: "work", note: "needle broken", icon: "", iconVersion: "broken1", embedded: false, cleared: false },
  ];
  // Add enough bookmarks in #work so pagination (pageSize = 48) has 2 pages, including page-2 backfill targets.
  for (let i = 0; i < 50; i++) {
    bookmarks.push({
      id: `item-${i}`,
      title: `NeedleItem ${i}`,
      url: `https://site-${i}.example.test/dashboard`,
      folder: "work",
      note: i >= 45 ? "needle page2" : "needle page1",
      icon: i % 2 === 0 ? `https://cdn.example.test/item-${i}.png` : "",
      iconVersion: i < 45 ? `init${i}` : "",
      embedded: false,
      cleared: false,
    });
  }
  const pins = ["pin-embedded", "pin-cached", "pin-remote", "pin-missing", "pin-broken"];

  const iconBlobs = new Map([
    ["pin-embedded:emb0", pngA],
    ["pin-cached:c1", pngA],
  ]);
  for (let i = 0; i < 45; i++) iconBlobs.set(`item-${i}:init${i}`, pngA);

  const apiLog = {
    commands: [],
    refreshes: [],
    previewCalls: 0,
    currentCalls: 0,
    startCalls: 0,
    viewCalls: [],
  };

  const behavior = {
    nextRefreshResult: null,
    rejectNextUpload: null,
    staleNextStart: false,
    currentJob: { status: "idle" },
    previewSalt: 1,
  };

  function computePreview() {
    let candidates = 0;
    let existing = 0;
    let cleared = 0;
    for (const b of bookmarks) {
      if (b.embedded || b.iconVersion) existing++;
      else if (b.cleared) cleared++;
      else candidates++;
    }
    return {
      candidates,
      existing,
      cleared,
      digest: `digest-${behavior.previewSalt}-${candidates}-${existing}-${cleared}`,
    };
  }

  function toViewBookmark(b) {
    const out = { id: b.id, title: b.title, url: b.url, folder: b.folder, note: b.note, icon: b.icon };
    if (b.iconVersion) out.iconVersion = b.iconVersion;
    return out;
  }

  function buildView(urlObj) {
    const route = urlObj.searchParams.get("route") || "home";
    const q = (urlObj.searchParams.get("q") || "").trim().toLowerCase();
    const offset = Math.max(0, Number(urlObj.searchParams.get("offset") || "0"));
    const counts = {};
    let inbox = 0;
    for (const b of bookmarks) {
      if (!b.folder) inbox++;
      else counts[b.folder] = (counts[b.folder] || 0) + 1;
    }
    if (route === "home" && !q) {
      const pinnedItems = pins.map((id) => bookmarks.find((b) => b.id === id)).filter(Boolean);
      return {
        revision,
        route: "home",
        folders,
        counts,
        total: bookmarks.length,
        inbox,
        bookmarks: pinnedItems.map(toViewBookmark),
        pins: pinnedItems.map((b) => b.id),
        matchedFolders: [],
        bookmarkCount: pinnedItems.length,
        resultCount: pinnedItems.length,
        offset: 0,
      };
    }
    let filtered = bookmarks;
    let matchedFolders = [];
    if (q) {
      filtered = bookmarks.filter((b) =>
        b.title.toLowerCase().includes(q) || b.url.toLowerCase().includes(q) || b.note.toLowerCase().includes(q));
      matchedFolders = folders.filter((f) => f.name.toLowerCase().includes(q)).map((f) => f.id);
    } else if (route === "inbox") {
      filtered = bookmarks.filter((b) => !b.folder);
    } else if (route !== "all") {
      filtered = bookmarks.filter((b) => b.folder === route);
    }
    const pageItems = filtered.slice(offset, offset + 48);
    return {
      revision,
      route,
      folders,
      counts,
      total: bookmarks.length,
      inbox,
      bookmarks: pageItems.map(toViewBookmark),
      pins: pins.filter((id) => pageItems.some((b) => b.id === id)),
      matchedFolders,
      bookmarkCount: filtered.length,
      resultCount: filtered.length + matchedFolders.length,
      offset,
    };
  }

  function sendJson(res, status, data) {
    const body = JSON.stringify(data);
    res.writeHead(status, { "Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store" });
    res.end(body);
  }

  async function readJsonBody(req) {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    return chunks.length ? JSON.parse(Buffer.concat(chunks).toString("utf8")) : {};
  }

  const server = http.createServer(async (req, res) => {
    const urlObj = new URL(req.url, "http://127.0.0.1");
    const pathname = urlObj.pathname;

    if (req.method === "GET" && (pathname === "/" || pathname === "/collection")) {
      const html = await readFile(path.join(distDir, "index.html"));
      res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
      res.end(html);
      return;
    }

    if (req.method === "GET" && pathname.startsWith("/assets/")) {
      const name = pathname.slice("/assets/".length);
      if (name.includes("/") || name.includes("..")) {
        res.writeHead(404).end();
        return;
      }
      try {
        const content = await readFile(path.join(distDir, name));
        res.writeHead(200, { "Content-Type": mimeTypes[path.extname(name)] || "application/octet-stream" });
        res.end(content);
      } catch {
        res.writeHead(404).end();
      }
      return;
    }

    if (req.method === "GET" && pathname === "/api/session") {
      sendJson(res, 200, { csrf, extensionOrigin: "" });
      return;
    }

    if (req.method !== "GET" && req.headers["x-csrf-token"] !== csrf) {
      sendJson(res, 403, { message: "请求来源校验失败" });
      return;
    }

    if (req.method === "GET" && pathname === "/api/view") {
      apiLog.viewCalls.push({
        route: urlObj.searchParams.get("route"),
        q: urlObj.searchParams.get("q"),
        offset: urlObj.searchParams.get("offset"),
      });
      sendJson(res, 200, buildView(urlObj));
      return;
    }

    if (req.method === "GET" && pathname.startsWith("/api/icons/")) {
      const id = decodeURIComponent(pathname.slice("/api/icons/".length));
      const v = urlObj.searchParams.get("v") || "";
      const blob = iconBlobs.get(`${id}:${v}`) || iconBlobs.get(id);
      if (!blob) {
        res.writeHead(404, { "Content-Type": "text/plain" }).end("not found");
        return;
      }
      res.writeHead(200, { "Content-Type": "image/png", "Cache-Control": "no-store" });
      res.end(blob);
      return;
    }

    if (req.method === "POST" && pathname === "/api/command") {
      const body = await readJsonBody(req);
      apiLog.commands.push(body);
      if (body.kind === "create-bookmark") {
        if (body.iconAction === "upload" && behavior.rejectNextUpload) {
          const msg = behavior.rejectNextUpload;
          behavior.rejectNextUpload = null;
          sendJson(res, 422, { message: msg });
          return;
        }
        const entry = {
          id: body.item.id,
          title: body.item.title,
          url: body.item.url,
          folder: body.item.folder,
          note: body.item.note || "",
          icon: body.iconAction === "upload" ? `/api/icons/${body.item.id}` : (body.item.icon || ""),
          iconVersion: body.iconAction === "upload" ? `emb-${revision + 1}` : "",
          embedded: body.iconAction === "upload",
          cleared: false,
        };
        if (entry.embedded) iconBlobs.set(`${entry.id}:${entry.iconVersion}`, pngB);
        bookmarks.push(entry);
        if (body.pinned && !pins.includes(entry.id)) pins.push(entry.id);
        revision++;
        sendJson(res, 200, { revision });
        return;
      }
      if (body.kind === "edit-bookmark") {
        const existing = bookmarks.find((b) => b.id === body.item.id);
        if (!existing) {
          sendJson(res, 422, { message: "目标已不存在" });
          return;
        }
        if (body.iconAction === "upload" && behavior.rejectNextUpload) {
          const msg = behavior.rejectNextUpload;
          behavior.rejectNextUpload = null;
          sendJson(res, 422, { message: msg });
          return;
        }
        existing.title = body.item.title;
        existing.url = body.item.url;
        existing.folder = body.item.folder;
        existing.note = body.item.note || "";
        if (body.iconAction === "upload") {
          existing.embedded = true;
          existing.cleared = false;
          existing.icon = `/api/icons/${existing.id}`;
          existing.iconVersion = `emb-${revision + 1}`;
          iconBlobs.set(`${existing.id}:${existing.iconVersion}`, pngB);
        } else if (body.iconAction === "clear") {
          existing.embedded = false;
          existing.cleared = true;
          existing.icon = "";
          existing.iconVersion = "";
        } else if (body.iconAction === "set") {
          existing.embedded = false;
          existing.cleared = false;
          existing.icon = body.item.icon;
          existing.iconVersion = "";
        }
        // iconAction === "keep" preserves icon, iconVersion, embedded, cleared.
        const pinIdx = pins.indexOf(existing.id);
        if (body.pinned && pinIdx < 0) pins.push(existing.id);
        if (!body.pinned && pinIdx >= 0) pins.splice(pinIdx, 1);
        revision++;
        sendJson(res, 200, { revision });
        return;
      }
      sendJson(res, 400, { message: "unsupported mock command" });
      return;
    }

    if (req.method === "POST" && pathname.startsWith("/api/icons/") && pathname.endsWith("/refresh")) {
      const id = decodeURIComponent(pathname.slice("/api/icons/".length, -"/refresh".length));
      const body = await readJsonBody(req);
      apiLog.refreshes.push({ id, revision: body.revision });
      const target = bookmarks.find((b) => b.id === id);
      if (!target) {
        sendJson(res, 404, { message: "书签不存在" });
        return;
      }
      if (body.revision !== revision) {
        sendJson(res, 409, { message: "收藏已在其他位置更新，请重新打开编辑" });
        return;
      }
      if (behavior.nextRefreshResult) {
        const resSpec = behavior.nextRefreshResult;
        behavior.nextRefreshResult = null;
        if (resSpec.status && resSpec.status >= 400) {
          sendJson(res, resSpec.status, { message: resSpec.message });
          return;
        }
        target.iconVersion = resSpec.iconVersion;
        target.cleared = false;
        iconBlobs.set(`${target.id}:${target.iconVersion}`, resSpec.blob || pngB);
        sendJson(res, 200, { iconVersion: target.iconVersion });
        return;
      }
      const nextVer = `ref-${apiLog.refreshes.length}`;
      target.iconVersion = nextVer;
      target.cleared = false;
      iconBlobs.set(`${target.id}:${nextVer}`, pngB);
      sendJson(res, 200, { iconVersion: nextVer });
      return;
    }

    if (req.method === "GET" && pathname === "/api/icon-jobs/preview") {
      apiLog.previewCalls++;
      sendJson(res, 200, computePreview());
      return;
    }

    if (req.method === "GET" && pathname === "/api/icon-jobs/current") {
      apiLog.currentCalls++;
      sendJson(res, 200, behavior.currentJob);
      return;
    }

    if (req.method === "POST" && pathname === "/api/icon-jobs") {
      apiLog.startCalls++;
      const body = await readJsonBody(req);
      const currentPreview = computePreview();
      if (behavior.staleNextStart || body.digest !== currentPreview.digest) {
        behavior.staleNextStart = false;
        behavior.previewSalt++;
        sendJson(res, 409, { message: "候选书签已变化，请重新预览后再确认" });
        return;
      }
      behavior.currentJob = {
        id: `job-${apiLog.startCalls}`,
        status: "running",
        total: currentPreview.candidates,
        succeeded: 0,
        skipped: 0,
        failed: 0,
        reasons: {},
      };
      sendJson(res, 200, behavior.currentJob);
      return;
    }

    res.writeHead(404).end();
  });

  return {
    server,
    bookmarks,
    iconBlobs,
    apiLog,
    behavior,
    computePreview,
    getRevision: () => revision,
    bumpExternalEdit(id, newTitle) {
      const target = bookmarks.find((b) => b.id === id);
      if (target) target.title = newTitle;
      revision++;
      return revision;
    },
    completeRunningJob() {
      // Backfill page-2 items (item-45..item-47 succeed, item-48 skipped, item-49 failed) plus any remaining.
      const candidates = bookmarks.filter((b) => !b.embedded && !b.iconVersion && !b.cleared);
      let succeeded = 0;
      let skipped = 0;
      let failed = 0;
      const reasons = {};
      for (const b of candidates) {
        if (b.id === "item-48") {
          skipped++;
          reasons["内网或受限地址"] = (reasons["内网或受限地址"] || 0) + 1;
        } else if (b.id === "item-49") {
          failed++;
          reasons["站点需要登录"] = (reasons["站点需要登录"] || 0) + 1;
        } else {
          succeeded++;
          b.iconVersion = `batch-${b.id}`;
          iconBlobs.set(`${b.id}:${b.iconVersion}`, pngB);
        }
      }
      behavior.currentJob = {
        id: behavior.currentJob.id || "job-done",
        status: "completed",
        total: candidates.length,
        succeeded,
        skipped,
        failed,
        reasons,
      };
    },
  };
}

const mock = createMockServer();
mock.server.listen(0, "127.0.0.1");
await once(mock.server, "listening");
const origin = `http://127.0.0.1:${mock.server.address().port}`;

let browser;
try {
  browser = await chromium.launch(process.env.NAVBARGO_TEST_BROWSER ? { executablePath: process.env.NAVBARGO_TEST_BROWSER } : {});
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const page = await context.newPage();
  page.setDefaultTimeout(6000);

  const pageErrors = [];
  const externalRequests = [];
  page.on("pageerror", (err) => pageErrors.push(err.message));
  page.on("request", (req) => {
    const url = req.url();
    if (url.startsWith("data:")) return;
    const parsed = new URL(url);
    if (parsed.origin !== origin) externalRequests.push(url);
  });

  // 1. Home page: embedded & cached load locally; remote-only & missing show initials; broken local icon falls back to initials.
  await page.goto(`${origin}/#home`);
  await page.waitForSelector('[data-bookmark="pin-embedded"] .site-badge.has-favicon');
  await page.waitForSelector('[data-bookmark="pin-cached"] .site-badge.has-favicon');
  assert.equal(await page.locator('[data-bookmark="pin-embedded"] img').getAttribute("src"), "/api/icons/pin-embedded?v=emb0");
  assert.equal(await page.locator('[data-bookmark="pin-cached"] img').getAttribute("src"), "/api/icons/pin-cached?v=c1");
  assert.equal(await page.locator('[data-bookmark="pin-remote"] img').count(), 0);
  assert.equal(await page.locator('[data-bookmark="pin-missing"] img').count(), 0);
  // Broken local icon returns 404 -> must not get has-favicon and link stays intact.
  await page.waitForFunction(() => {
    const img = document.querySelector('[data-bookmark="pin-broken"] img');
    return img && img.complete && img.naturalWidth === 0;
  });
  assert.equal(await page.locator('[data-bookmark="pin-broken"] .site-badge.has-favicon').count(), 0);
  assert.equal(await page.locator('[data-bookmark="pin-broken"] a.tile-main').getAttribute("href"), "https://broken.example.test/");

  // 2. Directory, pagination, search + keyboard suggestion selection, and toolbar refresh: zero external requests & zero icon jobs.
  await page.locator('#folder-nav a[href="#work"]').click();
  await page.waitForSelector('[data-bookmark="item-0"]');
  assert.equal(await page.locator("[data-bookmark]").count(), 48);
  await page.locator('[data-command="next-page"]').click();
  await page.waitForSelector('[data-bookmark="item-49"]');
  await page.locator("#search").fill("needle");
  await page.waitForFunction(() => document.querySelector("#view h1")?.textContent === "搜索结果");
  await page.locator("#search").focus();
  await page.keyboard.press("ArrowDown");
  assert.equal(await page.locator('#suggestions [role="option"][aria-selected="true"]').count(), 1);
  await page.locator("#refresh").click();
  await page.waitForFunction(() => document.querySelector("#toast")?.textContent === "书签已刷新");
  assert.equal(await page.locator("#search").inputValue(), "needle");
  assert.equal(mock.apiLog.startCalls, 0);
  assert.equal(mock.apiLog.refreshes.length, 0);
  assert.deepEqual(externalRequests, []);

  // Return to #work page 1 for Task 4.2 editor tests.
  await page.locator('#folder-nav a[href="#work"]').click();
  await page.waitForSelector('[data-bookmark="pin-cached"] .site-badge.has-favicon');

  // 3. Desktop 1280x800 layout check + normal edit preserves cached icon and sends iconAction: "keep".
  await page.locator('[data-edit="pin-cached"]').click();
  await page.waitForSelector("#bookmark-dialog[open]");
  await page.waitForSelector('#editor-icon-preview .site-badge.has-favicon');
  const desktopEditorMetrics = await page.evaluate(() => {
    const dlg = document.getElementById("bookmark-dialog");
    const body = dlg.querySelector(".dialog-body");
    const panel = dlg.querySelector(".editor-icon-panel");
    const badge = dlg.querySelector("#editor-icon-preview .site-badge").getBoundingClientRect();
    const img = dlg.querySelector("#editor-icon-preview img").getBoundingClientRect();
    const save = dlg.querySelector('button[type="submit"]').getBoundingClientRect();
    const uploadBtn = document.getElementById("editor-upload-trigger").getBoundingClientRect();
    const fileInput = document.getElementById("editor-icon-file").getBoundingClientRect();
    return {
      dialogHeight: Math.round(dlg.getBoundingClientRect().height),
      panelHeight: Math.round(panel.getBoundingClientRect().height),
      bodyScrollTop: body.scrollTop,
      badge: { w: Math.round(badge.width), h: Math.round(badge.height) },
      img: { w: Math.round(img.width), h: Math.round(img.height) },
      saveVisibleWithoutScroll: save.top >= 0 && save.bottom <= window.innerHeight && save.height >= 36,
      uploadBtnVisible: uploadBtn.width > 40 && uploadBtn.height >= 30,
      rawFileInputHidden: fileInput.width <= 1 && fileInput.height <= 1,
      detailsOpenForExistingUrl: document.getElementById("editor-icon-more").open,
      hasOutdatedExportHint: dlg.innerText.includes("供导出使用"),
      dialogOverflow: dlg.scrollWidth > dlg.clientWidth + 1,
    };
  });
  assert.equal(desktopEditorMetrics.saveVisibleWithoutScroll, true, JSON.stringify(desktopEditorMetrics));
  assert.deepEqual(desktopEditorMetrics.badge, { w: 40, h: 40 });
  assert.deepEqual(desktopEditorMetrics.img, { w: 24, h: 24 });
  assert.equal(desktopEditorMetrics.uploadBtnVisible, true);
  assert.equal(desktopEditorMetrics.rawFileInputHidden, true);
  assert.equal(desktopEditorMetrics.detailsOpenForExistingUrl, true);
  assert.equal(desktopEditorMetrics.hasOutdatedExportHint, false);
  assert.equal(desktopEditorMetrics.dialogOverflow, false);
  assert.ok(desktopEditorMetrics.panelHeight < 220, `icon panel too tall: ${desktopEditorMetrics.panelHeight}px`);

  assert.equal(await page.locator('input[name="icon"]').inputValue(), "https://cdn.example.test/cached.png");
  await page.locator('input[name="title"]').fill("CachedApp Renamed");
  await page.locator('textarea[name="note"]').fill("updated note");
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  const normalEditCmd = mock.apiLog.commands.at(-1);
  assert.equal(normalEditCmd.kind, "edit-bookmark");
  assert.equal(normalEditCmd.iconAction, "keep");
  assert.equal(normalEditCmd.item.icon, "https://cdn.example.test/cached.png");
  await page.waitForSelector('[data-bookmark="pin-cached"] .site-badge.has-favicon');
  assert.equal(await page.locator('[data-bookmark="pin-cached"] img').getAttribute("src"), "/api/icons/pin-cached?v=c1");

  // 4. Single-item refresh failure preserves old cached image; unsaved URL change disables refresh; refresh success updates image immediately.
  await page.locator('[data-edit="pin-cached"]').click();
  await page.waitForSelector("#editor-icon-refresh");
  assert.equal(await page.locator("#editor-icon-refresh").textContent(), "刷新图标");
  // Unsaved URL change disables refresh button.
  await page.locator('input[name="url"]').fill("https://changed.example.test/app");
  assert.equal(await page.locator("#editor-icon-refresh").isDisabled(), true);
  assert.ok((await page.locator("#editor-icon-feedback").textContent()).includes("先保存"));
  // Revert URL -> button re-enables.
  await page.locator('input[name="url"]').fill("https://cached.example.test/app");
  assert.equal(await page.locator("#editor-icon-refresh").isDisabled(), false);

  // Refresh failure -> preserves v=c1 and shows error message.
  mock.behavior.nextRefreshResult = { status: 502, message: "目标站点需要登录认证" };
  await page.locator("#editor-icon-refresh").click();
  await page.waitForFunction(() => document.getElementById("editor-icon-feedback")?.textContent === "目标站点需要登录认证");
  assert.equal(await page.locator('[data-bookmark="pin-cached"] img').getAttribute("src"), "/api/icons/pin-cached?v=c1");
  assert.equal(await page.locator('[data-bookmark="pin-cached"] .site-badge.has-favicon').count(), 1);
  assert.equal(await page.locator('input[name="icon"]').isDisabled(), false);

  // Refresh success -> immediately updates card to v=c2!
  mock.behavior.nextRefreshResult = { status: 200, iconVersion: "c2", blob: pngB };
  await page.locator("#editor-icon-refresh").click();
  await page.waitForFunction(() => document.getElementById("editor-icon-feedback")?.textContent === "图标已更新");
  await page.waitForFunction(() =>
    document.querySelector('[data-bookmark="pin-cached"] img')?.getAttribute("src") === "/api/icons/pin-cached?v=c2" &&
    document.querySelector('[data-bookmark="pin-cached"] .site-badge')?.classList.contains("has-favicon"),
  );
  await page.locator('#bookmark-form [data-close]').first().click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);

  // 5. Single-item fetch on missing icon ("获取图标"); details starts collapsed when no icon URL.
  await page.locator('[data-edit="pin-missing"]').click();
  await page.waitForSelector("#editor-icon-refresh");
  assert.equal(await page.locator("#editor-icon-more").evaluate((el) => el.open), false);
  const collapsedPanelHeight = await page.locator(".editor-icon-panel").evaluate((el) => Math.round(el.getBoundingClientRect().height));
  assert.ok(collapsedPanelHeight < 120, `collapsed icon panel too tall: ${collapsedPanelHeight}px`);
  assert.equal(await page.locator("#editor-icon-refresh").textContent(), "获取图标");
  mock.behavior.nextRefreshResult = { status: 200, iconVersion: "fetched1", blob: pngB };
  await page.locator("#editor-icon-refresh").click();
  await page.waitForFunction(() =>
    document.querySelector('[data-bookmark="pin-missing"] img')?.getAttribute("src") === "/api/icons/pin-missing?v=fetched1" &&
    document.querySelector('[data-bookmark="pin-missing"] .site-badge')?.classList.contains("has-favicon"),
  );
  assert.equal(await page.locator("#editor-icon-refresh").textContent(), "刷新图标");
  await page.locator('#bookmark-form [data-close]').first().click();

  // 5b. 409 on single-item refresh reloads view in background but binds editor to opened revision so stale editor cannot overwrite!
  await page.locator('[data-edit="pin-cached"]').click();
  await page.waitForSelector("#editor-icon-refresh");
  const openedRev = await page.evaluate(() => revision);
  mock.bumpExternalEdit("pin-cached", "Concurrent Tab Title");
  const cmdCountBeforeStale = mock.apiLog.commands.length;
  await page.locator("#editor-icon-refresh").click();
  await page.waitForFunction((rev) => revision === rev, openedRev + 1);
  assert.equal(await page.locator("#editor-icon-refresh").isDisabled(), true);
  assert.ok((await page.locator("#editor-icon-feedback").textContent()).includes("重新打开"));
  // Attempting to submit the stale editor must NOT send POST /api/command with the new revision!
  await page.locator('input[name="title"]').fill("Stale Overwrite Attempt");
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => document.getElementById("form-error")?.textContent.includes("收藏已更新"));
  assert.equal(mock.apiLog.commands.length, cmdCountBeforeStale, "stale editor must not submit command after 409 reload");
  assert.equal(mock.bookmarks.find((b) => b.id === "pin-cached").title, "Concurrent Tab Title");
  await page.locator('#bookmark-form [data-close]').first().click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);

  // 6. Change icon URL (iconAction: "set") and cross-origin target URL confirmation.
  await page.locator('[data-edit="pin-remote"]').click();
  await page.locator('input[name="icon"]').fill("https://cdn.example.test/remote-v2.png");
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  assert.equal(mock.apiLog.commands.at(-1).iconAction, "set");
  assert.equal(mock.apiLog.commands.at(-1).item.icon, "https://cdn.example.test/remote-v2.png");

  await page.locator('[data-edit="pin-remote"]').click();
  await page.locator('input[name="url"]').fill("https://moved.example.test/admin");
  await page.waitForSelector("#editor-cross-origin:not([hidden])");
  // Submitting without choosing keep/clear shows error.
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("form-error").hidden);
  await page.locator('input[name="crossOriginIcon"][value="keep"]').check();
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  assert.equal(mock.apiLog.commands.at(-1).iconAction, "keep");
  assert.equal(mock.apiLog.commands.at(-1).item.icon, "https://cdn.example.test/remote-v2.png");

  // 7. Manual upload: client rejection of SVG, mutual exclusion, async read race guard, server failure preserves original, valid upload immediately replaces.
  await page.locator('[data-edit="pin-cached"]').click();
  await page.locator('input[name="iconFile"]').setInputFiles({
    name: "bad.svg",
    mimeType: "image/svg+xml",
    buffer: Buffer.from("<svg xmlns='http://www.w3.org/2000/svg'></svg>"),
  });
  await page.waitForFunction(() => document.getElementById("editor-icon-feedback")?.textContent.includes("仅支持"));
  assert.equal(await page.locator('input[name="icon"]').isDisabled(), false);

  // Async file read race: slow older file read blocks submit while pending and cannot overwrite a newer selection.
  await page.evaluate(() => {
    window.__origReadIconUploadFile = readIconUploadFile;
    window.__releaseSlowFile = null;
    readIconUploadFile = async (file) => {
      if (file.name === "slow-old.png") {
        await new Promise((resolve) => { window.__releaseSlowFile = resolve; });
      }
      return window.__origReadIconUploadFile(file);
    };
  });
  await page.locator('input[name="iconFile"]').setInputFiles({
    name: "slow-old.png",
    mimeType: "image/png",
    buffer: pngA,
  });
  await page.waitForFunction(() => typeof window.__releaseSlowFile === "function");
  assert.equal(await page.locator('#bookmark-form button[type="submit"]').isDisabled(), true, "submit must be disabled while reading upload file");
  await page.locator('input[name="iconFile"]').setInputFiles({
    name: "fast-new.png",
    mimeType: "image/png",
    buffer: pngB,
  });
  await page.waitForFunction(() => document.getElementById("editor-upload-name")?.textContent.includes("fast-new.png"));
  assert.equal(await page.locator('#bookmark-form button[type="submit"]').isDisabled(), false);
  // Release stale slow read; staged filename must remain fast-new.png.
  await page.evaluate(() => {
    window.__releaseSlowFile();
    readIconUploadFile = window.__origReadIconUploadFile;
  });
  await delay(50);
  assert.ok((await page.locator("#editor-upload-name").textContent()).includes("fast-new.png"));
  assert.equal(await page.locator('input[name="icon"]').isDisabled(), true);
  await page.locator("#editor-upload-cancel").click();
  assert.equal(await page.locator('input[name="icon"]').isDisabled(), false);

  // Server rejects corrupt upload -> keeps dialog open and original icon intact!
  mock.behavior.rejectNextUpload = "图片内容无法解码";
  await page.locator('input[name="iconFile"]').setInputFiles({
    name: "corrupt.png",
    mimeType: "image/png",
    buffer: Buffer.from("not-a-valid-png"),
  });
  await page.waitForSelector("#editor-upload-staged:not([hidden])");
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => document.getElementById("form-error")?.textContent === "图片内容无法解码");
  assert.equal(await page.locator("#bookmark-dialog").evaluate((el) => el.open), true);
  assert.equal(await page.locator('[data-bookmark="pin-cached"] img').getAttribute("src"), "/api/icons/pin-cached?v=c2");

  // Valid upload succeeds -> immediately replaces card image & hides auto-refresh when re-opened!
  await page.locator('input[name="iconFile"]').setInputFiles({
    name: "good.png",
    mimeType: "image/png",
    buffer: pngB,
  });
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  const uploadCmd = mock.apiLog.commands.at(-1);
  assert.equal(uploadCmd.iconAction, "upload");
  assert.match(uploadCmd.item.icon, /^data:image\/png;base64,/);
  await page.waitForFunction(() =>
    document.querySelector('[data-bookmark="pin-cached"] img')?.getAttribute("src")?.includes("?v=emb-") &&
    document.querySelector('[data-bookmark="pin-cached"] .site-badge')?.classList.contains("has-favicon"),
  );
  // Re-open uploaded embedded bookmark: auto-refresh button is not offered.
  await page.locator('[data-edit="pin-cached"]').click();
  assert.equal(await page.locator("#editor-icon-refresh").count(), 0);
  await page.locator('#bookmark-form [data-close]').first().click();

  // 8. Clear icon -> card shows initials immediately and batch preview skips it.
  await page.locator('[data-edit="pin-missing"]').click();
  await page.locator("#editor-icon-more summary").click();
  await page.locator('input[name="resetIcon"]').check();
  assert.equal(await page.locator('input[name="icon"]').isDisabled(), true);
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  assert.equal(mock.apiLog.commands.at(-1).iconAction, "clear");
  assert.equal(await page.locator('[data-bookmark="pin-missing"] img').count(), 0);
  assert.equal(await page.locator('[data-bookmark="pin-missing"] .site-badge.has-favicon').count(), 0);

  // Removing remote icon URL also sends iconAction: "clear".
  await page.locator('[data-edit="pin-remote"]').click();
  await page.locator('input[name="icon"]').fill("");
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  assert.equal(mock.apiLog.commands.at(-1).iconAction, "clear");

  // Un-iconed bookmark (item-47: no icon and no icon URL) can also explicitly check disable auto-backfill.
  await page.locator('[data-command="next-page"]').click();
  await page.waitForSelector('[data-bookmark="item-47"]');
  assert.equal(await page.locator('[data-bookmark="item-47"] img').count(), 0);
  await page.locator('[data-edit="item-47"]').click();
  assert.equal(await page.locator("#editor-icon-more").evaluate((el) => el.open), false);
  await page.locator("#editor-icon-more summary").click();
  assert.equal(await page.locator("#editor-reset-icon-label").textContent(), "停用自动补图（仅显示名称缩写）");
  await page.locator('input[name="resetIcon"]').check();
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  assert.equal(mock.apiLog.commands.at(-1).iconAction, "clear");
  await page.locator('[data-command="previous-page"]').click();
  await page.waitForSelector('[data-bookmark="item-0"]');

  // Create new bookmark without icon omits iconAction.
  await page.locator("#add").click();
  await page.locator('input[name="url"]').fill("https://brand-new.example.test/");
  await page.locator('input[name="title"]').fill("BrandNew");
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  const createCmd = mock.apiLog.commands.at(-1);
  assert.equal(createCmd.kind, "create-bookmark");
  assert.equal("iconAction" in createCmd, false);

  // 9. Task 4.3: Batch backfill from a paginated search view (preserves search, route, offset).
  await page.locator("#search").fill("needle");
  await page.waitForFunction(() => document.querySelector("#view h1")?.textContent === "搜索结果");
  await page.locator('[data-command="next-page"]').click();
  await page.waitForSelector('[data-bookmark="item-45"]');
  assert.equal(await page.locator('[data-bookmark="item-45"] img').count(), 0);
  const expectedPreview = mock.computePreview();
  assert.equal(expectedPreview.cleared, 3); // pin-missing, pin-remote & un-iconed item-46 were cleared

  // Open backfill panel -> preview only, cancel leaves state untouched.
  await page.locator("#icon-backfill-open").click();
  await page.waitForSelector(".icon-job-panel");
  const panelText = await page.locator(".icon-job-panel").innerText();
  assert.ok(panelText.includes(String(expectedPreview.candidates)));
  assert.ok(panelText.includes(String(expectedPreview.existing)));
  assert.ok(panelText.includes(String(expectedPreview.cleared)));
  assert.ok(panelText.includes("实例 IP"));
  assert.equal(mock.apiLog.startCalls, 0);
  await page.locator('#bookmark-form button[data-close]').last().click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  assert.equal(mock.apiLog.startCalls, 0);

  // Re-open -> 409 conflict on start -> re-preview -> confirm start -> running progress!
  mock.behavior.staleNextStart = true;
  await page.locator("#icon-backfill-open").click();
  await page.waitForSelector('[data-icon-repreview]');
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForFunction(() => document.getElementById("form-error")?.textContent.includes("重新预览"));
  await page.locator("[data-icon-repreview]").click();
  await page.waitForFunction(() => document.getElementById("form-error")?.hidden === true);
  await page.locator('#bookmark-form button[type="submit"]').click();
  await page.waitForSelector("progress.icon-job-progress");
  assert.equal(await page.locator('#bookmark-form button[type="submit"]').count(), 0);

  // Close panel while running -> verify polling stops!
  await page.locator('#bookmark-form [data-close]').first().click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);
  const callsAfterClose = mock.apiLog.currentCalls;
  await delay(900);
  assert.equal(mock.apiLog.currentCalls, callsAfterClose, "polling must stop while backfill panel is closed");

  // Re-open while running -> resumes progress, then finishes -> displays reasons & reloads current page preserving search + offset!
  mock.behavior.currentJob.succeeded = 2;
  await page.locator("#icon-backfill-open").click();
  await page.waitForSelector("progress.icon-job-progress");
  assert.ok((await page.locator(".icon-job-panel").innerText()).includes("2 /"));

  // Complete the job on mock server and wait for poll to pick it up.
  mock.completeRunningJob();
  await page.waitForSelector(".icon-job-reasons");
  const doneText = await page.locator(".icon-job-panel").innerText();
  assert.ok(doneText.includes("最近一次补图已完成"));
  assert.ok(doneText.includes("内网或受限地址"));
  assert.ok(doneText.includes("站点需要登录"));

  // Verify search term, route hash, offset (page 2), and newly backfilled icon on item-45 are preserved & visible!
  assert.equal(await page.locator("#search").inputValue(), "needle");
  assert.deepEqual(await page.evaluate(() => ({ hash: location.hash, offset: pageData.offset })), { hash: "#work", offset: 48 });
  await page.waitForFunction(() =>
    document.querySelector('[data-bookmark="item-45"] img')?.getAttribute("src") === "/api/icons/item-45?v=batch-item-45" &&
    document.querySelector('[data-bookmark="item-45"] .site-badge')?.classList.contains("has-favicon"),
  );
  // Cleared bookmarks must stay cleared (still 3 cleared in updated preview).
  assert.equal(mock.computePreview().cleared, 3);
  await page.locator('#bookmark-form [data-close]').first().click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);

  // 10. Interrupted job state & re-preview on narrow mobile viewport (375x812).
  mock.behavior.currentJob = {
    id: "job-interrupted",
    status: "interrupted",
    total: 5,
    succeeded: 2,
    skipped: 1,
    failed: 0,
    reasons: { "内网或受限地址": 1 },
  };
  await page.setViewportSize({ width: 360, height: 740 });
  await page.locator("#toggle-nav").click();
  await page.waitForSelector("#sidebar.is-open");
  await page.locator("#icon-backfill-open").click();
  await page.waitForSelector(".icon-job-panel");
  assert.equal(await page.locator("#sidebar.is-open").count(), 0);
  assert.ok((await page.locator(".icon-job-panel").innerText()).includes("已中断"));
  const narrowBackfillOverflow = await page.evaluate(() => {
    const dlg = document.getElementById("bookmark-dialog");
    return {
      dialogOverflow: dlg.scrollWidth > dlg.clientWidth + 1,
      pageOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
    };
  });
  assert.deepEqual(narrowBackfillOverflow, { dialogOverflow: false, pageOverflow: false });
  await page.locator('#bookmark-form [data-close]').first().click();
  await page.waitForFunction(() => !document.getElementById("bookmark-dialog").open);

  // Open bookmark editor on narrow 360x740 viewport -> verify save visible without scroll, square preview, touchable controls, scrollable body, zero horizontal overflow.
  await page.locator('[data-edit="item-45"]').click();
  await page.waitForSelector("#bookmark-dialog[open]");
  await page.waitForSelector('#editor-icon-preview .site-badge.has-favicon');
  await page.locator("#editor-icon-more summary").click();
  const narrowEditorMetrics = await page.evaluate(() => {
    const dlg = document.getElementById("bookmark-dialog");
    const body = dlg.querySelector(".dialog-body");
    const badge = dlg.querySelector("#editor-icon-preview .site-badge").getBoundingClientRect();
    const img = dlg.querySelector("#editor-icon-preview img").getBoundingClientRect();
    const save = dlg.querySelector('button[type="submit"]').getBoundingClientRect();
    const uploadBtn = document.getElementById("editor-upload-trigger").getBoundingClientRect();
    return {
      dialogHeight: Math.round(dlg.getBoundingClientRect().height),
      dialogOverflow: dlg.scrollWidth > dlg.clientWidth + 1,
      pageOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
      bodyOverflowY: getComputedStyle(body).overflowY,
      badge: { w: Math.round(badge.width), h: Math.round(badge.height) },
      img: { w: Math.round(img.width), h: Math.round(img.height) },
      saveVisibleWithoutScroll: save.top >= 0 && save.bottom <= window.innerHeight && save.height >= 36,
      uploadBtnTouchable: uploadBtn.height >= 36,
    };
  });
  assert.equal(narrowEditorMetrics.dialogOverflow, false);
  assert.equal(narrowEditorMetrics.pageOverflow, false);
  assert.equal(narrowEditorMetrics.bodyOverflowY, "auto");
  assert.deepEqual(narrowEditorMetrics.badge, { w: 40, h: 40 });
  assert.deepEqual(narrowEditorMetrics.img, { w: 24, h: 24 });
  assert.equal(narrowEditorMetrics.saveVisibleWithoutScroll, true, JSON.stringify(narrowEditorMetrics));
  assert.equal(narrowEditorMetrics.uploadBtnTouchable, true);
  await page.locator('#bookmark-form [data-close]').first().click();

  assert.deepEqual(externalRequests, [], `unexpected external browser requests: ${externalRequests.join(", ")}`);
  assert.deepEqual(pageErrors, [], `unexpected page errors: ${pageErrors.join("; ")}`);
  console.log(JSON.stringify({
    status: "ok",
    browser: browser.version(),
    externalRequests: externalRequests.length,
    commands: mock.apiLog.commands.length,
    refreshes: mock.apiLog.refreshes.length,
    previewCalls: mock.apiLog.previewCalls,
    startCalls: mock.apiLog.startCalls,
    desktop1280x800: desktopEditorMetrics,
    mobile360x740: narrowEditorMetrics,
  }, null, 2));
} finally {
  if (browser) await browser.close();
  mock.server.close();
}
