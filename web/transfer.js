"use strict";

function readBookmarkHtml(source) {
  const template = document.createElement("template");
  template.innerHTML = source;
  const legacy = [...template.content.querySelectorAll("section.folder--root")];
  if (legacy.length === 1 && legacy[0].hasAttribute("data-navbargo-root")) {
    const { folders, bookmarks } = readDisplayFolder(legacy[0]);
    return { folders, bookmarks };
  }
  if (legacy.length) return { folders: legacy.map(readDisplayFolder), bookmarks: [] };

  const list = template.content.querySelector("dl");
  if (list && (/NETSCAPE-Bookmark-file-1/i.test(source) || list.querySelector("dt > h3, dt > a[href]"))) {
    return readBookmarkList(list);
  }
  throw new Error("请选择浏览器书签 HTML 或旧版导航栏导出的书签展示页。");
}

function readDisplayFolder(section) {
  const name = section.querySelector(":scope > .folder-title .folder-name")?.textContent.trim() || "未命名文件夹";
  return {
    name,
    emoji: section.querySelector(":scope > .folder-title .folder-mark")?.textContent.trim() || "",
    bookmarks: [...section.querySelectorAll(":scope > .card-grid > a.card[href]")].map((link) => ({
      url: link.getAttribute("href"),
      title: link.dataset.title || link.querySelector(".card-title")?.textContent.trim(),
      icon: link.querySelector("img.favicon, .favicon img")?.getAttribute("src") || "",
      note: link.dataset.note || "",
    })),
    folders: [...section.querySelectorAll(":scope > .sub-folders > section.folder")].map(readDisplayFolder),
  };
}

function readBookmarkList(list) {
  const contents = { folders: [], bookmarks: [] };
  let previousFolder;
  for (const item of list.children) {
    if (item.tagName === "DL" && previousFolder) {
      Object.assign(previousFolder, readBookmarkList(item));
      previousFolder = undefined;
      continue;
    }
    if (item.tagName !== "DT") continue;
    const heading = item.querySelector(":scope > h3");
    if (heading) {
      const sublist = item.querySelector(":scope > dl");
      previousFolder = {
        name: heading.textContent.trim() || "未命名文件夹",
        emoji: heading.dataset.emoji || "",
        ...(sublist ? readBookmarkList(sublist) : { folders: [], bookmarks: [] }),
      };
      contents.folders.push(previousFolder);
      continue;
    }
    const link = item.querySelector(":scope > a[href]");
    if (!link) continue;
    previousFolder = undefined;
    contents.bookmarks.push({
      url: link.getAttribute("href"),
      title: link.textContent.trim(),
      icon: link.getAttribute("icon") || link.getAttribute("icon_uri") || "",
      note: link.dataset.note || "",
    });
  }
  return contents;
}
