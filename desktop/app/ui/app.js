import { createSettings } from "./settings.js";
import { createDialogs } from "./dialogs.js";
import { bindDeviceEvents } from "./devices.js";
import { bindPairing } from "./pairing.js";
import { createViews } from "./views.js";

(() => {
  "use strict";

  const i18n = window.EasyTailcatI18n;

  let appState = null;
  let pollTimer = null;
  let toastTimer = null;
  let busy = false;
  let currentLang = i18n.resolveLang("");
  let langSaving = false;
  let isAppLocked = document.documentElement.dataset.appLocked === "true";
  let lockPinBuf = "";
  let lockSubmitting = false;
  let lockRetryTimer = null;
  let lockRetryUntil = 0;
  let lockDeviceName = "";
  const peerPingResults = new Map();
  const pingingPeers = new Set();
  const openCustomFwdPeers = new Set();

  const $ = (id) => document.getElementById(id);
  const tr = (key, vars) => i18n.t(currentLang, key, vars);

  function applyI18n() {
    document.documentElement.lang = i18n.htmlLang(currentLang);

    for (const el of document.querySelectorAll("[data-i18n]")) {
      el.textContent = tr(el.dataset.i18n);
    }
    for (const el of document.querySelectorAll("[data-i18n-placeholder]")) {
      el.placeholder = tr(el.dataset.i18nPlaceholder);
    }
    for (const el of document.querySelectorAll("[data-i18n-title]")) {
      el.title = tr(el.dataset.i18nTitle);
    }
    for (const el of document.querySelectorAll("[data-i18n-aria]")) {
      el.setAttribute("aria-label", tr(el.dataset.i18nAria));
    }

    const langPicker = $("set-lang-picker");
    const langOpts = document.querySelectorAll("#set-lang-picker .lang-opt");
    langOpts.forEach((btn, idx) => {
      const active = btn.dataset.lang === currentLang;
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-pressed", String(active));
      if (active && langPicker) {
        langPicker.dataset.activeIdx = String(idx);
      }
    });

    const addForm = $("form-add-svc");
    const addBtn = $("btn-toggle-add-svc");
    if (addForm && addBtn) {
      addBtn.textContent = addForm.classList.contains("hidden") ? tr("btn_add") : tr("btn_collapse");
    }

    const autoSub = $("set-autostart-sub");
    if (autoSub) {
      autoSub.textContent = tr(isAndroidMode() ? "autostart_sub_android" : "autostart_sub");
    }
    if (appState) {
      renderDashboard(activeMode() === "server");
      renderAndroidBackgroundSettings();
      renderAppLockSettings();
    }
  }

  function syncLangFromState() {
    if (langSaving) return;
    const resolved = i18n.resolveLang(appState?.settings?.language || "");
    if (resolved !== currentLang) {
      currentLang = resolved;
      applyI18n();
    }
  }

  async function switchLanguage(nextLang) {
    const norm = i18n.normalize(nextLang);
    if (!norm || norm === currentLang) return;

    currentLang = norm;
    if (appState && appState.settings) {
      appState.settings.language = norm;
    }
    applyI18n();
    render();
    showToast(tr("toast_lang_changed"));

    langSaving = true;
    try {
      await api("POST", "/api/settings", { language: norm });
    } catch (err) {
      showToast(err.message, true);
    } finally {
      langSaving = false;
    }
  }

  function showToast(msg, isError = false) {
    const el = $("toast");
    el.textContent = msg;
    el.className = "toast show" + (isError ? " error" : "");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      el.classList.remove("show");
    }, 2600);
  }

  async function api(method, path, body) {
    const opts = {
      method,
      credentials: "same-origin",
      headers: {},
    };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    const resp = await fetch(path, opts);
    const text = await resp.text();
    let data = {};
    try {
      data = text ? JSON.parse(text) : {};
    } catch {
      if (!resp.ok) {
        const err = new Error(`HTTP ${resp.status}`);
        err.status = resp.status;
        throw err;
      }
    }
    if (!resp.ok) {
      if (resp.status === 423 || data.locked === true) {
        enterLockScreen({ retryAfter: data.retry_after_sec || 0 });
      }
      const err = new Error(data.error || `HTTP ${resp.status}`);
      err.status = resp.status;
      err.code = data.code || "";
      err.retryAfter = data.retry_after_sec || 0;
      throw err;
    }
    if (data.state) {
      appState = data.state;
      render();
    }
    return data;
  }

  function androidBridge() {
    return window.EasyTailcatAndroid || null;
  }

  function isAndroidMode() {
    return Boolean(appState?.android_mode || androidBridge());
  }

  function syncAndroidAppLockSecureFlag(enabled) {
    try {
      const bridge = androidBridge();
      if (bridge && typeof bridge.setAppLockEnabled === "function") {
        bridge.setAppLockEnabled(Boolean(enabled));
      }
    } catch (_) {}
  }

  async function copyText(text, label) {
    const prefix = label || tr("copied_prefix");
    const msg = tr("copied_fmt", { label: prefix, value: text });
    const bridge = androidBridge();
    if (bridge && typeof bridge.copyText === "function") {
      try {
        bridge.copyText(String(text));
        showToast(msg);
        return;
      } catch {
        // Fall back to web clipboard API
      }
    }
    try {
      await navigator.clipboard.writeText(text);
      showToast(msg);
    } catch {
      const ta = document.createElement("textarea");
      ta.value = text;
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
      showToast(msg);
    }
  }

  function esc(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  const lastRenderedHTML = new WeakMap();
  function setHTMLIfChanged(el, html) {
    if (!el || lastRenderedHTML.get(el) === html) return;
    lastRenderedHTML.set(el, html);
    el.innerHTML = html;
  }

  function activeMode() {
    return appState?.settings?.mode === "client" ? "client" : "server";
  }

  // ── Render Orchestrator ──────────────────────────────────────

  function render() {
    if (!appState) return;
    syncLangFromState();
    const mode = activeMode();

    // Header
    $("header-device").textContent = appState.identity?.device_name || tr("unnamed_device");

    // Top Mode Dashboard (always shows active exclusive mode & live stats)
    const isServer = mode === "server";
    renderDashboard(isServer);

    // Rocker
    const rocker = $("mode-rocker");
    if (rocker) {
      rocker.dataset.mode = isServer ? "server" : "client";
    }
    $("mode-btn-server").classList.toggle("active", isServer);
    $("mode-btn-server").setAttribute("aria-selected", String(isServer));
    $("mode-btn-client").classList.toggle("active", !isServer);
    $("mode-btn-client").setAttribute("aria-selected", String(!isServer));

    // Strict XOR Views
    $("view-server").classList.toggle("hidden", !isServer);
    $("view-client").classList.toggle("hidden", isServer);

    if (isServer) {
      renderServerView();
    } else {
      renderClientView();
    }

    renderHostPairingModal();
    renderServerServices();
    renderSettingsLogs();

    const swAllPorts = $("sw-all-ports");
    if (swAllPorts && !swAllPorts.disabled) {
      swAllPorts.checked = !Boolean(appState.settings?.restrict_ports);
    }
    const swForceDerp = $("set-force-derp");
    if (swForceDerp && !swForceDerp.disabled) {
      swForceDerp.checked = Boolean(appState.settings?.force_derp);
    }

    const autoPanel = $("set-autostart-panel");
    const swAuto = $("set-autostart");
    if (autoPanel && swAuto) {
      autoPanel.classList.toggle("hidden", !appState.autostart_supported);
      if (!swAuto.disabled) {
        swAuto.checked = Boolean(appState.autostart_enabled);
      }
    }
    renderAndroidBackgroundSettings();
    renderAppLockSettings();
  }

  const { renderDashboard, renderAndroidBackgroundSettings, renderServerView, renderServerServices, renderClientView, renderHostPairingModal, renderSettingsLogs } = createViews({ getState: () => appState, $, tr, setHTMLIfChanged, isAndroidMode, androidBridge, esc, peerPingResults, pingingPeers, openCustomFwdPeers });
  // ── App Passcode Lock Screen & Settings PIN Editor ───────────

  function isLockCoolingDown() {
    return lockRetryUntil > Date.now();
  }

  function setLockHint(msg, isError = false) {
    const el = $("lock-hint");
    if (!el) return;
    el.textContent = msg;
    el.classList.toggle("is-error", Boolean(isError));
  }

  function updateLockDeviceBadge(name) {
    const clean = String(name || "").trim();
    if (clean) lockDeviceName = clean;
    const badge = $("lock-device");
    if (!badge) return;
    if (lockDeviceName) {
      badge.textContent = lockDeviceName;
      badge.classList.remove("hidden");
    } else {
      badge.classList.add("hidden");
    }
  }

  function clearLockCooldown() {
    clearInterval(lockRetryTimer);
    lockRetryTimer = null;
    lockRetryUntil = 0;
  }

  function startLockCooldown(sec) {
    clearLockCooldown();
    const s = Math.max(1, Math.ceil(Number(sec) || 0));
    lockRetryUntil = Date.now() + s * 1000;
    const tick = () => {
      const rem = Math.ceil((lockRetryUntil - Date.now()) / 1000);
      if (rem <= 0) {
        clearLockCooldown();
        setLockHint(tr("lock_hint"), false);
        renderLockDots();
        return;
      }
      setLockHint(tr("lock_err_rate_limited", { sec: rem }), true);
      renderLockDots();
    };
    tick();
    lockRetryTimer = setInterval(tick, 250);
  }

  function renderLockDots() {
    const dotsEl = $("lock-dots");
    if (dotsEl) {
      const total = Math.max(4, Math.min(12, lockPinBuf.length));
      let html = "";
      for (let i = 0; i < total; i++) {
        html += `<span class="pin-dot${i < lockPinBuf.length ? " filled" : ""}"></span>`;
      }
      dotsEl.innerHTML = html;
    }
    const backBtn = $("lock-key-back");
    const submitBtn = $("lock-key-submit");
    const cooling = isLockCoolingDown();
    if (backBtn) backBtn.disabled = lockSubmitting || lockPinBuf.length === 0;
    if (submitBtn) submitBtn.disabled = lockSubmitting || cooling || lockPinBuf.length < 4;
  }

  function shakeLockDots() {
    const dotsEl = $("lock-dots");
    if (!dotsEl) return;
    dotsEl.classList.remove("shake", "is-error");
    void dotsEl.offsetWidth;
    dotsEl.classList.add("shake", "is-error");
    setTimeout(() => {
      dotsEl.classList.remove("shake", "is-error");
    }, 420);
  }

  function enterLockScreen(meta = {}) {
    const devName = meta.deviceName || appState?.identity?.device_name || lockDeviceName;
    isAppLocked = true;
    document.documentElement.dataset.appLocked = "true";
    lockPinBuf = "";
    lockSubmitting = false;
    closeAppLockEditor();
    closeActionConfirm(false);
    appState = null;
    closeRCConfirm();
    for (const id of ["modal-host-pair", "modal-join-pair", "modal-settings", "modal-confirm-remote-control", "modal-confirm-action"]) {
      const el = $(id);
      if (el) el.classList.add("hidden");
    }
    updateLockDeviceBadge(devName);
    if (meta.retryAfter && meta.retryAfter > 0) {
      startLockCooldown(meta.retryAfter);
    } else if (!isLockCoolingDown()) {
      setLockHint(tr("lock_hint"), false);
    }
    renderLockDots();
  }

  function exitLockScreen(nextState) {
    clearLockCooldown();
    lockPinBuf = "";
    lockSubmitting = false;
    isAppLocked = false;
    document.documentElement.removeAttribute("data-app-locked");
    renderLockDots();
    if (nextState) {
      appState = nextState;
      render();
    }
  }

  function flashPinKey(el) {
    if (!el || el.disabled) return;
    el.classList.add("is-pressed");
    setTimeout(() => el.classList.remove("is-pressed"), 110);
  }

  function appendLockDigit(d) {
    if (!isAppLocked || lockSubmitting || isLockCoolingDown()) return;
    if (!/^[0-9]$/.test(d) || lockPinBuf.length >= 12) return;
    lockPinBuf += d;
    if (!isLockCoolingDown()) {
      setLockHint(tr("lock_hint"), false);
    }
    renderLockDots();
  }

  function deleteLockDigit() {
    if (!isAppLocked || lockSubmitting || lockPinBuf.length === 0) return;
    lockPinBuf = lockPinBuf.slice(0, -1);
    renderLockDots();
  }

  async function submitLockUnlock() {
    if (!isAppLocked || lockSubmitting || isLockCoolingDown() || lockPinBuf.length < 4) return;
    const candidate = lockPinBuf;
    lockSubmitting = true;
    setLockHint(tr("lock_checking"), false);
    renderLockDots();
    try {
      const res = await api("POST", "/api/lock/unlock", { pin: candidate });
      exitLockScreen(res.state || null);
      if (!res.state) {
        await refreshState();
      }
    } catch (err) {
      lockPinBuf = "";
      shakeLockDots();
      if (err.code === "rate_limited" && err.retryAfter > 0) {
        startLockCooldown(err.retryAfter);
      } else {
        setLockHint(tr("lock_err_wrong"), true);
      }
    } finally {
      lockSubmitting = false;
      renderLockDots();
    }
  }

  function lockNow(notifyServer = true) {
    const devName = appState?.identity?.device_name || lockDeviceName;
    enterLockScreen({ deviceName: devName });
    if (notifyServer) {
      fetch("/api/lock", { method: "POST", credentials: "same-origin" }).catch(() => {});
    }
  }

  const { bindSettings, closeAppLockEditor, commitSettingsFocus, renderAppLockSettings } = createSettings({
    getState: () => appState, isLocked: () => isAppLocked, syncAndroidAppLockSecureFlag, $, tr, api, showToast, isAndroidMode, androidBridge, applyI18n, render,
    renderServerServices, renderAndroidBackgroundSettings, renderSettingsLogs, peerPingResults, lockNow,
  });
  const { bindDialogs, closeActionConfirm, openActionConfirm, closeRCConfirm, openRCConfirm } =
    createDialogs({ $, tr, showToast, render });

  // ── Event Binding ────────────────────────────────────────────

  function bindEvents() {
    // Settings Modal 3-Way Language Segmented Picker
    $("set-lang-picker").addEventListener("click", (e) => {
      const opt = e.target.closest(".lang-opt");
      if (!opt) return;
      switchLanguage(opt.dataset.lang);
    });

    // Mode Rocker (Server XOR Client)
    for (const btn of [$("mode-btn-server"), $("mode-btn-client")]) {
      btn.addEventListener("click", async () => {
        const nextMode = btn.dataset.mode;
        if (busy || nextMode === activeMode()) return;
        busy = true;
        // Update segmented pill and view immediately so the tap feels instant/native;
        // revert cleanly via render() if the backend request fails.
        const nextIsServer = nextMode === "server";
        const rocker = $("mode-rocker");
        if (rocker) rocker.dataset.mode = nextMode;
        $("mode-btn-server").classList.toggle("active", nextIsServer);
        $("mode-btn-server").setAttribute("aria-selected", String(nextIsServer));
        $("mode-btn-client").classList.toggle("active", !nextIsServer);
        $("mode-btn-client").setAttribute("aria-selected", String(!nextIsServer));
        $("view-server").classList.toggle("hidden", !nextIsServer);
        $("view-client").classList.toggle("hidden", nextIsServer);
        renderDashboard(nextIsServer);
        try {
          if (nextMode === "server") {
            const bridge = androidBridge();
            if (bridge && typeof bridge.stopExitVpn === "function") {
              bridge.stopExitVpn();
            }
          }
          await api("POST", "/api/mode", { mode: nextMode });
          showToast(tr(nextMode === "server" ? "toast_mode_server" : "toast_mode_client"));
        } catch (err) {
          showToast(err.message, true);
          render();
        } finally {
          busy = false;
        }
      });
    }

    // Server Open All Local Ports Switch (default ON -> restrict_ports=false)
    $("sw-all-ports").addEventListener("change", async (e) => {
      const input = e.target;
      const wantAll = input.checked;
      input.disabled = true;
      try {
        await api("POST", "/api/settings", { restrict_ports: !wantAll });
        showToast(tr(wantAll ? "toast_all_ports_on" : "toast_all_ports_off"));
      } catch (err) {
        input.checked = !wantAll;
        showToast(err.message, true);
      } finally {
        input.disabled = false;
        render();
      }
    });

    // Server Exit Node Switch
    $("sw-exit-node").addEventListener("change", async (e) => {
      const input = e.target;
      const wantOn = input.checked;
      input.disabled = true;
      try {
        await api("POST", "/api/settings", { enable_exit_node: wantOn });
        showToast(tr(wantOn ? "toast_exit_on" : "toast_exit_off"));
      } catch (err) {
        input.checked = !wantOn;
        showToast(err.message, true);
      } finally {
        input.disabled = false;
        render();
      }
    });

    bindDialogs();
    // Server Opt-In Remote Control Switch (OFF->ON requires explicit warning confirmation)
    $("sw-remote-control").addEventListener("change", async (e) => {
      const input = e.target;
      const wantOn = input.checked;
      if (wantOn) {
        // Snap back OFF until user explicitly confirms the warning modal.
        input.checked = false;
        openRCConfirm({
          title: tr("rc_confirm_master_title"),
          lead: tr("rc_confirm_master_lead"),
          note: tr("rc_confirm_master_note"),
          confirmLabel: tr("rc_confirm_master_btn"),
          onConfirm: async () => {
            await api("POST", "/api/settings", { allow_remote_control: true });
            showToast(tr("toast_rc_on"));
          },
        });
        return;
      }

      input.disabled = true;
      try {
        await api("POST", "/api/settings", { allow_remote_control: false });
        showToast(tr("toast_rc_off"));
      } catch (err) {
        input.checked = true;
        showToast(err.message, true);
      } finally {
        input.disabled = false;
        render();
      }
    });

    bindSettings();

    bindPairing({ getState: () => appState, $, renderHostPairingModal, tr, esc, api, showToast, render, copyText });
    // App Passcode Lock Screen Keypad
    const keypad = $("lock-keypad");
    if (keypad) {
      keypad.addEventListener("click", (e) => {
        const key = e.target.closest(".pin-key");
        if (!key || key.disabled) return;
        const digit = key.dataset.digit;
        if (digit !== undefined) {
          appendLockDigit(digit);
          return;
        }
        const action = key.dataset.action;
        if (action === "back") {
          deleteLockDigit();
        } else if (action === "submit") {
          submitLockUnlock();
        }
      });
    }

    $("btn-quit-app").addEventListener("click", async () => {
      const ok = await openActionConfirm({
        title: tr("confirm_quit_title"),
        message: tr("confirm_quit"),
        confirmLabel: tr("confirm_quit_btn"),
        danger: true,
      });
      if (!ok) return;
      const bridge = androidBridge();
      if (bridge && typeof bridge.quitApp === "function") {
        showToast(tr("toast_quitting"));
        bridge.quitApp();
        return;
      }
      try {
        await api("POST", "/api/app/quit");
        showToast(tr("toast_quitting"));
      } catch (err) {
        showToast(err.message, true);
      }
    });

    // Backdrop click & keyboard shortcuts (PIN keypad when locked, Esc to close topmost modal)
    for (const id of ["modal-confirm-action", "modal-confirm-remote-control", "modal-host-pair", "modal-join-pair", "modal-settings"]) {
      $(id).addEventListener("click", (e) => {
        if (e.target.id === id) {
          if (id === "modal-confirm-action") {
            closeActionConfirm(false);
            return;
          }
          if (id === "modal-confirm-remote-control") {
            closeRCConfirm();
            return;
          }
          if (id === "modal-settings") { commitSettingsFocus(); closeAppLockEditor(); }
          $(id).classList.add("hidden");
          if (id === "modal-host-pair") render();
        }
      });
    }
    window.addEventListener("keydown", (e) => {
      if (isAppLocked) {
        if (e.ctrlKey || e.metaKey || e.altKey) return;
        if (/^[0-9]$/.test(e.key)) {
          e.preventDefault();
          const keyEl = document.querySelector(`#lock-keypad .pin-key[data-digit="${e.key}"]`);
          flashPinKey(keyEl);
          appendLockDigit(e.key);
        } else if (e.key === "Backspace") {
          e.preventDefault();
          flashPinKey($("lock-key-back"));
          deleteLockDigit();
        } else if (e.key === "Escape") {
          e.preventDefault();
          lockPinBuf = "";
          renderLockDots();
        } else if (e.key === "Enter") {
          e.preventDefault();
          flashPinKey($("lock-key-submit"));
          submitLockUnlock();
        }
        return;
      }
      if (e.key !== "Escape") return;
      for (const id of ["modal-confirm-action", "modal-confirm-remote-control", "modal-host-pair", "modal-join-pair", "modal-settings"]) {
        if (!$(id).classList.contains("hidden")) {
          if (id === "modal-confirm-action") {
            closeActionConfirm(false);
            break;
          }
          if (id === "modal-confirm-remote-control") {
            closeRCConfirm();
            break;
          }
          if (id === "modal-settings") { commitSettingsFocus(); closeAppLockEditor(); }
          $(id).classList.add("hidden");
          if (id === "modal-host-pair") render();
          break;
        }
      }
    });

    bindDeviceEvents({ getState: () => appState, copyText, tr, api, showToast, openRCConfirm, openActionConfirm, peerPingResults, pingingPeers, render, openCustomFwdPeers, androidBridge, isAndroidMode, refreshState });
  }

  // ── Init & Background Polling ────────────────────────────────

  async function syncLockStatus() {
    try {
      const st = await api("GET", "/api/lock/status");
      if (typeof st.enabled === "boolean") {
        syncAndroidAppLockSecureFlag(st.enabled || Boolean(st.locked));
      }
      if (st.language) {
        const resolved = i18n.resolveLang(st.language);
        if (resolved !== currentLang) {
          currentLang = resolved;
          applyI18n();
        }
      }
      if (st.device_name) {
        updateLockDeviceBadge(st.device_name);
      }
      if (st.locked) {
        enterLockScreen({
          deviceName: st.device_name || "",
          retryAfter: st.retry_after_sec || 0,
        });
        return true;
      }
      if (isAppLocked) {
        exitLockScreen(null);
      }
      return false;
    } catch {
      return isAppLocked;
    }
  }

  async function refreshState() {
    if (isAppLocked) {
      await syncLockStatus();
      return;
    }
    try {
      const data = await api("GET", "/api/state");
      appState = data;
      render();
    } catch {
      // Quietly retry on next tick while desktop service is alive
    }
  }

  function startPolling() {
    clearInterval(pollTimer);
    pollTimer = setInterval(() => {
      if (document.hidden || isAppLocked) return;
      refreshState();
    }, 2500);
  }

  window.__easyTailcatRefresh = refreshState;
  window.__easyTailcatLock = () => {
    if (isAppLocked) return;
    if (appState?.app_lock_enabled) {
      lockNow(true);
    }
  };
  window.__easyTailcatToast = (msg, isError) => showToast(String(msg || ""), Boolean(isError));
  window.__easyTailcatHandleBack = () => {
    if (isAppLocked) return false;
    for (const id of ["modal-confirm-action", "modal-confirm-remote-control", "modal-host-pair", "modal-join-pair", "modal-settings"]) {
      const el = $(id);
      if (el && !el.classList.contains("hidden")) {
        if (id === "modal-confirm-action") {
          closeActionConfirm(false);
        } else if (id === "modal-confirm-remote-control") {
          closeRCConfirm();
        } else {
          if (id === "modal-settings") { commitSettingsFocus(); closeAppLockEditor(); }
          el.classList.add("hidden");
          if (id === "modal-host-pair") render();
        }
        return true;
      }
    }
    return false;
  };

  async function bootstrap() {
    applyI18n();
    renderLockDots();
    bindEvents();
    const locked = await syncLockStatus();
    if (!locked) {
      await refreshState();
    }
    startPolling();
  }

  bootstrap();
})();
