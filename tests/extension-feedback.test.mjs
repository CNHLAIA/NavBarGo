import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

function extension(fetch, executeScript, pairingOrigin = null) {
  let receiveMessage;
  let configuration = { origin: "https://example.test", token: "test" };
  const event = { addListener() {} };
  const session = {};
  const menus = new Map();
  const scripts = new Map();
  const grantedOrigins = new Set();
  const panelURL = "chrome-extension://test/panel.html";

  function sendMessage(message, sender) {
    return new Promise(resolve => {
      if (receiveMessage(message, sender, resolve) !== true) resolve(undefined);
    });
  }

  const action = { setBadgeText() {}, setBadgeBackgroundColor() {}, setTitle() {} };
  const chrome = {
    action,
    permissions: {
      contains: async ({ origins }) => origins.every(origin => grantedOrigins.has(origin)),
      remove: async ({ origins }) => origins.every(origin => grantedOrigins.delete(origin)),
    },
    scripting: {
      executeScript,
      getRegisteredContentScripts: async ({ ids }) => ids.map(id => scripts.get(id)).filter(Boolean),
      registerContentScripts: async values => values.forEach(script => scripts.set(script.id, script)),
      updateContentScripts: async values => values.forEach(script => scripts.set(script.id, script)),
      unregisterContentScripts: async ({ ids }) => ids.forEach(id => scripts.delete(id)),
    },
    runtime: {
      getURL: () => panelURL,
      sendMessage: message => sendMessage(message, { url: panelURL }),
      getManifest: () => pairingOrigin ? {
        host_permissions: ["https://nav.example.test/*"],
        content_scripts: [{ include_globs: [pairingOrigin + "/*"] }],
      } : {},
      onMessage: { addListener(listener) { receiveMessage = listener; } }, onInstalled: event, onStartup: event,
    },
    alarms: { onAlarm: event },
    contextMenus: {
      onClicked: event,
      create: (menu, callback) => { menus.set(menu.id, menu); callback(); },
      removeAll: () => menus.clear(),
    },
    storage: {
      onChanged: event,
      local: {
        get: () => ({ configuration }),
        set: value => { configuration = value.configuration; },
      },
      session: {
        get: () => session,
        set: value => Object.assign(session, value),
        remove: key => { delete session[key]; },
      },
    },
  };
  const load = name => vm.runInContext(readFileSync(new URL("../extension/" + name, import.meta.url), "utf8"), context);
  const context = vm.createContext({ chrome, fetch, URL, AbortSignal, TextEncoder, importScripts: (...names) => names.forEach(load) });
  load("background.js");
  const tab = { id: 9, url: "https://page.test/" };
  return { context, load, chrome, receiveMessage, sendMessage, scripts, grantedOrigins,
    configuration: () => configuration,
    save: (info, fields) => context.captureFromMenu(
      { menuItemId: "navbargo-inbox", pageUrl: tab.url, ...info }, { ...tab, ...fields },
    ),
    session, menus };
}

test("waits for confirmation and delivers feedback only to the original document", async () => {
  let confirm;
  const response = new Promise(resolve => { confirm = resolve; });
  const injections = [];
  const { save, session } = extension(() => response, async injection => {
    injections.push(injection);
    return [{ documentId: "original", result: { url: "https://page.test/", timeOrigin: 1234 } }];
  });
  const saving = save();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(session.lastCapture, undefined);
  assert.equal(injections.length, 1);
  confirm(Response.json({ id: "new-bookmark" }, { status: 201 }));
  await saving;
  assert.deepEqual(Array.from(injections[1].target.documentIds), ["original"]);
  assert.equal(injections[1].args[0].message, "收藏成功");
  assert.equal(injections[1].args[1], 1234);

  // A replacement document at the same URL must be left untouched.
  const render = injections[1].func.toString();
  vm.runInNewContext(`(${render})(...args)`, {
    args: injections[1].args, performance: { timeOrigin: 5678 },
    get document() { assert.fail("feedback reached a different document"); },
  });
});

for (const [label, response, expected] of [
  ["saved", () => Response.json({ id: "new-bookmark" }, { status: 201 }), "收藏成功"],
  ["duplicate", () => Response.json({ message: "同一位置已收藏这个网址" }, { status: 422 }), "同一位置已收藏这个网址"],
  ["revoked", () => Response.json({ message: "扩展授权失效，请重新授权" }, { status: 401 }), "扩展授权失效，请重新授权"],
  ["timeout", () => Promise.reject(new Error("timeout")), "无法确认收藏结果，请检查连接"],
  ["missing acknowledgement", () => Response.json({}), "无法确认收藏结果，请检查连接"],
]) {
  test(`restricted page preserves the ${label} result without retrying the save`, async () => {
    let requests = 0;
    const { context, save, session } = extension(async (_url, options) => {
      if (options.method === "GET") {
        return Response.json([], { headers: { "NavBarGo-Bookmark-Icon-URL": "1" } });
      }
      assert.equal(JSON.parse(options.body).icon, "https://cdn.example.test/icon.png");
      requests++;
      return response();
    }, async () => { throw new Error("Restricted page"); });
    await context.refreshMenus();
    await save({}, { favIconUrl: "https://cdn.example.test/icon.png" });
    assert.equal(requests, 1);
    assert.equal(session.lastCapture.message, expected);
    assert.equal(session.lastCapture.error, label !== "saved");
  });
}

