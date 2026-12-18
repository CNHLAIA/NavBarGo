import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const context = vm.createContext({ URL, document: { getElementById: () => null } });
vm.runInContext(readFileSync(new URL("../web/library.js", import.meta.url), "utf8"), context);
vm.runInContext(readFileSync(new URL("../web/view-state.js", import.meta.url), "utf8"), context);

function makeElement(nodeName, attrs = {}, children = []) {
  const attrMap = new Map(Object.entries(attrs));
  const node = {
    nodeType: 1,
    nodeName: nodeName.toUpperCase(),
    childNodes: [],
    parentNode: null,
    complete: true,
    naturalWidth: 16,
    get children() {
      return this.childNodes.filter((c) => c.nodeType === 1);
    },
    get firstChild() {
      return this.childNodes[0] || null;
    },
    get nextSibling() {
      if (!this.parentNode) return null;
      const idx = this.parentNode.childNodes.indexOf(this);
      return idx >= 0 ? this.parentNode.childNodes[idx + 1] || null : null;
    },
    get classList() {
      const tokens = () => (attrMap.get("class") || "").split(/\s+/).filter(Boolean);
      return {
        contains: (name) => tokens().includes(name),
        add: (name) => {
          const list = tokens();
          if (!list.includes(name)) attrMap.set("class", [...list, name].join(" "));
        },
        remove: (name) => {
          attrMap.set("class", tokens().filter((t) => t !== name).join(" "));
        },
      };
    },
    hasAttribute: (name) => attrMap.has(name),
    getAttribute: (name) => (attrMap.has(name) ? attrMap.get(name) : null),
    setAttribute: (name, value) => attrMap.set(name, String(value)),
    removeAttribute: (name) => attrMap.delete(name),
    getAttributeNames: () => [...attrMap.keys()],
    get attributes() {
      return [...attrMap.entries()].map(([name, value]) => ({ name, value }));
    },
    matches: () => false,
    querySelector(selector) {
      if (selector === "img") {
        for (const child of this.childNodes) {
          if (child.nodeName === "IMG") return child;
          const nested = child.querySelector?.(selector);
          if (nested) return nested;
        }
      }
      return null;
    },
    insertBefore(child, ref) {
      if (child.parentNode) child.remove();
      child.parentNode = this;
      const idx = ref ? this.childNodes.indexOf(ref) : -1;
      if (idx >= 0) this.childNodes.splice(idx, 0, child);
      else this.childNodes.push(child);
      return child;
    },
    remove() {
      if (!this.parentNode) return;
      const idx = this.parentNode.childNodes.indexOf(this);
      if (idx >= 0) this.parentNode.childNodes.splice(idx, 1);
      this.parentNode = null;
    },
  };
  for (const child of children) node.insertBefore(child, null);
  return node;
}

test("cards show initials without loading the bookmark origin or remote icon URLs", () => {
  const bookmarks = [
    { title: "alpha", url: "https://alpha.example.test/panel" },
    { title: "bravo", url: "https://bravo.example.test/", icon: "https://icons.example.test/bravo.png" },
    { title: "Calendar", url: "https://calendar.example.test/" },
  ];
  for (const bookmark of bookmarks) {
    const html = context.bookmarkCard({ id: "test", ...bookmark });
    assert.ok(html.includes(`href="${bookmark.url}"`));
    assert.ok(html.includes(`class="site-badge-label">${bookmark.title.slice(0, 2).toUpperCase()}</span>`));
    assert.doesNotMatch(html, /<img\b/i);
  }
});

test("cards render legacy embedded icons and legacy /api/icons/{id} alongside fallback initials", () => {
  const png = readFileSync(new URL("../web/favicon-16.png", import.meta.url));
  const icon = `data:image/png;base64,${png.toString("base64")}`;
  const dataHtml = context.bookmarkCard({ id: "test", title: "Panel", url: "https://alpha.example.test/", icon });
  assert.ok(dataHtml.includes(`src="${icon}"`));
  assert.ok(dataHtml.includes('class="site-badge-label">PA</span>'));
  assert.doesNotMatch(dataHtml, /\/favicon\.ico/);

  const legacyLocalHtml = context.bookmarkCard({
    id: "legacy-1",
    title: "Legacy",
    url: "https://legacy.example.test/",
    icon: "/api/icons/legacy-1",
  });
  assert.ok(legacyLocalHtml.includes('src="/api/icons/legacy-1"'));
  assert.ok(legacyLocalHtml.includes('class="site-badge-label">LE</span>'));
});

test("cards build versioned local icon URLs while preserving original icon fields", () => {
  const cachedWithRemote = {
    id: "bm-1",
    title: "Docs",
    url: "https://docs.example.test/",
    icon: "https://cdn.example.test/docs.png",
    iconVersion: "v1_A-9",
  };
  const html1 = context.bookmarkCard(cachedWithRemote);
  assert.ok(html1.includes('src="/api/icons/bm-1?v=v1_A-9"'));
  assert.doesNotMatch(html1, /cdn\.example\.test/);
  assert.equal(cachedWithRemote.icon, "https://cdn.example.test/docs.png");
  assert.equal(context.hasEmbeddedBookmarkIcon(cachedWithRemote), false);

  const cachedEmptyOrigin = {
    id: "bm-2",
    title: "Home",
    url: "https://home.example.test/",
    icon: "",
    iconVersion: "cache42",
  };
  const html2 = context.bookmarkCard(cachedEmptyOrigin);
  assert.ok(html2.includes('src="/api/icons/bm-2?v=cache42"'));
  assert.equal(context.hasEmbeddedBookmarkIcon(cachedEmptyOrigin), false);

  const embeddedVersioned = {
    id: "bm-3",
    title: "Admin",
    url: "https://admin.example.test/",
    icon: "/api/icons/bm-3",
    iconVersion: "emb_7",
  };
  const html3 = context.bookmarkCard(embeddedVersioned);
  assert.ok(html3.includes('src="/api/icons/bm-3?v=emb_7"'));
  assert.equal(context.hasEmbeddedBookmarkIcon(embeddedVersioned), true);
});

