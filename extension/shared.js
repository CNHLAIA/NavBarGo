"use strict";

// A packaged extension can be bound to one exact HTTPS origin, including its port.
const pairingGlob = chrome.runtime.getManifest().content_scripts?.[0]?.include_globs?.[0];
const packagedPairingOrigin = pairingGlob ? new URL(pairingGlob).origin : null;

function instanceOrigin(input) {
  const url = new URL(input.trim());
  const local = url.hostname === "localhost" || url.hostname === "127.0.0.1";
  if ((url.protocol !== "https:" && !(local && url.protocol === "http:")) ||
      url.username || url.password || url.pathname !== "/" || url.search || url.hash) {
    throw new Error("请输入实例的 HTTPS 地址，例如 https://nav.example.com");
  }
  return url.origin;
}

function permissionFor(origin) {
  return origin.replace(/:\d+$/, "") + "/*";
}

async function releaseSitePermission(pattern) {
  if (!chrome.runtime.getManifest().host_permissions?.includes(pattern)) {
    await chrome.permissions.remove({ origins: [pattern] }).catch(() => false);
  }
}

async function settings() {
  const { configuration } = await chrome.storage.local.get("configuration");
  return configuration || null;
}

async function fetchFolders(config) {
  const { value: folders, headers } = await callInstance(config, "/api/extension/folders");
  if (!Array.isArray(folders)) throw new Error("实例返回的目录格式无效");
  return { folders, supportsIconURL: headers.get("NavBarGo-Bookmark-Icon-URL") === "1" };
}

async function authorizationState(config) {
  if (!config?.token) return "unconfigured";
  try {
    await fetchFolders(config);
    return "authorized";
  } catch (error) {
    return error.status === 401 ? "expired" : "unverified";
  }
}

async function callInstance(config, path, item) {
  if (!config?.token) throw new Error("请先打开扩展设置，填写由所有者生成的授权码");
  const response = await fetch(config.origin + path, {
    method: item ? "POST" : "GET",
    redirect: "error",
    credentials: "omit",
    signal: AbortSignal.timeout(8000),
    headers: { Authorization: "Bearer " + config.token, ...(item ? { "Content-Type": "application/json" } : {}) },
    body: item ? JSON.stringify(item) : undefined,
  }).catch(() => {
    throw new Error(item ? "无法确认收藏结果，请检查连接" : "无法连接到实例，请检查地址、网络及扩展的站点权限");
  });
  const value = await response.json().catch(() => ({}));
  if (!response.ok) {
    const error = new Error(value?.message || "实例未能完成请求");
    error.status = response.status;
    throw error;
  }
  return { value, headers: response.headers };
}