test("folder sync records icon URL support for each instance without rebuilding unchanged menus", async () => {
  const originalOrigin = "https://example.test";
  const otherOrigin = "https://other.example.test";
  const folder = { id: "work", name: "Work", parent: "" };
  let advertiseSupport = false;
  const env = extension(async url => {
    const { origin } = new URL(url);
    return Response.json([folder], origin === originalOrigin && advertiseSupport
      ? { headers: { "NavBarGo-Bookmark-Icon-URL": "1" } }
      : {});
  }, async () => []);
  assert.equal(env.session.folderMenu, undefined);
  await env.context.refreshMenus();
  assert.equal(env.session.folderMenu.supportsIconURL, false);
  const originalMenu = env.menus.get("navbargo-save-folder-work");
  assert.ok(originalMenu);

  advertiseSupport = true;
  await env.context.refreshMenus();
  assert.equal(env.session.folderMenu.supportsIconURL, true);
  assert.equal(env.menus.get(originalMenu.id), originalMenu);
  advertiseSupport = false;
  await env.context.refreshMenus();
  assert.equal(env.session.folderMenu.supportsIconURL, false);
  assert.equal(env.menus.get(originalMenu.id), originalMenu);

  advertiseSupport = true;
  await env.context.refreshMenus();
  env.chrome.storage.local.set({ configuration: { origin: otherOrigin, token: "another" } });
  await env.context.refreshMenus();
  assert.equal(env.session.folderMenu.origin, otherOrigin);
  assert.equal(env.session.folderMenu.supportsIconURL, false);
});

test("capture saves only a usable icon URL reported for the current page and supported instance", async () => {
  const posts = [];
  const folder = { id: "work", name: "Work", parent: "" };
  const env = extension(async (address, options) => {
    const url = new URL(address);
    if (options.method === "GET") {
      assert.equal(url.pathname, "/api/extension/folders");
      return Response.json([folder], { headers: { "NavBarGo-Bookmark-Icon-URL": "1" } });
    }
    assert.equal(url.pathname, "/api/extension/bookmarks");
    posts.push(JSON.parse(options.body));
    return Response.json({ id: "saved" });
  }, async () => []);

  const favicon = "https://cdn.example.test/icon.png?size=32&theme=dark";
  const save = async (info, tab, expected) => {
    const count = posts.length;
    await env.save(info, tab);
    assert.equal(posts.length, count + 1);
    assert.equal(env.session.lastCapture.error, false);
    assert.deepEqual(posts.at(-1), expected);
  };
  const current = { url: "https://page.test/", title: "Current page", folder: "" };
  const tab = { favIconUrl: favicon, title: current.title };
  await save({}, tab, current);
  await env.context.refreshMenus();
  await save({}, tab, { ...current, icon: favicon });
  await save({ menuItemId: "navbargo-save-folder-work" }, tab, { ...current, icon: favicon, folder: "work" });
  await save({ linkUrl: "https://another.test/" }, tab, { url: "https://another.test/", title: "", folder: "" });
  await save({ pageUrl: "https://another.test/" }, tab, { ...current, url: "https://another.test/" });

  for (const favIconUrl of [undefined, "file:///logo.png", "https://", "/favicon.ico", "https:///logo.png",
    "https://user:secret@cdn.example.test/logo.png", "https://cdn.example.test/" + "a".repeat(8192),
    "https://cdn.example.test/" + "图".repeat(3000)]) {
    await save({}, { ...tab, favIconUrl }, current);
  }

  const longURL = "https://page.test/" + "a".repeat(8100);
  const longIcon = "https://cdn.example.test/" + "a".repeat(8100);
  const longTitle = "Page title ".repeat(36);
  await save({ pageUrl: longURL }, { url: longURL, favIconUrl: longIcon, title: longTitle },
    { url: longURL, title: longTitle, folder: "" });

  env.chrome.storage.local.set({ configuration: { origin: "https://other.example.test", token: "another" } });
  await save({}, tab, current);
});

test("only the configured top-level origin can pair, including its port", async () => {
  const origin = "https://nav.example.test:8443";
  const env = extension(async url => {
    assert.equal(url, origin + "/api/extension/folders");
    return Response.json([]);
  }, async () => [], origin);
  const message = { type: "navbargo-pairing", action: "authorize", origin, token: "fixture" };
  for (const sender of [{ origin, frameId: 1 }, { origin: "https://other.example.test", frameId: 0 },
    { origin: "https://nav.example.test", frameId: 0 }]) {
    assert.equal(env.receiveMessage(message, sender, assert.fail), undefined);
  }
  assert.equal(env.configuration().token, "test");
  const reply = await new Promise(resolve => {
    assert.equal(env.receiveMessage(message, { origin, frameId: 0 }, resolve), true);
  });
  assert.equal(reply.state, "authorized");
  assert.equal(env.configuration().origin, origin);
});

