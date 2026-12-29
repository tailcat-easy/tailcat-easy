package app

import (
	"github.com/tailcat-easy/tailcat-easy/core/store"
)

// HasAppLock reports whether a numeric UI launch PIN is currently configured.
// Note that App Lock only protects opening the UI and never prevents
// background Server/Client services from starting automatically on boot.
func (c *Controller) HasAppLock() bool {
	_, _ = c.node.Store().ReloadIfChanged()
	return c.node.Store().Snapshot().Settings.AppPinHash != ""
}

// LockMeta returns non-sensitive UI metadata needed to render the PIN lock
// screen before unlocking.
func (c *Controller) LockMeta() (enabled bool, language string, deviceName string) {
	_, _ = c.node.Store().ReloadIfChanged()
	snap := c.node.Store().Snapshot()
	return snap.Settings.AppPinHash != "", snap.Settings.Language, snap.Identity.DeviceName
}

// VerifyAppPIN checks candidate pin against the persisted App Lock hash.
func (c *Controller) VerifyAppPIN(pin string) bool {
	_, _ = c.node.Store().ReloadIfChanged()
	hash := c.node.Store().Snapshot().Settings.AppPinHash
	if hash == "" {
		return true
	}
	return store.VerifyAppPIN(hash, pin)
}

// SetAppPIN sets, changes, or clears (when newPIN == "") the numeric UI PIN.
// Changing or clearing an existing PIN requires a valid currentPIN.
func (c *Controller) SetAppPIN(currentPIN, newPIN string) error {
	_, _ = c.node.Store().ReloadIfChanged()
	existingHash := c.node.Store().Snapshot().Settings.AppPinHash
	if existingHash != "" {
		if currentPIN == "" {
			return ErrAppPINRequired
		}
		if !store.VerifyAppPIN(existingHash, currentPIN) {
			return ErrAppPINIncorrect
		}
	}

	if newPIN == "" {
		if err := c.node.Store().UpdateSettings(func(s *store.Settings) {
			s.AppPinHash = ""
		}); err != nil {
			return err
		}
		c.appendLog("app passcode lock disabled")
		return nil
	}

	nextHash, err := store.HashAppPIN(newPIN)
	if err != nil {
		return err
	}
	if err := c.node.Store().UpdateSettings(func(s *store.Settings) {
		s.AppPinHash = nextHash
	}); err != nil {
		return err
	}
	if existingHash == "" {
		c.appendLog("app passcode lock enabled")
	} else {
		c.appendLog("app passcode lock updated")
	}
	return nil
}
