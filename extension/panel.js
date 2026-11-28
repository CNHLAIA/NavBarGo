"use strict";

const status = document.querySelector("#status");
const settingsForm = document.querySelector("#settings");
const authorizationStatus = document.querySelector("#authorization-status");
const siteLink = document.querySelector("#open-site");
const pagePairing = settingsForm.elements.pagePairing;
document.querySelector("#page-pairing-option").hidden = Boolean(packagedPairingOrigin);
document.querySelector("#page-pairing-hint").hidden = Boolean(packagedPairingOrigin);

function report(message, error = false) {
  status.hidden = false;
  status.textContent = message;
  status.toggleAttribute("data-error", error);
}

function showSite(config) {
  siteLink.hidden = !config;
  if (config) siteLink.href = config.origin;
}

async function withButton(form, work) {
  const button = form.querySelector("button");
  if (button.disabled) return;
  button.disabled = true;
  try {
    await work();
  } catch (error) {
    report(error.message, true);
  } finally {
    button.disabled = false;
  }
}

async function configure() {
  let current;
  const messages = {
    unconfigured: "未授权",
    checking: "正在检查授权…",
    authorized: "已授权，可以从右键菜单收藏",
    expired: "授权已失效，请重新授权",
    unverified: "暂时无法验证授权，请检查实例是否可访问",
  };
  function displayState(state) {
    authorizationStatus.dataset.state = state;
    authorizationStatus.textContent = messages[state];
  }
  async function displayConfiguration(config, verified = false) {
    current = config;
    settingsForm.elements.origin.value = config?.origin || "";
    pagePairing.checked = Boolean(config?.pagePairing);
    settingsForm.elements.token.placeholder = config?.token ? "同一实例可留空" : "";
    showSite(config);
    displayState(config?.token ? "checking" : "unconfigured");
    const state = verified ? "authorized" : await authorizationState(config);
    if (current === config) displayState(state);
  }

  const [initial, { lastCapture }] = await Promise.all([settings(), chrome.storage.session.get("lastCapture")]);
  settingsForm.hidden = false;
  void displayConfiguration(initial);
  if (lastCapture) report(lastCapture.message, lastCapture.error);
  chrome.storage.onChanged.addListener((changes, area) => {
    if (area === "local" && changes.configuration) {
      void displayConfiguration(changes.configuration.newValue);
    }
    if (area === "session" && changes.lastCapture?.newValue) {
      const { message, error } = changes.lastCapture.newValue;
      report(message, error);
    }
  });
  settingsForm.addEventListener("submit", (event) => {
    event.preventDefault();
    void withButton(settingsForm, async () => {
      const origin = instanceOrigin(settingsForm.elements.origin.value);
      const enablePagePairing = !packagedPairingOrigin && pagePairing.checked;
      if (enablePagePairing && !origin.startsWith("https://")) {
        throw new Error("一键授权需要 HTTPS 实例");
      }
      const token = settingsForm.elements.token.value.trim() || (current?.origin === origin ? current.token : "");
      const required = permissionFor(origin);
      if (!await chrome.permissions.request({ origins: [required] })) {
        throw new Error("需要允许访问所配置的实例");
      }
      try {
        if (token) await fetchFolders({ origin, token });
      } catch (error) {
        if (!current || permissionFor(current.origin) !== required) await releaseSitePermission(required);
        throw error;
      }
      const previous = current;
      const config = enablePagePairing ? { origin, token, pagePairing: true } : { origin, token };
      await chrome.storage.local.set({ configuration: config });
      if (previous && permissionFor(previous.origin) !== required) {
        await releaseSitePermission(permissionFor(previous.origin));
      }
      settingsForm.elements.token.value = "";
      if (enablePagePairing || previous?.pagePairing) {
        const reply = await chrome.runtime.sendMessage({ type: "navbargo-refresh-pairing" });
        if (!reply?.ok) throw new Error(reply?.error || "无法更新网页一键授权设置，请重试");
      }
      await displayConfiguration(config, Boolean(token));
      report("设置已保存");
    });
  });
}

configure().catch((error) => report(error.message, true));
