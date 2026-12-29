export function createViews({ getState, $, tr, setHTMLIfChanged, isAndroidMode, androidBridge, esc, peerPingResults, pingingPeers, openCustomFwdPeers }) {
  function renderDashboard(isServer) {
    const card = $("status-dashboard");
    if (!card || !getState()) return;

    const srv = getState().server || {};
    const settings = getState().settings || {};
    const peers = getState().peers || [];
    const services = getState().services || [];
    const activeFwds = getState().active_forwards || [];
    const socks = getState().socks || {};
    const exitVpnPeer = getState().exit_vpn_peer || "";

    const led = $("dash-led");
    const statusEl = $("dash-status");
    const summaryEl = $("dash-summary");
    const kpiValEl = $("dash-kpi-val");
    const kpiLabelEl = $("dash-kpi-label");
    const derpSuffix = settings.force_derp ? tr("srv_status_derp_tag") : "";

    if (isServer) {
      const running = Boolean(srv.running);
      const connectedCount = (srv.connected_peers || []).length;
      const rcEnabled = Boolean(settings.allow_remote_control);
      const rcPeersCount = peers.filter((p) => p.policy?.allow_remote_control).length;

      const isConnected = running && connectedCount > 0;
      card.classList.toggle("is-active", running);
      card.classList.toggle("is-connected", isConnected);
      led.className = "led " + (running ? "on" : "amber");

      if (running) {
        statusEl.textContent =
          connectedCount > 0
            ? tr("srv_status_connected", { count: connectedCount, derp: derpSuffix })
            : tr("srv_status_waiting", { derp: derpSuffix });
      } else {
        statusEl.textContent = tr("srv_status_starting");
      }

      if (rcEnabled) {
        summaryEl.textContent =
          rcPeersCount > 0
            ? tr("dash_srv_sum_rc", { count: rcPeersCount })
            : tr("dash_srv_sum_rc_none");
        summaryEl.className = "dash-summary is-warn";
      } else if (settings.restrict_ports) {
        const enabledSvcs = services.filter((s) => s.enabled).length;
        summaryEl.textContent = tr("dash_srv_sum_restricted", { count: enabledSvcs });
        summaryEl.className = "dash-summary";
      } else {
        summaryEl.textContent = tr("dash_srv_sum_all_ports");
        summaryEl.className = "dash-summary";
      }

      const connHTML =
        connectedCount > 0
          ? `<span class="kpi-accent">${connectedCount}</span>`
          : `<span>${connectedCount}</span>`;
      setHTMLIfChanged(kpiValEl, `${connHTML}<span class="kpi-dim"><span class="kpi-sep">/</span>${peers.length}</span>`);
      kpiLabelEl.textContent = tr("dash_srv_kpi_label");
    } else {
      const socksOn = Boolean(socks.running);
      const activeExitPeer = exitVpnPeer || (socksOn ? socks.exit_peer || socks.listen_addr : "");
      const active = Boolean(exitVpnPeer) || socksOn || activeFwds.length > 0;

      card.classList.toggle("is-active", active);
      card.classList.toggle("is-connected", active);
      led.className = "led" + (active ? " on" : "");

      let cliStatus = tr("dash_cli_idle");
      if (exitVpnPeer) {
        cliStatus = tr("dash_cli_active_vpn");
      } else if (socksOn) {
        cliStatus = tr("dash_cli_active_socks");
      } else if (activeFwds.length > 0) {
        cliStatus = tr("dash_cli_active_fwds", { count: activeFwds.length });
      }
      statusEl.textContent = cliStatus + derpSuffix;

      summaryEl.textContent = activeExitPeer
        ? tr("dash_cli_sum_exit", { peer: activeExitPeer, count: peers.length })
        : tr("dash_cli_sum_idle", { count: peers.length });
      summaryEl.className = "dash-summary";

      setHTMLIfChanged(
        kpiValEl,
        activeFwds.length > 0
          ? `<span class="kpi-accent">${activeFwds.length}</span>`
          : `<span>0</span>`
      );
      kpiLabelEl.textContent = tr("dash_cli_kpi_label");
    }
  }

  function renderAndroidBackgroundSettings() {
    const android = isAndroidMode();
    const wakePanel = $("set-wakelock-panel");
    const swWake = $("set-wakelock");
    if (wakePanel && swWake) {
      wakePanel.classList.toggle("hidden", !android);
      if (!swWake.disabled) {
        swWake.checked = Boolean(getState()?.settings?.keep_awake);
      }
    }

    const batteryPanel = $("set-battery-panel");
    const batterySub = $("set-battery-sub");
    const batteryBtn = $("btn-battery-opt");
    const bridge = androidBridge();
    const hasBatteryBridge =
      android && bridge && typeof bridge.requestIgnoreBatteryOptimizations === "function";
    if (batteryPanel) {
      batteryPanel.classList.toggle("hidden", !hasBatteryBridge);
    }
    if (hasBatteryBridge && batterySub && batteryBtn) {
      let ignored = false;
      try {
        if (typeof bridge.isIgnoringBatteryOptimizations === "function") {
          ignored = Boolean(bridge.isIgnoringBatteryOptimizations());
        }
      } catch {
        ignored = false;
      }
      batterySub.textContent = tr(ignored ? "battery_sub_ok" : "battery_sub_needed");
      batteryBtn.textContent = tr(ignored ? "battery_btn_ok" : "battery_btn_allow");
      batteryBtn.classList.toggle("is-done", ignored);
    }

    const storagePanel = $("set-storage-panel");
    const storageSub = $("set-storage-sub");
    const storageBtn = $("btn-storage-perm");
    const hasStorageBridge =
      android && bridge && typeof bridge.requestStoragePermission === "function";
    if (storagePanel) {
      storagePanel.classList.toggle("hidden", !hasStorageBridge);
    }
    if (hasStorageBridge && storageSub && storageBtn) {
      let granted = false;
      try {
        if (typeof bridge.hasStoragePermission === "function") {
          granted = Boolean(bridge.hasStoragePermission());
        }
      } catch {
        granted = false;
      }
      storageSub.textContent = tr(granted ? "storage_sub_ok" : "storage_sub_needed");
      storageBtn.textContent = tr(granted ? "storage_btn_ok" : "storage_btn_allow");
      storageBtn.classList.toggle("is-done", granted);
    }
  }

  // ── Render Mode 1: SERVER ────────────────────────────────────

  function renderServerView() {
    const settings = getState().settings || {};

    // Exit Node Switch
    const swExit = $("sw-exit-node");
    if (!swExit.disabled) {
      swExit.checked = Boolean(settings.enable_exit_node);
    }

    // Opt-In Remote Control Switch
    const rcEnabled = Boolean(settings.allow_remote_control);
    const swRC = $("sw-remote-control");
    const rcSub = $("rc-status-sub");
    if (!swRC.disabled) {
      swRC.checked = rcEnabled;
    }
    if (rcEnabled) {
      rcSub.textContent = tr("srv_rc_sub_on");
      rcSub.classList.add("warn-text");
    } else {
      rcSub.textContent = tr("srv_rc_sub_off");
      rcSub.classList.remove("warn-text");
    }

    // Active pairing live banner (if waiting while modal hidden)
    const p = getState().pairing || {};
    const modalHidden = $("modal-host-pair").classList.contains("hidden");
    const showBanner = modalHidden && p.status === "waiting" && Boolean(p.code);
    $("pair-live-banner").classList.toggle("hidden", !showBanner);
    if (showBanner) {
      $("pair-live-code").textContent = p.code;
    }

    renderServerPeers();
  }

  let portsAutoOpened = false;

  function renderServerServices() {
    const list = $("server-services-list");
    const services = getState().services || [];
    const restricted = Boolean(getState().settings?.restrict_ports);
    const enabledCount = services.filter((s) => s.enabled).length;
    $("svc-count").textContent = String(services.length);

    const badge = $("ports-mode-badge");
    if (badge) {
      if (restricted) {
        badge.textContent = tr("ports_badge_restricted", { count: enabledCount });
        badge.classList.remove("accent");
      } else {
        badge.textContent = tr("ports_badge_all");
        badge.classList.add("accent");
      }
    }
    const disclosure = $("srv-ports-disclosure");
    if (disclosure && restricted && !portsAutoOpened) {
      disclosure.open = true;
      portsAutoOpened = true;
    }

    if (services.length === 0) {
      setHTMLIfChanged(
        list,
        `<div class="empty-row">${esc(restricted ? tr("svc_empty_restricted") : tr("svc_empty_all"))}</div>`
      );
      return;
    }

    setHTMLIfChanged(
      list,
      services
        .map((svc) => {
          const proto = (svc.protocol || "tcp").toUpperCase();
          return `
          <div class="list-row">
            <div class="row-info">
              <div class="row-title-line">
                <span class="row-title">${esc(svc.name)}</span>
                <span class="platform-tag">${esc(proto)} :${svc.listen_port}</span>
              </div>
              <div class="row-sub mono">→ ${esc(svc.target)}</div>
            </div>
            <div class="row-actions">
              <label class="switch" aria-label="${esc(tr("svc_toggle_aria", { name: svc.name }))}">
                <input type="checkbox" class="js-svc-toggle" data-name="${esc(svc.name)}" data-port="${svc.listen_port}" data-protocol="${esc(proto.toLowerCase())}" ${svc.enabled ? "checked" : ""} />
                <span class="switch-track"><span class="switch-thumb"></span></span>
              </label>
              <button class="del-btn js-svc-del" data-name="${esc(svc.name)}" data-port="${svc.listen_port}" data-protocol="${esc(proto.toLowerCase())}" title="${esc(tr("svc_del_title"))}" aria-label="${esc(tr("btn_delete"))}">×</button>
            </div>
          </div>
        `;
        })
        .join("")
    );
  }

  function renderServerPeers() {
    const list = $("server-peers-list");
    const peers = getState().peers || [];
    const connectedMap = new Map();
    for (const cp of getState().server?.connected_peers || []) {
      if (cp && cp.node_public_key) {
        connectedMap.set(cp.node_public_key, cp);
      }
    }
    $("srv-peer-count").textContent = String(peers.length);

    if (peers.length === 0) {
      setHTMLIfChanged(list, `<div class="empty-row">${esc(tr("srv_peers_empty"))}</div>`);
      return;
    }

    setHTMLIfChanged(
      list,
      peers
        .map((peer) => {
          const live = connectedMap.get(peer.node_public_key);
          const isOnline = Boolean(live);
          const allowExit = Boolean(peer.policy?.allow_exit_node);
          const allowControl = Boolean(peer.policy?.allow_remote_control);
          const platform = peer.platform || "device";
          const subText = isOnline
            ? live.direct
              ? tr("peer_online_direct")
              : tr("peer_online_derp")
            : tr("peer_offline");
          return `
          <div class="list-row">
            <div class="row-info">
              <div class="row-title-line">
                <span class="led ${isOnline ? "on" : ""}"></span>
                <span class="row-title">${esc(peer.name)}</span>
                <span class="platform-tag">${esc(platform)}</span>
              </div>
              <div class="row-sub">${esc(subText)}${allowControl ? esc(tr("peer_rc_tag")) : ""}</div>
            </div>
            <div class="row-actions">
              <button
                type="button"
                class="pill-toggle js-peer-control ${allowControl ? "warn-active" : ""}"
                data-peer="${esc(peer.name)}"
                data-next="${!allowControl}"
                title="${esc(tr("pill_ctrl_title"))}"
              >${esc(tr("pill_ctrl"))}</button>
              <button
                type="button"
                class="pill-toggle js-peer-exit ${allowExit ? "active" : ""}"
                data-peer="${esc(peer.name)}"
                data-next="${!allowExit}"
                title="${esc(tr("pill_exit_title"))}"
              >${esc(tr("pill_exit"))}</button>
              <button
                type="button"
                class="del-btn js-peer-revoke"
                data-peer="${esc(peer.name)}"
                title="${esc(tr("peer_revoke_title"))}"
                aria-label="${esc(tr("btn_remove"))}"
              >×</button>
            </div>
          </div>
        `;
        })
        .join("")
    );
  }

  // ── Render Mode 2: CLIENT ────────────────────────────────────

  function renderClientView() {
    const peers = getState().peers || [];
    const settings = getState().settings || {};
    const socks = getState().socks || {};
    const activeFwds = getState().active_forwards || [];
    const savedFwds = getState().saved_forwards || [];

    $("cli-peer-count").textContent = String(peers.length);
    const container = $("client-devices-list");

    if (
      document.activeElement &&
      container.contains(document.activeElement) &&
      document.activeElement.tagName === "INPUT" &&
      document.activeElement.type !== "checkbox"
    ) {
      return;
    }

    if (peers.length === 0) {
      setHTMLIfChanged(
        container,
        `
        <div class="empty-card">
          <img class="empty-cat" src="/brand-mark.png" alt="" />
          <div class="empty-card-title">${esc(tr("cli_empty_title"))}</div>
          <div class="empty-steps">
            <div>${esc(tr("cli_empty_step1"))}</div>
            <div>${esc(tr("cli_empty_step2"))}</div>
          </div>
        </div>
      `
      );
      return;
    }

    setHTMLIfChanged(
      container,
      peers.map((peer) => renderClientDeviceCard(peer, socks, activeFwds, savedFwds)).join("")
    );

    const android = isAndroidMode();
    const exitVpnPeer = getState().exit_vpn_peer || "";
    for (const input of container.querySelectorAll(".js-client-exit-toggle")) {
      if (input.disabled) continue;
      const peerName = input.dataset.peer;
      const expected = android
        ? Boolean(exitVpnPeer && exitVpnPeer === peerName)
        : Boolean(socks.running && socks.exit_peer === peerName);
      if (input.checked !== expected) {
        input.checked = expected;
      }
    }
  }

  function collectPeerPortItems(peer, activeFwds, savedFwds) {
    const items = [];
    const seen = new Set();

    const findActive = (remotePort, remoteTarget) =>
      activeFwds.find(
        (f) =>
          f.peer_name === peer.name &&
          (remoteTarget
            ? f.remote_target === remoteTarget
            : f.remote_port === remotePort && !f.remote_target)
      );

    // 1. Advertised services from this peer
    for (const svc of peer.services || []) {
      const key = `p:${svc.listen_port}`;
      if (seen.has(key)) continue;
      seen.add(key);
      const act = findActive(svc.listen_port, "");
      const saved = savedFwds.find(
        (s) => s.peer_name === peer.name && s.remote_port === svc.listen_port && !s.remote_target
      );
      items.push({
        label: svc.name || `Port ${svc.listen_port}`,
        remotePort: svc.listen_port,
        remoteTarget: "",
        localAddr: act?.local_addr || saved?.local_addr || `127.0.0.1:${svc.listen_port}`,
        activeID: act?.id || "",
        savedID: saved?.id || "",
        custom: false,
      });
    }

    // 2. Saved forwards for this peer
    for (const sf of savedFwds) {
      if (sf.peer_name !== peer.name) continue;
      const key = sf.remote_target ? `t:${sf.remote_target}` : `p:${sf.remote_port}`;
      if (seen.has(key)) continue;
      seen.add(key);
      const act = findActive(sf.remote_port, sf.remote_target || "");
      items.push({
        label: sf.remote_target || `Port ${sf.remote_port}`,
        remotePort: sf.remote_port || 0,
        remoteTarget: sf.remote_target || "",
        localAddr: act?.local_addr || sf.local_addr,
        activeID: act?.id || "",
        savedID: sf.id,
        custom: true,
      });
    }

    // 3. Any remaining ad-hoc active forwards
    for (const af of activeFwds) {
      if (af.peer_name !== peer.name) continue;
      const key = af.remote_target ? `t:${af.remote_target}` : `p:${af.remote_port}`;
      if (seen.has(key)) continue;
      seen.add(key);
      items.push({
        label: af.remote_target || `Port ${af.remote_port}`,
        remotePort: af.remote_port || 0,
        remoteTarget: af.remote_target || "",
        localAddr: af.local_addr,
        activeID: af.id,
        savedID: "",
        custom: true,
      });
    }

    return items;
  }

  function renderClientDeviceCard(peer, socks, activeFwds, savedFwds) {
    const connectable = Boolean(peer.tailcat_addr);
    const android = isAndroidMode();
    const isAndroidExitActive = Boolean(android && getState()?.exit_vpn_peer === peer.name);
    const isExitActive = android
      ? isAndroidExitActive
      : Boolean(socks.running && socks.exit_peer === peer.name);
    const portItems = collectPeerPortItems(peer, activeFwds, savedFwds);
    const hasActiveFwd = portItems.some((it) => Boolean(it.activeID));
    const cardActive = isExitActive || hasActiveFwd;
    const isPinging = pingingPeers.has(peer.name);
    const pingRes = peerPingResults.get(peer.name);
    const pingText = pingRes
      ? tr(pingRes.direct ? "cli_ping_direct" : "cli_ping_derp", { ms: pingRes.ms })
      : "";
    const showCustomAdd = openCustomFwdPeers.has(peer.name);

    const exitSubHTML = isExitActive
      ? android
        ? `<div class="row-sub" style="color: var(--tiffany-light);">${esc(tr("cli_exit_active_android"))}</div>`
        : `<div class="row-sub mono copyable js-copy" data-copy="socks5h://${esc(socks.listen_addr)}" title="${esc(tr("cli_exit_copy_title"))}">socks5h://${esc(socks.listen_addr)} · ${esc(tr("cli_copy_hint"))}</div>`
      : `<div class="row-sub">${esc(connectable ? tr(android ? "cli_exit_sub_android" : "cli_exit_sub") : tr("cli_no_addr"))}</div>`;

    const portRowsHTML = portItems
      .map((item) => {
        const running = Boolean(item.activeID);
        const subHTML = running
          ? `<div class="row-sub mono copyable js-copy" data-copy="${esc(item.localAddr)}" title="${esc(tr("cli_fwd_copy_title"))}">${esc(item.localAddr)} · ${esc(tr("cli_copy_hint"))}</div>`
          : `<div class="row-sub mono">→ ${esc(item.remoteTarget || ":" + item.remotePort)}</div>`;
        return `
          <div class="device-sub-row">
            <div class="row-info">
              <div class="row-title" style="font-size: 13.5px;">${esc(item.label)}</div>
              ${subHTML}
            </div>
            <div class="row-actions">
              <label class="switch" aria-label="${esc(tr("cli_fwd_aria", { label: item.label }))}">
                <input
                  type="checkbox"
                  class="js-fwd-toggle"
                  data-peer="${esc(peer.name)}"
                  data-local="${esc(item.localAddr)}"
                  data-rport="${item.remotePort}"
                  data-rtarget="${esc(item.remoteTarget)}"
                  data-active-id="${esc(item.activeID)}"
                  ${running ? "checked" : ""}
                  ${connectable ? "" : 'disabled data-unavailable="true"'}
                />
                <span class="switch-track"><span class="switch-thumb"></span></span>
              </label>
              ${
                item.custom && item.savedID
                  ? `<button type="button" class="del-btn js-del-saved-fwd" data-saved-id="${esc(item.savedID)}" data-active-id="${esc(item.activeID)}" title="${esc(tr("cli_fwd_del_title"))}">×</button>`
                  : ""
              }
            </div>
          </div>
        `;
      })
      .join("");

    const customFormHTML = showCustomAdd
      ? `
        <form class="device-inline-add js-custom-fwd-form" data-peer="${esc(peer.name)}">
          <div class="preset-bar">
            <button type="button" class="preset-chip js-cli-fwd-preset" data-port="3389">RDP 3389</button>
            <button type="button" class="preset-chip js-cli-fwd-preset" data-port="22">SSH 22</button>
            <button type="button" class="preset-chip js-cli-fwd-preset" data-port="8080">HTTP 8080</button>
            <button type="button" class="preset-chip js-cli-fwd-preset" data-port="445">SMB 445</button>
          </div>
          <div class="device-inline-fields">
            <input class="field mono" name="remote_port" type="number" min="1" max="65535" placeholder="${esc(tr("cli_fwd_rport_ph"))}" required />
            <input class="field mono" name="local_port" type="number" min="1" max="65535" placeholder="${esc(tr("cli_fwd_lport_ph"))}" style="width: 108px;" />
            <button type="submit" class="btn-inline">${esc(tr("cli_fwd_start"))}</button>
          </div>
        </form>
      `
      : "";

    const hasRemoteControl = (peer.capabilities || []).includes("remote_control");
    const pingBtnHTML = connectable
      ? `<button type="button" class="ping-pill js-peer-ping ${pingText && !isPinging ? "measured" : ""}" data-peer="${esc(peer.name)}" title="${esc(pingText ? tr("cli_ping_retry_title") : tr("cli_ping"))}" ${isPinging ? "disabled" : ""}>${esc(isPinging ? tr("cli_pinging") : pingText || tr("cli_ping"))}</button>`
      : "";

    return `
      <article class="device-card ${cardActive ? "is-active" : ""}">
        <div class="device-head">
          <div class="device-title-wrap">
            <span class="led ${cardActive ? "accent" : ""}"></span>
            <span class="device-name">${esc(peer.name)}</span>
            <span class="platform-tag">${esc(peer.platform || "device")}</span>
            ${hasRemoteControl ? `<span class="cap-tag" title="${esc(tr("cli_cap_rc_title"))}">${esc(tr("cli_cap_rc"))}</span>` : ""}
          </div>
          <div class="row-actions">
            ${pingBtnHTML}
            <button type="button" class="del-btn js-peer-revoke" data-peer="${esc(peer.name)}" title="${esc(tr("cli_remove_title"))}" aria-label="${esc(tr("btn_remove"))}">×</button>
          </div>
        </div>

        <div class="switch-row">
          <div class="row-info">
            <div class="row-title">${esc(tr("cli_exit_title"))}</div>
            ${exitSubHTML}
          </div>
          <label class="switch" aria-label="${esc(tr("cli_exit_aria", { name: peer.name }))}">
            <input
              type="checkbox"
              class="js-client-exit-toggle"
              data-peer="${esc(peer.name)}"
              ${isExitActive ? "checked" : ""}
              ${connectable ? "" : 'disabled data-unavailable="true"'}
            />
            <span class="switch-track"><span class="switch-thumb"></span></span>
          </label>
        </div>

        ${portRowsHTML}
        ${customFormHTML}

        ${
          connectable
            ? `
          <div class="device-foot">
            <button type="button" class="text-btn js-toggle-custom-fwd" data-peer="${esc(peer.name)}">
              ${esc(showCustomAdd ? tr("btn_collapse") : tr("cli_add_custom_fwd"))}
            </button>
          </div>
        `
            : ""
        }
      </article>
    `;
  }

  // ── Host Pairing Modal ───────────────────────────────────────

  function renderHostPairingModal() {
    const p = getState()?.pairing || { status: "idle" };
    const codeEl = $("host-pair-code");
    const qrEl = $("host-pair-qr");
    const statusEl = $("host-pair-status");
    const cancelBtn = $("btn-cancel-pair");
    const rcRow = $("host-pair-rc-row");
    const rcSub = $("host-pair-rc-sub");
    const rcSw = $("sw-pair-grant-rc");

    const masterRC = Boolean(getState()?.settings?.allow_remote_control);
    const showRCRow = masterRC && (p.status === "allocating" || p.status === "waiting");
    if (rcRow) {
      rcRow.classList.toggle("hidden", !showRCRow);
      const grantRC = Boolean(p.grant_remote_control);
      rcRow.classList.toggle("is-off", !grantRC);
      if (rcSw && !rcSw.disabled) {
        rcSw.checked = grantRC;
      }
      if (rcSub) {
        rcSub.textContent = tr(grantRC ? "host_pair_rc_sub_on" : "host_pair_rc_sub_off");
        rcSub.classList.toggle("warn-text", grantRC);
      }
    }

    if (p.status === "allocating") {
      codeEl.textContent = tr("host_pair_generating");
      qrEl.classList.add("hidden");
      statusEl.innerHTML = `<span class="led amber"></span><span>${esc(tr("host_pair_requesting"))}</span>`;
      cancelBtn.textContent = tr("btn_cancel_pair");
      return;
    }

    if (p.status === "waiting") {
      codeEl.textContent = p.code || "—";
      if (p.qr_svg) {
        qrEl.innerHTML = p.qr_svg;
        qrEl.classList.remove("hidden");
      }
      statusEl.innerHTML = `<span class="led accent"></span><span>${esc(tr("host_pair_waiting"))}</span>`;
      cancelBtn.textContent = tr("btn_cancel_pair");
      return;
    }

    if (p.status === "paired") {
      codeEl.textContent = p.peer?.name
        ? tr("host_pair_paired_name", { name: p.peer.name })
        : tr("host_pair_paired");
      qrEl.classList.add("hidden");
      statusEl.innerHTML = `<span class="led on"></span><span>${esc(tr("host_pair_success_msg"))}</span>`;
      cancelBtn.textContent = tr("btn_done");
      return;
    }

    if (p.status === "error") {
      codeEl.textContent = tr("host_pair_failed");
      qrEl.classList.add("hidden");
      statusEl.innerHTML = `<span class="led" style="background: var(--red)"></span><span>${esc(p.error || tr("host_pair_error_fallback"))}</span>`;
      cancelBtn.textContent = tr("modal_close");
      return;
    }

    if (p.status === "canceled") {
      codeEl.textContent = tr("host_pair_canceled");
      qrEl.classList.add("hidden");
      statusEl.innerHTML = `<span class="led"></span><span>${esc(tr("host_pair_canceled_msg"))}</span>`;
      cancelBtn.textContent = tr("modal_close");
    }
  }

  function renderSettingsLogs() {
    const box = $("settings-logs");
    const logs = getState()?.logs || [];
    if (logs.length === 0) {
      box.textContent = tr("logs_empty");
      return;
    }
    box.innerHTML = logs
      .slice(-40)
      .reverse()
      .map(
        (l) =>
          `<div class="log-line"><span class="log-time">${esc(l.time)}</span>${esc(l.message)}</div>`
      )
      .join("");
  }


  return { renderDashboard, renderAndroidBackgroundSettings, renderServerView, renderServerServices, renderClientView, renderHostPairingModal, renderSettingsLogs };
}
