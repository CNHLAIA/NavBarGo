"use strict";

window.addEventListener("message", async (event) => {
  const message = event.data;
  if (event.source !== window || event.origin !== location.origin ||
      message?.from !== "navbargo-web" || typeof message.id !== "string" ||
      !["detect", "status", "authorize", "sync-folders"].includes(message.action)) return;
  try {
    const reply = await chrome.runtime.sendMessage({
      type: "navbargo-pairing",
      action: message.action,
      origin: message.origin,
      token: message.token,
    });
    if (reply) window.postMessage({ from: "navbargo-extension", id: message.id, ...reply }, location.origin);
  } catch {
    // The extension may have been reloaded since this page opened.
  }
});
