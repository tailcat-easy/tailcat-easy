export function bindPairing({ getState, $, renderHostPairingModal, tr, esc, api, showToast, render, copyText }) {
  let hostPairRequesting = false;
  let hostPairCancelRequested = false;

  // Host Pairing Button & Live Banner
  const openHostPairing = async (forceNew, overrideGrantRC) => {
    const cur = getState()?.pairing;
    $("modal-host-pair").classList.remove("hidden");
    if (!forceNew && cur && cur.status === "waiting" && cur.code) {
      renderHostPairingModal();
      return;
    }
    const masterRC = Boolean(getState()?.settings?.allow_remote_control);
    const allowRC = masterRC
      ? typeof overrideGrantRC === "boolean"
        ? overrideGrantRC
        : true
      : false;
    const rcRow = $("host-pair-rc-row");
    const rcSw = $("sw-pair-grant-rc");
    const rcSub = $("host-pair-rc-sub");
    if (rcRow) {
      rcRow.classList.toggle("hidden", !masterRC);
      rcRow.classList.toggle("is-off", !allowRC);
    }
    if (rcSw) {
      rcSw.checked = allowRC;
      rcSw.disabled = true;
    }
    if (rcSub) {
      rcSub.textContent = tr(allowRC ? "host_pair_rc_sub_on" : "host_pair_rc_sub_off");
      rcSub.classList.toggle("warn-text", allowRC);
    }
    $("host-pair-code").textContent = tr("host_pair_generating");
    $("host-pair-qr").classList.add("hidden");
    $("host-pair-status").innerHTML = `<span class="led amber"></span><span>${esc(tr("host_pair_requesting"))}</span>`;
    hostPairRequesting = true;
    hostPairCancelRequested = false;
    try {
      if (!getState()?.server?.running) {
        await api("POST", "/api/server/start");
      }
      if (hostPairCancelRequested) return;
      const allowExit = Boolean(getState()?.settings?.enable_exit_node);
      await api("POST", "/api/pair/host", {
        allow_exit_node: allowExit,
        allow_remote_control: allowRC,
      });
      if (hostPairCancelRequested) {
        await api("POST", "/api/pair/cancel").catch(() => {});
      }
    } catch (err) {
      if (!hostPairCancelRequested) {
        showToast(err.message, true);
        $("host-pair-code").textContent = tr("host_pair_gen_failed");
        $("host-pair-status").innerHTML = `<span class="led" style="background: var(--red)"></span><span>${esc(err.message)}</span>`;
      }
    } finally {
      hostPairRequesting = false;
      if (rcSw) rcSw.disabled = false;
    }
  };

  const swPairGrantRC = $("sw-pair-grant-rc");
  if (swPairGrantRC) {
    swPairGrantRC.addEventListener("change", () => {
      const wantRC = swPairGrantRC.checked;
      openHostPairing(true, wantRC);
    });
  }

  $("btn-host-pair").addEventListener("click", () => {
    const isWaiting = getState()?.pairing?.status === "waiting" && Boolean(getState()?.pairing?.code);
    openHostPairing(!isWaiting);
  });
  $("pair-live-banner").addEventListener("click", () => openHostPairing(false));

  $("btn-close-host-pair").addEventListener("click", () => {
    $("modal-host-pair").classList.add("hidden");
    render();
  });

  $("btn-copy-code").addEventListener("click", () => {
    const code = getState()?.pairing?.code;
    if (code) copyText(code, tr("copied_code"));
  });

  $("host-pair-copy").addEventListener("click", () => {
    const code = getState()?.pairing?.code;
    if (code && getState()?.pairing?.status === "waiting") {
      copyText(code, tr("copied_code"));
    }
  });

  $("btn-cancel-pair").addEventListener("click", async () => {
    const status = getState()?.pairing?.status;
    const wasInFlight = hostPairRequesting;
    if (wasInFlight) {
      hostPairCancelRequested = true;
    }
    if (wasInFlight || status === "waiting" || status === "allocating") {
      try {
        await api("POST", "/api/pair/cancel");
      } catch (err) {
        if (!wasInFlight) showToast(err.message, true);
      }
    }
    $("modal-host-pair").classList.add("hidden");
    render();
  });

  // Add Service Toggle & Presets
  $("btn-toggle-add-svc").addEventListener("click", () => {
    const form = $("form-add-svc");
    const nowOpen = form.classList.toggle("hidden") === false;
    $("btn-toggle-add-svc").textContent = nowOpen ? tr("btn_collapse") : tr("btn_add");
    if (nowOpen) $("inp-svc-name").focus();
  });

  $("form-add-svc").addEventListener("click", (e) => {
    const chip = e.target.closest(".preset-chip");
    if (!chip) return;
    const [name, port, target] = chip.dataset.preset.split("|");
    $("inp-svc-name").value = name;
    $("inp-svc-port").value = port;
    $("inp-svc-target").value = target;
  });

  $("form-add-svc").addEventListener("submit", async (e) => {
    e.preventDefault();
    const name = $("inp-svc-name").value.trim();
    const port = parseInt($("inp-svc-port").value, 10);
    let target = $("inp-svc-target").value.trim();
    if (!name || !port) return;
    if (!target) target = `127.0.0.1:${port}`;
    try {
      await api("POST", "/api/services", {
        name,
        listen_port: port,
        target,
        protocol: "tcp",
        enabled: true,
      });
      $("form-add-svc").reset();
      $("form-add-svc").classList.add("hidden");
      $("btn-toggle-add-svc").textContent = tr("btn_add");
      showToast(tr("toast_svc_added", { name, port }));
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // Join Pairing Modal
  $("btn-open-join").addEventListener("click", () => {
    $("form-join-pair").reset();
    $("modal-join-pair").classList.remove("hidden");
    setTimeout(() => $("inp-join-code").focus(), 40);
  });

  $("btn-close-join-pair").addEventListener("click", () => {
    $("modal-join-pair").classList.add("hidden");
  });

  $("form-join-pair").addEventListener("submit", async (e) => {
    e.preventDefault();
    const code = $("inp-join-code").value.replace(/\s+/g, "").toLowerCase();
    const alias = $("inp-join-alias").value.trim();
    if (!code) return;
    const btn = $("btn-submit-join");
    btn.disabled = true;
    btn.textContent = tr("btn_submit_joining");
    try {
      const res = await api("POST", "/api/pair/join", {
        code,
        alias,
        advertise_server: false,
      });
      $("modal-join-pair").classList.add("hidden");
      const peerName = res.outcome?.peer?.name || alias || tr("remote_device_fallback");
      showToast(tr("toast_paired", { name: peerName }));
    } catch (err) {
      showToast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = tr("btn_submit_join");
    }
  });

}
