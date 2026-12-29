export function createSettings({
  getState, isLocked, syncAndroidAppLockSecureFlag, $, tr, api, showToast, isAndroidMode, androidBridge, applyI18n, render,
  renderServerServices, renderAndroidBackgroundSettings, renderSettingsLogs, peerPingResults, lockNow,
}) {
  let appLockEditorMode = "";

  function clearAppLockInputs() {
    for (const id of ["applock-cur-pin", "applock-new-pin", "applock-confirm-pin"]) {
      const el = $(id);
      if (el) el.value = "";
    }
    const errEl = $("applock-error");
    if (errEl) {
      errEl.textContent = "";
      errEl.classList.add("hidden");
    }
  }

  function showAppLockError(msg) {
    const errEl = $("applock-error");
    if (!errEl) return;
    errEl.textContent = msg;
    errEl.classList.remove("hidden");
  }

  function openAppLockEditor(mode) {
    appLockEditorMode = mode;
    clearAppLockInputs();
    renderAppLockSettings();
    const firstId = mode === "setup" ? "applock-new-pin" : "applock-cur-pin";
    const input = $(firstId);
    if (input) setTimeout(() => input.focus(), 40);
  }

  // Blur the focused settings field so its pending edit is applied before closing.
  function commitSettingsFocus() {
    const a = document.activeElement;
    if (a && a !== document.body && $("modal-settings").contains(a)) a.blur();
  }

  function closeAppLockEditor() {
    appLockEditorMode = "";
    clearAppLockInputs();
    renderAppLockSettings();
  }

  function renderAppLockSettings() {
    const panel = $("set-applock-panel");
    const state = getState();
    const enabled = Boolean(state?.app_lock_enabled);
    const locked = Boolean(isLocked());
    if (state != null) {
      syncAndroidAppLockSecureFlag(enabled || locked);
    } else if (locked) {
      syncAndroidAppLockSecureFlag(true);
    }
    if (!panel) return;
    const editing = Boolean(appLockEditorMode);

    const badge = $("applock-badge");
    const sub = $("applock-sub");
    const setupBtn = $("btn-applock-setup");
    const actionsBar = $("applock-actions");
    const editor = $("applock-editor");
    const curGroup = $("applock-cur-group");
    const newGroup = $("applock-new-group");
    const confirmGroup = $("applock-confirm-group");
    const submitBtn = $("btn-applock-submit");

    if (badge) badge.classList.toggle("hidden", !enabled);
    if (sub) sub.textContent = tr(enabled ? "applock_sub_on" : "applock_sub_off");
    if (setupBtn) setupBtn.classList.toggle("hidden", enabled || editing);
    if (actionsBar) actionsBar.classList.toggle("hidden", !enabled || editing);
    if (editor) editor.classList.toggle("hidden", !editing);

    if (editing) {
      const needCur = appLockEditorMode === "change" || appLockEditorMode === "disable";
      const needNew = appLockEditorMode === "setup" || appLockEditorMode === "change";
      if (curGroup) curGroup.classList.toggle("hidden", !needCur);
      if (newGroup) newGroup.classList.toggle("hidden", !needNew);
      if (confirmGroup) confirmGroup.classList.toggle("hidden", !needNew);
      if (submitBtn) {
        if (appLockEditorMode === "disable") {
          submitBtn.className = "btn-danger";
          submitBtn.style.height = "38px";
          submitBtn.style.fontSize = "13px";
          submitBtn.textContent = tr("applock_btn_confirm_disable");
        } else {
          submitBtn.className = "btn-primary";
          submitBtn.style.height = "38px";
          submitBtn.style.fontSize = "13px";
          submitBtn.textContent = tr(appLockEditorMode === "change" ? "applock_btn_update" : "applock_btn_save");
        }
      }
    }
  }

  async function submitAppLockEditor() {
    const mode = appLockEditorMode;
    if (!mode) return;
    const cur = ($("applock-cur-pin")?.value || "").replace(/\D/g, "");
    const next = ($("applock-new-pin")?.value || "").replace(/\D/g, "");
    const confirmVal = ($("applock-confirm-pin")?.value || "").replace(/\D/g, "");
    const errEl = $("applock-error");
    if (errEl) {
      errEl.textContent = "";
      errEl.classList.add("hidden");
    }

    if ((mode === "change" || mode === "disable") && !cur) {
      showAppLockError(tr("applock_err_cur_required"));
      $("applock-cur-pin")?.focus();
      return;
    }
    if (mode === "setup" || mode === "change") {
      if (!/^\d{4,12}$/.test(next)) {
        showAppLockError(tr("applock_err_invalid"));
        $("applock-new-pin")?.focus();
        return;
      }
      if (next !== confirmVal) {
        showAppLockError(tr("applock_err_mismatch"));
        $("applock-confirm-pin")?.focus();
        return;
      }
    }

    const submitBtn = $("btn-applock-submit");
    if (submitBtn) submitBtn.disabled = true;
    try {
      await api("POST", "/api/lock/pin", {
        current_pin: cur,
        new_pin: mode === "disable" ? "" : next,
      });
      closeAppLockEditor();
      if (mode === "disable") {
        showToast(tr("toast_applock_disabled"));
      } else if (mode === "change") {
        showToast(tr("toast_applock_updated"));
      } else {
        showToast(tr("toast_applock_enabled"));
      }
    } catch (err) {
      if (err.code === "wrong_pin") {
        showAppLockError(tr("applock_err_cur_wrong"));
        $("applock-cur-pin")?.focus();
      } else if (err.code === "current_pin_required") {
        showAppLockError(tr("applock_err_cur_required"));
        $("applock-cur-pin")?.focus();
      } else if (err.code === "invalid_pin") {
        showAppLockError(tr("applock_err_invalid"));
        $("applock-new-pin")?.focus();
      } else {
        showAppLockError(err.message);
      }
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  }

  function syncCustomDerpDependents() {
    const derpEl = $("set-custom-derp");
    const stunEl = $("set-custom-derp-stun");
    const insecEl = $("set-custom-derp-insecure");
    const hasCustomDerp = Boolean((derpEl?.value || "").trim());
    if (stunEl) stunEl.disabled = !hasCustomDerp;
    if (insecEl) {
      insecEl.disabled = !hasCustomDerp;
      if (hasCustomDerp) delete insecEl.dataset.unavailable;
      else insecEl.dataset.unavailable = "true";
    }
  }

  function openSettingsModal() {
    const state = getState();
    if (!state) return;
    const android = isAndroidMode();
    $("set-device-name").value = state.identity?.device_name || "";
    const autoPanel = $("set-autostart-panel");
    const swAuto = $("set-autostart");
    if (autoPanel && swAuto) {
      autoPanel.classList.toggle("hidden", !state.autostart_supported);
      if (!swAuto.disabled) {
        swAuto.checked = Boolean(state.autostart_enabled);
      }
    }
    const socksGroup = $("set-socks-group");
    const dnsPanel = $("set-remote-dns-panel");
    if (socksGroup) socksGroup.classList.toggle("hidden", android);
    if (dnsPanel) dnsPanel.classList.toggle("hidden", android);

    $("set-socks-addr").value = state.settings?.socks_listen_addr || "127.0.0.1:1080";
    $("set-remote-dns").checked = state.settings?.socks_remote_dns !== false;
    const swForceDerp = $("set-force-derp");
    if (swForceDerp && !swForceDerp.disabled) {
      swForceDerp.checked = Boolean(state.settings?.force_derp);
    }
    const swAllPorts = $("sw-all-ports");
    if (swAllPorts && !swAllPorts.disabled) {
      swAllPorts.checked = !Boolean(state.settings?.restrict_ports);
    }
    $("set-custom-derp").value = state.settings?.custom_derp || "";
    const stunVal = state.settings?.custom_derp_stun_port;
    $("set-custom-derp-stun").value = stunVal ? String(stunVal) : "";
    $("set-custom-derp-insecure").checked = Boolean(state.settings?.custom_derp_insecure);
    syncCustomDerpDependents();
    $("set-rendezvous").value = state.settings?.rendezvous_url || "";
    $("set-derp").value = state.settings?.derp_map_url || "";
    $("set-node-pub").textContent = state.identity?.node_public || "—";
    $("set-cfg-path").textContent = state.config_path || "—";
    closeAppLockEditor();
    applyI18n();
    renderServerServices();
    renderAndroidBackgroundSettings();
    renderAppLockSettings();
    renderSettingsLogs();
    $("modal-settings").classList.remove("hidden");
  }

  function bindSettings() {
    // Force DERP Switch (centralized inside Settings → Relay & AI)
    const swForceDerpSetting = $("set-force-derp");
    if (swForceDerpSetting) {
      swForceDerpSetting.addEventListener("change", async (e) => {
        const input = e.target;
        const wantOn = input.checked;
        input.disabled = true;
        try {
          await api("POST", "/api/settings", { force_derp: wantOn });
          peerPingResults.clear();
          showToast(tr(wantOn ? "toast_force_derp_on" : "toast_force_derp_off"));
        } catch (err) {
          input.checked = !wantOn;
          showToast(err.message, true);
        } finally {
          input.disabled = false;
          render();
        }
      });
    }

    // Autostart Switch (centralized inside Settings modal)
    const swAutoSettings = $("set-autostart");
    if (swAutoSettings) {
      swAutoSettings.addEventListener("change", async (e) => {
        const input = e.target;
        const wantOn = input.checked;
        input.disabled = true;
        try {
          await api("POST", "/api/autostart", { enabled: wantOn });
          showToast(tr(wantOn ? "toast_autostart_on" : "toast_autostart_off"));
        } catch (err) {
          input.checked = !wantOn;
          showToast(err.message, true);
        } finally {
          input.disabled = false;
          render();
        }
      });
    }

    // Android Keep-Awake (WakeLock) Switch
    const swWakeLock = $("set-wakelock");
    if (swWakeLock) {
      swWakeLock.addEventListener("change", async (e) => {
        const input = e.target;
        const wantOn = input.checked;
        input.disabled = true;
        try {
          await api("POST", "/api/settings", { keep_awake: wantOn });
          const bridge = androidBridge();
          if (bridge && typeof bridge.syncBackgroundSettings === "function") {
            bridge.syncBackgroundSettings();
          }
          showToast(tr(wantOn ? "toast_wakelock_on" : "toast_wakelock_off"));
        } catch (err) {
          input.checked = !wantOn;
          showToast(err.message, true);
        } finally {
          input.disabled = false;
          render();
        }
      });
    }

    // Android Unrestricted Background (Ignore Battery Optimizations) Button
    const btnBatteryOpt = $("btn-battery-opt");
    if (btnBatteryOpt) {
      btnBatteryOpt.addEventListener("click", () => {
        const bridge = androidBridge();
        if (bridge && typeof bridge.requestIgnoreBatteryOptimizations === "function") {
          bridge.requestIgnoreBatteryOptimizations();
        }
      });
    }

    // Android Shared Storage Permission Button
    const btnStoragePerm = $("btn-storage-perm");
    if (btnStoragePerm) {
      btnStoragePerm.addEventListener("click", () => {
        const bridge = androidBridge();
        if (bridge && typeof bridge.requestStoragePermission === "function") {
          bridge.requestStoragePermission();
        }
      });
    }

    // Settings Inline App Passcode Controls
    $("btn-applock-setup")?.addEventListener("click", () => openAppLockEditor("setup"));
    $("btn-applock-change")?.addEventListener("click", () => openAppLockEditor("change"));
    $("btn-applock-disable")?.addEventListener("click", () => openAppLockEditor("disable"));
    $("btn-applock-locknow")?.addEventListener("click", () => lockNow(true));
    $("btn-applock-cancel")?.addEventListener("click", closeAppLockEditor);
    $("btn-applock-submit")?.addEventListener("click", submitAppLockEditor);

    for (const id of ["applock-cur-pin", "applock-new-pin", "applock-confirm-pin"]) {
      const inp = $(id);
      if (!inp) continue;
      inp.addEventListener("input", () => {
        const cleaned = inp.value.replace(/\D/g, "").slice(0, 12);
        if (inp.value !== cleaned) inp.value = cleaned;
      });
      inp.addEventListener("keydown", (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          e.stopPropagation();
          submitAppLockEditor();
        }
      });
    }

    // Settings Modal
    $("btn-open-settings").addEventListener("click", openSettingsModal);
    $("btn-close-settings").addEventListener("click", () => {
      commitSettingsFocus();
      closeAppLockEditor();
      $("modal-settings").classList.add("hidden");
    });

    // Settings apply immediately: switches on toggle, text fields when committed
    // (blur or Enter). Custom DERP host/STUN/insecure are bundled together and
    // non-focused fields are re-synced from backend state after each save.
    const textVal = (el) => el.value.trim();
    const readStunPort = (el) => {
      const raw = el.value.trim();
      if (raw === "") return 0;
      const n = parseInt(raw, 10);
      return Number.isNaN(n) || n < -1 || n > 65535 ? null : n;
    };
    const settingsFields = [
      { id: "set-device-name", key: "device_name", read: textVal, required: true,
        cur: () => getState()?.identity?.device_name || "" },
      { id: "set-socks-addr", key: "socks_listen_addr", read: textVal, required: true,
        cur: () => getState()?.settings?.socks_listen_addr || "127.0.0.1:1080" },
      { id: "set-remote-dns", key: "socks_remote_dns", read: (el) => el.checked,
        cur: () => getState()?.settings?.socks_remote_dns !== false },
      { id: "set-custom-derp", key: "custom_derp", read: textVal,
        cur: () => getState()?.settings?.custom_derp || "" },
      { id: "set-custom-derp-stun", key: "custom_derp_stun_port",
        read: readStunPort,
        invalidMsg: "toast_stun_invalid",
        cur: () => getState()?.settings?.custom_derp_stun_port || 0 },
      { id: "set-custom-derp-insecure", key: "custom_derp_insecure", read: (el) => el.checked,
        cur: () => Boolean(getState()?.settings?.custom_derp_insecure) },
      { id: "set-rendezvous", key: "rendezvous_url", read: textVal,
        cur: () => getState()?.settings?.rendezvous_url || "" },
      { id: "set-derp", key: "derp_map_url", read: textVal,
        cur: () => getState()?.settings?.derp_map_url || "" },
    ];
    const customDerpKeys = new Set(["custom_derp", "custom_derp_stun_port", "custom_derp_insecure"]);
    const restoreField = (f, el) => {
      const v = f.cur();
      if (el.type === "checkbox") el.checked = Boolean(v);
      else el.value = f.key === "custom_derp_stun_port" ? (v ? String(v) : "") : v;
    };
    const syncSettingsFields = (forceAll = false) => {
      for (const f of settingsFields) {
        const el = $(f.id);
        if (!el) continue;
        if (!forceAll && el === document.activeElement && el.type !== "checkbox") continue;
        restoreField(f, el);
      }
      syncCustomDerpDependents();
    };
    $("set-custom-derp")?.addEventListener("input", syncCustomDerpDependents);

    let settingsSaveChain = Promise.resolve();
    let pendingSettingsSaves = 0;
    const enqueueSettingsSave = (payload) => {
      pendingSettingsSaves++;
      settingsSaveChain = settingsSaveChain.then(async () => {
        try {
          await api("POST", "/api/settings", payload);
          showToast(tr("toast_settings_saved"));
        } catch (err) {
          showToast(err.message, true);
        } finally {
          pendingSettingsSaves--;
          if (pendingSettingsSaves === 0) {
            syncSettingsFields(false);
          }
        }
      });
      return settingsSaveChain;
    };

    for (const f of settingsFields) {
      const el = $(f.id);
      if (!el) continue;
      el.addEventListener("change", async () => {
        const val = f.read(el);
        if (val === null) {
          showToast(tr(f.invalidMsg), true);
          restoreField(f, el);
          return;
        }
        if (customDerpKeys.has(f.key)) {
          const derpEl = $("set-custom-derp");
          const stunEl = $("set-custom-derp-stun");
          const insecEl = $("set-custom-derp-insecure");
          const nextDerp = derpEl ? textVal(derpEl) : "";
          const curSettings = getState()?.settings;
          if (!nextDerp) {
            const curDerp = curSettings?.custom_derp || "";
            const curStun = curSettings?.custom_derp_stun_port || 0;
            const curInsec = Boolean(curSettings?.custom_derp_insecure);
            if (!curDerp && curStun === 0 && !curInsec) {
              syncSettingsFields(false);
              return;
            }
            await enqueueSettingsSave({
              custom_derp: "",
              custom_derp_stun_port: 0,
              custom_derp_insecure: false,
            });
            return;
          }
          const nextStun = stunEl ? readStunPort(stunEl) : 0;
          if (nextStun === null) {
            showToast(tr("toast_stun_invalid"), true);
            restoreField(settingsFields.find((x) => x.key === "custom_derp_stun_port"), stunEl);
            return;
          }
          const nextInsec = Boolean(insecEl?.checked);
          const unchanged =
            nextDerp === (curSettings?.custom_derp || "") &&
            nextStun === (curSettings?.custom_derp_stun_port || 0) &&
            nextInsec === Boolean(curSettings?.custom_derp_insecure);
          if (unchanged) {
            syncSettingsFields(false);
            return;
          }
          await enqueueSettingsSave({
            custom_derp: nextDerp,
            custom_derp_stun_port: nextStun,
            custom_derp_insecure: nextInsec,
          });
          return;
        }
        if ((f.required && val === "") || val === f.cur()) {
          restoreField(f, el);
          return;
        }
        await enqueueSettingsSave({ [f.key]: val });
      });
    }

    // Enter commits the current settings text field (while preserving sub-forms).
    $("form-settings").addEventListener("keydown", (e) => {
      if (e.key !== "Enter" || !e.target.matches("input:not([type=checkbox])")) return;
      if (e.target.closest("#form-add-svc")) return;
      e.preventDefault();
      if (e.target.closest("#applock-editor")) $("btn-applock-submit").click();
      else e.target.blur();
    });
  }

  return { bindSettings, closeAppLockEditor, commitSettingsFocus, renderAppLockSettings };
}
