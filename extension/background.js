"use strict";

importScripts("shared.js", "feedback.js");

// The build also restricts script injection to this exact origin, including its port.
const pairingGlob = chrome.runtime.getManifest().content_scripts?.[0]?.include_globs?.[0];
const pairingOrigin = pairingGlob ? new URL(pairingGlob).origin : null;

chrome.runtime.onMessage.addListener((message, sender, respond) => {
  if (!pairingOrigin || message?.type !== "navbargo-pairing" || sender.frameId !== 0 ||
      sender.origin !== pairingOrigin || message.origin !== pairingOrigin) return;
  pairFromPage(message).then(
    (state) => respond({ state }),
    (error) => respond({ error: error.message }),
  );
  return true;
});

async function pairFromPage({ action, token }) {
  if (action === "detect") return "ready";
  if (action === "sync-folders") {
    await refreshMenus();
    return "ready";
  }
  if (action === "status") {
    const current = await settings();
    return authorizationState(current?.origin === pairingOrigin ? current : null);
  }
  if (action !== "authorize" || typeof token !== "string" || !token || token.length > 256) {
    throw new Error("扩展授权请求无效");
  }
  const next = { origin: pairingOrigin, token };
  await fetchFolders(next);
  const previous = await settings();
  await chrome.storage.local.set({ configuration: next });
  if (previous && previous.origin !== next.origin) {
    await releaseSitePermission(permissionFor(previous.origin));
  }
  return "authorized";
}

const rootMenu = "navbargo-save";
const inboxMenu = "navbargo-inbox";
const folderMenuPrefix = "navbargo-save-folder-";
const folderSyncAlarm = "navbargo-folder-sync";
const bookmarkBodyLimit = 16 * 1024;
const iconURLLimit = 8192;
const utf8 = new TextEncoder();
let menuUpdate = Promise.resolve();

chrome.runtime.onInstalled.addListener(startMenus);
chrome.runtime.onStartup.addListener(startMenus);
chrome.alarms.onAlarm.addListener(({ name }) => {
  if (name === folderSyncAlarm) void refreshMenus();
});
chrome.storage.onChanged.addListener((changes, area) => {
  if (area === "local" && changes.configuration) void refreshMenus();
});
chrome.contextMenus.onClicked.addListener((info, tab) => { void captureFromMenu(info, tab); });

function startMenus() {
  void chrome.alarms.create(folderSyncAlarm, { periodInMinutes: 0.5 });
  void refreshMenus(true);
}

function refreshMenus(force = false) {
  menuUpdate = menuUpdate.then(() => updateMenus(force)).catch((error) => console.warn("NavBarGo menu:", error.message));
  return menuUpdate;
}

function createMenu(id, title, parentId) {
  return new Promise((resolve, reject) => {
    chrome.contextMenus.create({
      id, title, parentId, contexts: ["page", "link"], documentUrlPatterns: ["http://*/*", "https://*/*"],
    }, () => {
      if (chrome.runtime.lastError) reject(new Error(chrome.runtime.lastError.message));
      else resolve();
    });
  });
}

async function updateMenus(force) {
  const config = await settings();
  const { folderMenu } = await chrome.storage.session.get("folderMenu");
  let folders = [];
  let supportsIconURL = false;
  if (config?.token) {
    try {
      ({ folders, supportsIconURL } = await fetchFolders(config));
    } catch (error) {
      if (!force && folderMenu?.origin === config.origin && error.status !== 401) return;
    }
  }
  const origin = config?.origin || "";
  const signature = JSON.stringify(folders.map(({ id, name, parent }) => [id, name, parent]));
  const nextFolderMenu = { origin, signature, supportsIconURL };
  const current = await settings();
  if (config?.origin !== current?.origin || config?.token !== current?.token) return;

  if (!force && folderMenu?.origin === origin && folderMenu.signature === signature) {
    if (folderMenu.supportsIconURL !== supportsIconURL) {
      await chrome.storage.session.set({ folderMenu: nextFolderMenu });
    }
    return;
  }

  const children = new Map();
  for (const folder of folders) {
    if (!children.has(folder.parent)) children.set(folder.parent, []);
    children.get(folder.parent).push(folder);
  }
  async function addFolders(folderID, parentMenu) {
    for (const folder of children.get(folderID) || []) {
      const save = folderMenuPrefix + folder.id;
      if (children.has(folder.id)) {
        const group = "navbargo-group-" + folder.id;
        await createMenu(group, folder.name, parentMenu);
        await createMenu(save, "保存到此文件夹", group);
        await addFolders(folder.id, group);
      } else {
        await createMenu(save, folder.name, parentMenu);
      }
    }
  }

  await chrome.storage.session.remove("folderMenu");
  await chrome.contextMenus.removeAll();
  await createMenu(rootMenu, "收藏到 NavBarGo");
  await createMenu(inboxMenu, "未归类", rootMenu);
  await addFolders("", rootMenu);
  await chrome.storage.session.set({ folderMenu: nextFolderMenu });
}

function capturedIconURL(value) {
  if (typeof value !== "string" || value.length > iconURLLimit ||
      !/^https?:\/\/[^/?#\\]/i.test(value) || /\p{Cc}/u.test(value)) return "";
  try {
    const icon = new URL(value);
    if (icon.username || icon.password || utf8.encode(value).length > iconURLLimit) return "";
    return value;
  } catch {
    return "";
  }
}

async function captureFromMenu(info, tab) {
  const menuID = String(info.menuItemId);
  const inbox = menuID === inboxMenu;
  if (!inbox && !menuID.startsWith(folderMenuPrefix)) return;
  const folder = inbox ? "" : menuID.slice(folderMenuPrefix.length);
  const url = info.linkUrl || info.pageUrl || tab?.url;
  const target = captureDocument(tab?.id, tab?.url || info.pageUrl);
  let result;
  try {
    if (!url || !/^https?:\/\//i.test(url)) throw new Error("仅支持收藏 HTTP 或 HTTPS 网页");
    const config = await settings();
    const { folderMenu } = await chrome.storage.session.get("folderMenu");
    if (!inbox && folderMenu?.origin !== config?.origin) throw new Error("目录正在更新，请重试");
    const item = { url, title: info.linkUrl ? "" : tab?.title || "", folder };
    if (!info.linkUrl && url === tab?.url && folderMenu?.origin === config?.origin && folderMenu?.supportsIconURL) {
      const icon = capturedIconURL(tab.favIconUrl);
      if (icon && utf8.encode(JSON.stringify({ ...item, icon })).length <= bookmarkBodyLimit) {
        item.icon = icon;
      }
    }
    const { value: saved } = await callInstance(config, "/api/extension/bookmarks", item);
    if (!saved?.id) throw new Error("无法确认收藏结果，请检查连接");
    result = { message: "收藏成功", error: false };
  } catch (error) {
    result = { message: error.message, error: true };
    if (error.status === 401 || error.status === 422) void refreshMenus();
  }
  const scope = tab?.id !== undefined ? { tabId: tab.id } : {};
  await Promise.allSettled([
    target.then((page) => {
      if (page) return chrome.scripting.executeScript({
        target: page.target, injectImmediately: true, func: showCaptureFeedback, args: [result, page.timeOrigin],
      });
    }),
    chrome.storage.session.set({ lastCapture: result }),
    chrome.action.setBadgeText({ ...scope, text: result.error ? "!" : "✓" }),
    chrome.action.setBadgeBackgroundColor({ ...scope, color: result.error ? "#a12428" : "#225536" }),
    chrome.action.setTitle({ ...scope, title: result.message }),
  ]);
}
