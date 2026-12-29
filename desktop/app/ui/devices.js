export function bindDeviceEvents({ getState, copyText, tr, api, showToast, openRCConfirm, openActionConfirm, peerPingResults, pingingPeers, render, openCustomFwdPeers, androidBridge, isAndroidMode, refreshState }) {
  // Delegated Click & Change Events on Dynamic Lists
  document.addEventListener("click", async (e) => {
    // Copyable address
    const copyEl = e.target.closest(".js-copy");
    if (copyEl) {
      copyText(copyEl.dataset.copy, tr("copied_prefix"));
      return;
    }

    // Delete service
    const delSvc = e.target.closest(".js-svc-del");
    if (delSvc) {
      const name = delSvc.dataset.name;
      try {
        await api("DELETE", `/api/services/${delSvc.dataset.port}/${encodeURIComponent(delSvc.dataset.protocol)}`);
        showToast(tr("toast_svc_removed", { name }));
      } catch (err) {
        showToast(err.message, true);
      }
      return;
    }

    // Toggle per-peer Remote Control permission (Server mode — explicit warning on grant!)
    const ctrlBtn = e.target.closest(".js-peer-control");
    if (ctrlBtn) {
      const peer = ctrlBtn.dataset.peer;
      const next = ctrlBtn.dataset.next === "true";
      if (next) {
        const masterOn = Boolean(getState()?.settings?.allow_remote_control);
        openRCConfirm({
          title: tr("rc_confirm_peer_title", { peer }),
          lead: tr("rc_confirm_peer_lead", { peer }),
          note: tr(masterOn ? "rc_confirm_peer_note_on" : "rc_confirm_peer_note_off"),
          confirmLabel: tr("rc_confirm_peer_btn", { peer }),
          onConfirm: async () => {
            await api("POST", `/api/peers/${encodeURIComponent(peer)}/policy`, {
              allow_remote_control: true,
            });
            showToast(tr("toast_peer_rc_on", { peer }));
          },
        });
        return;
      }
      try {
        await api("POST", `/api/peers/${encodeURIComponent(peer)}/policy`, {
          allow_remote_control: false,
        });
        showToast(tr("toast_peer_rc_off", { peer }));
      } catch (err) {
        showToast(err.message, true);
      }
      return;
    }

    // Toggle per-peer Exit Node permission (Server mode)
    const exitBtn = e.target.closest(".js-peer-exit");
    if (exitBtn) {
      const peer = exitBtn.dataset.peer;
      const next = exitBtn.dataset.next === "true";
      try {
        await api("POST", `/api/peers/${encodeURIComponent(peer)}/policy`, {
          allow_exit_node: next,
        });
        showToast(tr(next ? "toast_peer_exit_on" : "toast_peer_exit_off", { peer }));
      } catch (err) {
        showToast(err.message, true);
      }
      return;
    }

    // Revoke peer (both modes)
    const revBtn = e.target.closest(".js-peer-revoke");
    if (revBtn) {
      const peer = revBtn.dataset.peer;
      const ok = await openActionConfirm({
        title: tr("confirm_revoke_title"),
        message: tr("confirm_revoke_peer", { peer }),
        confirmLabel: tr("confirm_revoke_btn"),
        danger: true,
      });
      if (!ok) return;
      const wasActiveExitVpn = isAndroidMode() && getState()?.exit_vpn_peer === peer;
      try {
        await api("DELETE", `/api/peers/${encodeURIComponent(peer)}`);
        if (wasActiveExitVpn) {
          const bridge = androidBridge();
          if (bridge && typeof bridge.stopExitVpn === "function") {
            bridge.stopExitVpn();
          }
        }
        peerPingResults.delete(peer);
        pingingPeers.delete(peer);
        showToast(tr("toast_peer_removed", { peer }));
      } catch (err) {
        showToast(err.message, true);
      }
      return;
    }

    // Ping peer (Client mode)
    const pingBtn = e.target.closest(".js-peer-ping");
    if (pingBtn) {
      const peer = pingBtn.dataset.peer;
      if (pingingPeers.has(peer)) return;
      pingingPeers.add(peer);
      render();
      try {
        const res = await api("POST", `/api/peers/${encodeURIComponent(peer)}/ping`);
        peerPingResults.set(peer, {
          direct: Boolean(res.direct),
          ms: res.direct ? res.disco_ms || res.derp_ms : res.derp_ms,
        });
      } catch (err) {
        showToast(tr("toast_ping_failed", { peer, err: err.message }), true);
      } finally {
        pingingPeers.delete(peer);
        render();
      }
      return;
    }

    // One-tap preset port chip inside Client custom port forward form
    const cliPreset = e.target.closest(".js-cli-fwd-preset");
    if (cliPreset) {
      const form = cliPreset.closest(".js-custom-fwd-form");
      if (form && form.elements.remote_port) {
        form.elements.remote_port.value = cliPreset.dataset.port || "";
        form.elements.remote_port.focus();
      }
      return;
    }

    // Toggle custom port forward inline form
    const toggleCustom = e.target.closest(".js-toggle-custom-fwd");
    if (toggleCustom) {
      const peer = toggleCustom.dataset.peer;
      if (openCustomFwdPeers.has(peer)) {
        openCustomFwdPeers.delete(peer);
      } else {
        openCustomFwdPeers.add(peer);
      }
      render();
      return;
    }

    // Delete saved custom forward
    const delSaved = e.target.closest(".js-del-saved-fwd");
    if (delSaved) {
      const savedId = delSaved.dataset.savedId;
      const activeId = delSaved.dataset.activeId;
      try {
        if (activeId) {
          await api("DELETE", `/api/forwards/${encodeURIComponent(activeId)}`);
        }
        await api("DELETE", `/api/saved-forwards/${encodeURIComponent(savedId)}`);
        showToast(tr("toast_fwd_removed"));
      } catch (err) {
        showToast(err.message, true);
      }
    }
  });

  document.addEventListener("change", async (e) => {
    // Server Service Enable/Disable Switch
    const svcToggle = e.target.closest(".js-svc-toggle");
    if (svcToggle) {
      const { port, protocol } = svcToggle.dataset;
      const wantOn = svcToggle.checked;
      const svc = (getState()?.services || []).find((s) =>
        s.listen_port === Number(port) && (s.protocol || "tcp").toLowerCase() === protocol
      );
      if (!svc) return;
      svcToggle.disabled = true;
      try {
        await api("POST", "/api/services", {
          ...svc,
          enabled: wantOn,
        });
      } catch (err) {
        svcToggle.checked = !wantOn;
        showToast(err.message, true);
      } finally {
        svcToggle.disabled = false;
      }
      return;
    }

    // Client Exit Node Big Switch
    const cliExit = e.target.closest(".js-client-exit-toggle");
    if (cliExit) {
      const peer = cliExit.dataset.peer;
      const wantOn = cliExit.checked;
      const bridge = androidBridge();
      if (isAndroidMode() && bridge && typeof bridge.startExitVpn === "function") {
        // Keep switch snapped to current state until the native VpnService
        // actually establishes or tears down the tunnel; prevents staying stuck
        // ON when VPN consent is cancelled or startup fails.
        cliExit.checked = !wantOn;
        cliExit.disabled = true;
        try {
          if (wantOn) {
            bridge.startExitVpn(peer);
          } else {
            bridge.stopExitVpn();
            showToast(tr("toast_cli_exit_off"));
          }
        } catch (err) {
          showToast(String(err?.message || err), true);
        } finally {
          setTimeout(() => {
            cliExit.disabled = false;
            refreshState();
          }, 500);
        }
        return;
      }
      cliExit.disabled = true;
      try {
        if (wantOn) {
          const listenAddr = getState()?.settings?.socks_listen_addr || "127.0.0.1:1080";
          const remoteDNS = getState()?.settings?.socks_remote_dns !== false;
          await api("POST", "/api/socks/start", {
            listen_addr: listenAddr,
            exit_peer: peer,
            remote_dns: remoteDNS,
            save_as_auto: true,
          });
          showToast(tr("toast_cli_exit_on", { peer, addr: listenAddr }));
        } else {
          await api("POST", "/api/socks/stop");
          await api("POST", "/api/settings", { auto_start_socks: false });
          showToast(tr("toast_cli_exit_off"));
        }
      } catch (err) {
        cliExit.checked = !wantOn;
        showToast(err.message, true);
      } finally {
        cliExit.disabled = false;
        render();
      }
      return;
    }

    // Client Port Forward Switch
    const fwdToggle = e.target.closest(".js-fwd-toggle");
    if (fwdToggle) {
      const wantOn = fwdToggle.checked;
      const peer = fwdToggle.dataset.peer;
      const localAddr = fwdToggle.dataset.local;
      const rPort = parseInt(fwdToggle.dataset.rport || "0", 10);
      const rTarget = fwdToggle.dataset.rtarget || "";
      const activeId = fwdToggle.dataset.activeId || "";
      fwdToggle.disabled = true;
      try {
        if (wantOn) {
          await api("POST", "/api/forwards", {
            peer_name: peer,
            local_addr: localAddr,
            remote_port: rPort,
            remote_target: rTarget,
            save: true,
            auto_start: true,
          });
          showToast(tr("toast_fwd_started", { addr: localAddr }));
        } else if (activeId) {
          await api("DELETE", `/api/forwards/${encodeURIComponent(activeId)}`);
          showToast(tr("toast_fwd_stopped", { addr: localAddr }));
        }
      } catch (err) {
        fwdToggle.checked = !wantOn;
        showToast(err.message, true);
      } finally {
        fwdToggle.disabled = false;
        render();
      }
    }
  });

  // Custom port forward form inside Client Device Card
  document.addEventListener("submit", async (e) => {
    const form = e.target.closest(".js-custom-fwd-form");
    if (!form) return;
    e.preventDefault();
    const peer = form.dataset.peer;
    const remotePort = parseInt(form.elements.remote_port.value, 10);
    const localPort = parseInt(form.elements.local_port.value, 10) || remotePort;
    if (!remotePort) return;
    try {
      await api("POST", "/api/forwards", {
        peer_name: peer,
        local_addr: `127.0.0.1:${localPort}`,
        remote_port: remotePort,
        save: true,
        auto_start: true,
      });
      openCustomFwdPeers.delete(peer);
      showToast(tr("toast_fwd_created", { lport: localPort, peer, rport: remotePort }));
    } catch (err) {
      showToast(err.message, true);
    }
  });
}
