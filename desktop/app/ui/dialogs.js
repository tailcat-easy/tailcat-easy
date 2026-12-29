export function createDialogs({ $, tr, showToast, render }) {
  let pendingActionConfirmResolve = null;

  function closeActionConfirm(confirmed = false) {
    const resolve = pendingActionConfirmResolve;
    pendingActionConfirmResolve = null;
    const modal = $("modal-confirm-action");
    if (modal) modal.classList.add("hidden");
    if (resolve) resolve(Boolean(confirmed));
  }

  function openActionConfirm({ title, message, confirmLabel, danger = true }) {
    if (pendingActionConfirmResolve) {
      closeActionConfirm(false);
    }
    const modal = $("modal-confirm-action");
    if (!modal) return Promise.resolve(false);
    $("confirm-action-title").textContent = title || "";
    $("confirm-action-msg").textContent = message || "";
    const acceptBtn = $("btn-accept-confirm-action");
    acceptBtn.textContent = confirmLabel || tr("btn_confirm");
    acceptBtn.className = danger ? "btn-danger-solid" : "btn-primary";
    modal.classList.remove("hidden");
    setTimeout(() => {
      const cancelBtn = $("btn-cancel-confirm-action");
      if (cancelBtn && !modal.classList.contains("hidden")) cancelBtn.focus();
    }, 30);
    return new Promise((resolve) => {
      pendingActionConfirmResolve = resolve;
    });
  }

  // Opt-In Remote Control Warning Confirmation Modal (reused for Master ON & Per-Peer Grant ON)
  let pendingRCConfirm = null;

  const closeRCConfirm = () => {
    pendingRCConfirm = null;
    $("modal-confirm-remote-control").classList.add("hidden");
    render();
  };

  const openRCConfirm = ({ title, lead, note, confirmLabel, onConfirm }) => {
    $("rc-confirm-title").textContent = title;
    $("rc-confirm-lead").textContent = lead;
    $("rc-confirm-note").textContent = note;
    $("btn-accept-rc-confirm").textContent = confirmLabel || tr("rc_confirm_master_btn");
    pendingRCConfirm = onConfirm;
    $("modal-confirm-remote-control").classList.remove("hidden");
  };

  function bindDialogs() {
    $("btn-close-rc-confirm").addEventListener("click", closeRCConfirm);
    $("btn-cancel-rc-confirm").addEventListener("click", closeRCConfirm);
    $("btn-accept-rc-confirm").addEventListener("click", async () => {
      const fn = pendingRCConfirm;
      const btn = $("btn-accept-rc-confirm");
      btn.disabled = true;
      try {
        if (fn) await fn();
        pendingRCConfirm = null;
        $("modal-confirm-remote-control").classList.add("hidden");
      } catch (err) {
        showToast(err.message, true);
      } finally {
        btn.disabled = false;
        render();
      }
    });

    $("btn-close-confirm-action").addEventListener("click", () => closeActionConfirm(false));
    $("btn-cancel-confirm-action").addEventListener("click", () => closeActionConfirm(false));
    $("btn-accept-confirm-action").addEventListener("click", () => closeActionConfirm(true));
  }

  return { bindDialogs, closeActionConfirm, openActionConfirm, closeRCConfirm, openRCConfirm };
}
