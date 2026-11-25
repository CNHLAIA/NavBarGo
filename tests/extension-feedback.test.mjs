import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

function extension(fetch, executeScript, pairingOrigin = null) {
  let receiveMessage;
  let configuration = { origin: "https://example.test", token: "test" };
  const event = { addListener() {} };
  const session = {};
  const action = { setBadgeText() {}, setBadgeBackgroundColor() {}, setTitle() {} };
  const chrome = {
    action, permissions: { remove: async () => true }, scripting: { executeScript },
    runtime: {
      getManifest: () => pairingOrigin ? {
        host_permissions: ["https://nav.example.test/*"],
        content_scripts: [{ include_globs: [pairingOrigin + "/*"] }],
      } : {},
      onMessage: { addListener(listener) { receiveMessage = listener; } }, onInstalled: event, onStartup: event,
    },
    alarms: { onAlarm: event }, contextMenus: { onClicked: event },
    storage: {
      onChanged: event,
      local: {
        get: () => ({ configuration }),
        set: value => { configuration = value.configuration; },
      },
      session: { get: () => session, set: value => Object.assign(session, value) },
    },
  };
  const load = name => vm.runInContext(readFileSync(new URL("../extension/" + name, import.meta.url), "utf8"), context);
  const context = vm.createContext({ chrome, fetch, URL, AbortSignal, importScripts: (...names) => names.forEach(load) });
  load("background.js");
  const tab = { id: 9, url: "https://page.test/" };
  return { context, load, chrome, receiveMessage, configuration: () => configuration, save: () => context.captureFromMenu({ menuItemId: "navbargo-inbox", pageUrl: tab.url }, tab), session };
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
    const { save, session } = extension(async (_url, options) => {
      if (options.method === "GET") return Response.json([]);
      requests++;
      return response();
    }, async () => { throw new Error("Restricted page"); });
    await save();
    assert.equal(requests, 1);
    assert.equal(session.lastCapture.message, expected);
    assert.equal(session.lastCapture.error, label !== "saved");
  });
}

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

test("generic package accepts manual setup and uses it for the next capture", async () => {
  const origin = "https://other.example.test";
  const urls = [];
  const env = extension(async (url, options) => {
    urls.push(url);
    return Response.json(options.method === "GET" ? [] : { id: "saved" });
  }, async () => []);
  assert.equal(env.receiveMessage({ type: "navbargo-pairing", origin, action: "detect" },
    { origin, frameId: 0 }, assert.fail), undefined);
  let submit;
  const button = {};
  const form = { elements: { origin: {}, token: {} }, querySelector: () => button,
    addEventListener(_, listener) { submit = listener; } };
  const elements = { "#settings": form, "#status": { toggleAttribute() {} },
    "#authorization-status": { dataset: {} }, "#open-site": {} };
  env.context.document = { querySelector: selector => elements[selector] };
  env.chrome.permissions.request = async ({ origins }) => {
    assert.deepEqual(Array.from(origins), [origin + "/*"]);
    return true;
  };
  env.load("panel.js");
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(form.elements.origin.value, "https://example.test");
  form.elements.origin.value = origin;
  form.elements.token.value = "fixture";
  submit({ preventDefault() {} });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(env.configuration().origin, origin);
  assert.equal(elements["#authorization-status"].dataset.state, "authorized");
  await env.save();
  assert.equal(urls.at(-1), origin + "/api/extension/bookmarks");
  assert.equal(env.session.lastCapture.error, false);
});
