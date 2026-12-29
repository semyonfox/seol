"use strict";

(() => {
  const settings = document.getElementById("privacy-settings");
  const toggle = document.getElementById("anonymous-counts");
  const privacyStatus = document.getElementById("privacy-status");
  const endpoint = settings?.dataset.endpoint ?? "";
  let validEndpoint = false;
  try {
    const url = endpoint.startsWith("/") ? new URL(endpoint, location.origin) : new URL(endpoint);
    validEndpoint = endpoint !== "" && !/[\s\\?#]/u.test(endpoint) &&
      !endpoint.startsWith("//") && !url.username && !url.password &&
      (url.protocol === "https:" || (endpoint.startsWith("/") && url.origin === location.origin));
  } catch {
    // missing or invalid configuration keeps counts off
  }
  const configured = settings?.dataset.enabled === "true" && validEndpoint;
  const preferenceKey = "seol.telemetry.disabled";
  let optedOut = false;
  let total = 0;
  let times = [];
  let lastTime = 0;
  let lastError = -Infinity;
  let pending = null;

  function privacySignal() {
    try {
      return navigator.globalPrivacyControl === true ||
        [navigator.doNotTrack, navigator.msDoNotTrack, window.doNotTrack].some(
          (value) => value === "1" || value === "yes" || value === 1 || value === true,
        );
    } catch {
      return true;
    }
  }

  function storedPreferenceDisabled() {
    try {
      const preference = localStorage.getItem(preferenceKey);
      return preference !== null && preference !== "false";
    } catch {
      return true;
    }
  }

  function updatePrivacy() {
    const browserRequestsPrivacy = privacySignal();
    const off = !configured || optedOut || browserRequestsPrivacy || storedPreferenceDisabled();
    if (off) pending?.abort();
    if (!toggle || !privacyStatus) return;
    toggle.disabled = !configured || browserRequestsPrivacy;
    toggle.checked = !off;
    privacyStatus.textContent = toggle.checked ? "Anonymous counts are on." :
      browserRequestsPrivacy ? "Anonymous counts are off because your browser requests privacy." :
      "Anonymous counts are off.";
  }

  // only fixed categories leave this page; command text and errors stay local
  function emit(kind, name) {
    try {
      if (!configured || optedOut || privacySignal()) return;
      if (storedPreferenceDisabled()) {
        updatePrivacy();
        return;
      }
      if (pending || total >= 200) return;
      if (!((kind === "count" && ["screen_view", "action_completed"].includes(name)) ||
        (kind === "error" && name === "permission_failed"))) return;
      const now = Math.max(Date.now(), lastTime);
      lastTime = now;
      times = times.filter((time) => now - time < 60_000);
      if (times.length >= 20 || (kind === "error" && now - lastError < 60_000)) return;
      if (typeof fetch !== "function" || typeof AbortController !== "function") return;
      const controller = new AbortController();
      pending = controller;
      total += 1;
      times.push(now);
      if (kind === "error") lastError = now;
      const finish = () => {
        clearTimeout(timeout);
        if (pending === controller) pending = null;
      };
      const timeout = setTimeout(() => { controller.abort(); finish(); }, 2_000);
      try {
        Promise.resolve(fetch(endpoint, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ version: 1, app: "seol", kind, name, surface: "web", route: "home" }),
          credentials: "omit",
          referrerPolicy: "no-referrer",
          redirect: "error",
          cache: "no-store",
          signal: controller.signal,
        })).then(finish, finish);
      } catch {
        finish();
      }
    } catch {
      // optional statistics cannot interrupt copying or navigation
    }
  }

  if (toggle) {
    toggle.addEventListener("change", () => {
      optedOut = !toggle.checked;
      try {
        localStorage.setItem(preferenceKey, String(optedOut));
      } catch {
        optedOut = true;
      }
      updatePrivacy();
    });
  }
  if (configured) {
    window.addEventListener("storage", (event) => {
      if (event.key === preferenceKey || event.key === null) updatePrivacy();
    });
  }
  updatePrivacy();
  emit("count", "screen_view");

  for (const button of document.querySelectorAll("[data-copy]")) {
    const code = document.getElementById(button.dataset.copy);
    if (!code) continue;
    const countCopy = button.dataset.copy !== "demo-command";
    const status = document.createElement("p");
    status.className = "status";
    status.setAttribute("role", "status");
    status.setAttribute("aria-live", "polite");
    status.setAttribute("aria-atomic", "true");
    code.closest(".snippet").append(status);
    button.hidden = false;
    let attempts = 0;
    let reported = 0;
    button.addEventListener("click", async () => {
      const text = code.textContent;
      const attempt = ++attempts;
      try {
        await navigator.clipboard.writeText(text);
        if (attempt < reported || text !== code.textContent) return;
        reported = attempt;
        status.textContent = "Copied. Paste into your terminal or conversation.";
        if (countCopy) emit("count", "action_completed");
      } catch {
        if (attempt < reported || text !== code.textContent) return;
        reported = attempt;
        const selection = window.getSelection();
        if (selection) {
          const range = document.createRange();
          range.selectNodeContents(code);
          selection.removeAllRanges();
          selection.addRange(range);
          status.textContent = "Automatic copy is unavailable. Text selected. Use your browser's Copy command.";
        } else {
          status.textContent = "Automatic copy is unavailable. Select the text and use your browser's Copy command.";
        }
        if (countCopy) emit("error", "permission_failed");
      }
    });
  }

  const demo = document.getElementById("demo");
  if (demo) {
    const source = document.getElementById("source");
    const command = document.getElementById("demo-command");
    const expired = document.getElementById("expired");
    const tips = {
      "report.html": "Keep the HTML file self-contained.",
      "./report": "Put index.html at the root of the folder.",
      "notes.md": "Seol turns Markdown into HTML on your device.",
      "site.zip": "Put index.html at the root of the ZIP archive.",
    };

    function updateExample() {
      const expiry = demo.querySelector("input[name=expiry]:checked");
      const duration = expiry.parentElement.textContent;
      command.textContent = "seol publish --expires " + expiry.value + " " + source.value;
      document.getElementById("source-tip").textContent = tips[source.value];
      document.getElementById("headline-time").textContent = expiry.dataset.phrase;
      document.getElementById("postmark-time").textContent = duration.toUpperCase();
      document.getElementById("preview-time").textContent = duration;
      demo.querySelector(".status").textContent = "";
    }

    source.addEventListener("change", updateExample);
    for (const radio of demo.querySelectorAll("input[name=expiry]")) {
      radio.addEventListener("change", updateExample);
    }
    expired.addEventListener("change", () => {
      document.getElementById("active-view").hidden = expired.checked;
      document.getElementById("expired-view").hidden = !expired.checked;
    });
    updateExample();
    demo.hidden = false;
  }
})();
