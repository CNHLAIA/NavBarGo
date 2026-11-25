import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const context = vm.createContext({ URL, document: { getElementById: () => null } });
vm.runInContext(readFileSync(new URL("../web/library.js", import.meta.url), "utf8"), context);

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

test("cards render an embedded icon alongside the fallback initials", () => {
  const png = readFileSync(new URL("../web/favicon-16.png", import.meta.url));
  const icon = `data:image/png;base64,${png.toString("base64")}`;
  const html = context.bookmarkCard({ id: "test", title: "Panel", url: "https://alpha.example.test/", icon });
  assert.ok(html.includes(`src="${icon}"`));
  assert.ok(html.includes('class="site-badge-label">PA</span>'));
  assert.doesNotMatch(html, /\/favicon\.ico/);
});
