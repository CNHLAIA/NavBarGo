"use strict";

// Resolve the document at menu click time, before waiting for the bookmark API.
async function captureDocument(tabId, pageUrl) {
  if (tabId === undefined) return;
  try {
    const [page] = await chrome.scripting.executeScript({
      target: { tabId }, injectImmediately: true,
      func: () => ({ url: location.href, timeOrigin: performance.timeOrigin }),
    });
    if (page?.documentId && page.result?.url === pageUrl) {
      return { target: { tabId, documentIds: [page.documentId] }, timeOrigin: page.result.timeOrigin };
    }
  } catch {
    // A closed tab or a restricted page still gets the normal panel result.
  }
}

// Chrome serializes this function into the source document's isolated world.
function showCaptureFeedback({ message, error }, sourceTimeOrigin) {
  if (performance.timeOrigin !== sourceTimeOrigin) return;
  const previous = globalThis.navBarGoCaptureFeedback;
  if (previous) {
    clearTimeout(previous.timer);
    previous.host.remove();
  }

  const host = document.createElement("div");
  host.style.cssText = `
    all: initial !important; position: fixed !important; top: 16px !important;
    right: 16px !important; z-index: 2147483647 !important; pointer-events: none !important;
    max-width: calc(100vw - 32px) !important; direction: ltr !important;
  `;
  const root = host.attachShadow({ mode: "closed" });
  const notice = document.createElement("div");
  notice.setAttribute("role", "status");
  notice.style.cssText = `
    box-sizing: border-box; max-width: 360px; padding: 10px 14px; border-radius: 8px;
    background: ${error ? "#8b292c" : "#225536"}; color: white; overflow-wrap: anywhere;
    box-shadow: 0 2px 12px rgb(0 0 0 / 20%); font: 15px/1.5 system-ui, sans-serif;
  `;
  root.append(notice);
  document.documentElement.append(host);
  notice.textContent = "NavBarGo · " + message;
  const timer = setTimeout(() => {
    host.remove();
    delete globalThis.navBarGoCaptureFeedback;
  }, error ? 6000 : 3000);
  globalThis.navBarGoCaptureFeedback = { host, timer };
}