function loadSettingsPanel(env) {
  let submit;
  const button = {};
  const form = { elements: { origin: {}, token: {}, pagePairing: {} }, querySelector: () => button,
    addEventListener(_, listener) { submit = listener; } };
  const elements = { "#settings": form, "#status": { toggleAttribute() {} },
    "#authorization-status": { dataset: {} }, "#open-site": {},
    "#page-pairing-option": {}, "#page-pairing-hint": {} };
  env.context.document = { querySelector: selector => elements[selector] };
  env.chrome.permissions.request = async ({ origins }) => {
    for (const origin of origins) env.grantedOrigins.add(origin);
    return true;
  };
  env.load("panel.js");
  return {
    elements, fields: form.elements,
    submit() { submit({ preventDefault() {} }); },
  };
}

test("generic package accepts manual setup and uses it for the next capture", async () => {
  const origin = "https://other.example.test";
  const urls = [];
  const env = extension(async (url, options) => {
    urls.push(url);
    return Response.json(options.method === "GET" ? [] : { id: "saved" });
  }, async () => []);
  const detect = () => env.sendMessage({ type: "navbargo-pairing", origin, action: "detect" }, { origin, frameId: 0 });
  assert.equal(await detect(), null);
  const panel = loadSettingsPanel(env);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(panel.fields.origin.value, "https://example.test");
  panel.fields.origin.value = origin;
  panel.fields.token.value = "fixture";
  panel.submit();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(env.configuration().origin, origin);
  assert.equal(panel.elements["#authorization-status"].dataset.state, "authorized");
  assert.deepEqual([...env.grantedOrigins], [origin + "/*"]);
  assert.equal(await detect(), null);
  assert.equal(env.scripts.size, 0);
  await env.save();
  assert.equal(urls.at(-1), origin + "/api/extension/bookmarks");
  assert.equal(env.session.lastCapture.error, false);
});

test("generic settings enable pairing only for the explicitly selected HTTPS origin", async () => {
  const origin = "https://nav.example.test:8443";
  const hostPermission = "https://nav.example.test/*";
  const env = extension(async url => {
    assert.equal(url, origin + "/api/extension/folders");
    return Response.json([]);
  }, async () => []);
  env.chrome.storage.local.set({ configuration: null });
  const panel = loadSettingsPanel(env);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(panel.elements["#page-pairing-option"].hidden, false);
  panel.fields.origin.value = origin;
  panel.fields.token.value = "";
  panel.fields.pagePairing.checked = true;
  panel.submit();
  await new Promise(resolve => setImmediate(resolve));

  assert.equal(env.configuration().origin, origin);
  assert.equal(env.configuration().token, "");
  assert.equal(env.configuration().pagePairing, true);
  assert.deepEqual([...env.grantedOrigins], [hostPermission]);
  const [script] = env.scripts.values();
  assert.deepEqual(Array.from(script.matches), [hostPermission]);
  assert.deepEqual(Array.from(script.js), ["pairing.js"]);
  const frame = { origin, frameId: 0 };
  const send = (action, sender = frame, address = sender.origin) => env.sendMessage(
    { type: "navbargo-pairing", action, origin: address, token: "authorized-token" }, sender,
  );
  assert.equal((await send("detect")).state, "ready");
  assert.equal(await send("authorize", { origin: "https://nav.example.test", frameId: 0 }), null);
  assert.equal(await send("authorize", { origin: "https://else.example.test", frameId: 0 }), null);
  assert.equal(await send("authorize", { origin, frameId: 2 }), undefined);
  assert.equal(await send("authorize", frame, "https://else.example.test"), undefined);
  assert.equal(env.configuration().token, "");

  assert.equal((await send("authorize")).state, "authorized");
  assert.equal(env.configuration().token, "authorized-token");
  assert.equal(env.configuration().pagePairing, true);
  env.grantedOrigins.delete(hostPermission);
  assert.equal(await send("detect"), null);
  assert.equal(await send("authorize"), null);
  await env.context.refreshSourcePairing();
  assert.equal(env.scripts.size, 0);
  env.grantedOrigins.add(hostPermission);
  await env.context.refreshSourcePairing();
  assert.equal(env.scripts.size, 1);

  // Turning the option off also disables a bridge that has already been injected.
  env.chrome.storage.local.set({ configuration: { origin, token: "authorized-token" } });
  await env.context.refreshSourcePairing();
  assert.equal(env.scripts.size, 0);
  assert.equal(await send("detect"), null);
  assert.equal(env.configuration().token, "authorized-token");
});