test("cards reject unsafe iconVersion, unsafe IDs, cross-bookmark paths, and disallowed schemes", () => {
  const rejected = [
    { id: "bm-1", title: "BadVer1", url: "https://a.example.test/", iconVersion: "v1&evil=1" },
    { id: "bm-1", title: "BadVer2", url: "https://a.example.test/", iconVersion: "../secret" },
    { id: "bm-1", title: "BadVer3", url: "https://a.example.test/", iconVersion: "https://evil.test/x" },
    { id: "bm-1", title: "BadVer4", url: "https://a.example.test/", iconVersion: "v1 v2" },
    { id: "bm-1", title: "BadVer5", url: "https://a.example.test/", iconVersion: "" },
    { id: "../admin", title: "BadId1", url: "https://a.example.test/", iconVersion: "v1" },
    { id: "a/b", title: "BadId2", url: "https://a.example.test/", iconVersion: "v1" },
    { id: "bm-1", title: "OtherId", url: "https://a.example.test/", icon: "/api/icons/bm-2" },
    { id: "bm-1", title: "ProtoRel", url: "https://a.example.test/", icon: "//evil.test/icon.png" },
    { id: "bm-1", title: "SvgData", url: "https://a.example.test/", icon: "data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=" },
    { id: "bm-1", title: "JsUrl", url: "https://a.example.test/", icon: "javascript:alert(1)" },
  ];
  for (const bookmark of rejected) {
    const html = context.bookmarkCard(bookmark);
    assert.doesNotMatch(html, /<img\b/i, `expected no <img> for ${bookmark.title}`);
  }
});

test("patchChildren preserves has-favicon for unchanged loaded src and resets it on replacement or failure", () => {
  const makeBadgeTree = (src, loaded = true, withClass = false) => {
    const img = src ? makeElement("img", { class: "site-favicon", src }) : null;
    if (img) {
      img.complete = true;
      img.naturalWidth = loaded ? 16 : 0;
    }
    const label = makeElement("span", { class: "site-badge-label" });
    const badge = makeElement("span", { class: withClass ? "site-badge has-favicon" : "site-badge" }, img ? [label, img] : [label]);
    return makeElement("article", { "data-bookmark": "b1" }, [badge]);
  };

  // Same src + loaded preserves has-favicon.
  const root1 = makeElement("div", {}, [makeBadgeTree("/api/icons/b1?v=v1", true, true)]);
  const desired1 = makeElement("div", {}, [makeBadgeTree("/api/icons/b1?v=v1", false, false)]);
  context.patchChildren(root1, desired1);
  assert.equal(root1.children[0].children[0].classList.contains("has-favicon"), true);

  // Version changed resets has-favicon and updates src so initials show until new image loads.
  const desired2 = makeElement("div", {}, [makeBadgeTree("/api/icons/b1?v=v2", false, false)]);
  context.patchChildren(root1, desired2);
  const badgeAfterReplace = root1.children[0].children[0];
  assert.equal(badgeAfterReplace.classList.contains("has-favicon"), false);
  assert.equal(badgeAfterReplace.querySelector("img").getAttribute("src"), "/api/icons/b1?v=v2");

  // Failed image (naturalWidth === 0) does not preserve has-favicon.
  const rootFailed = makeElement("div", {}, [makeBadgeTree("/api/icons/b1?v=v2", false, true)]);
  const desiredSame = makeElement("div", {}, [makeBadgeTree("/api/icons/b1?v=v2", false, false)]);
  context.patchChildren(rootFailed, desiredSame);
  assert.equal(rootFailed.children[0].children[0].classList.contains("has-favicon"), false);

  // Cleared icon removes img and resets has-favicon.
  const rootCleared = makeElement("div", {}, [makeBadgeTree("/api/icons/b1?v=v2", true, true)]);
  const desiredNone = makeElement("div", {}, [makeBadgeTree("", false, false)]);
  context.patchChildren(rootCleared, desiredNone);
  assert.equal(rootCleared.children[0].children[0].classList.contains("has-favicon"), false);
  assert.equal(rootCleared.children[0].children[0].querySelector("img"), null);

  // Neither old nor next having an img must not preserve a stale has-favicon class.
  const rootNoImg = makeElement("div", {}, [makeBadgeTree("", false, true)]);
  const desiredNoImg = makeElement("div", {}, [makeBadgeTree("", false, false)]);
  context.patchChildren(rootNoImg, desiredNoImg);
  assert.equal(rootNoImg.children[0].children[0].classList.contains("has-favicon"), false);
});
