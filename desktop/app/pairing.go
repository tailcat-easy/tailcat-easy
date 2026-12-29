package app

import (
	"context"
	"errors"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
)

// StartHostPairing starts an asynchronous Wormhole short-code pairing session,
// blocks briefly until the short code ("12-483920") is allocated, and returns
// the session containing the code and SVG QR while continuing to wait for the
// remote peer in the background.
func (c *Controller) StartHostPairing(opts node.PairOptions, timeout time.Duration) (PairingSession, error) {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}

	ctx, cancel := context.WithTimeout(c.closeCtx, timeout)
	c.mu.Lock()
	if err := c.closeCtx.Err(); err != nil {
		c.mu.Unlock()
		cancel()
		return PairingSession{}, err
	}
	prevCancel := c.pairingState.cancelFunc
	c.pairingGen++
	gen := c.pairingGen
	c.pairingState = PairingSession{
		Status:             "allocating",
		GrantRemoteControl: opts.GrantRemoteControl,
		UpdatedAt:          time.Now().Format("15:04:05"),
		cancelFunc:         cancel,
	}
	c.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}

	codeReady := make(chan string, 1)
	errEarly := make(chan error, 1)

	opts.OnCode = func(code string) {
		qrSVG := encodeQRSVG(code)
		c.mu.Lock()
		if c.pairingGen != gen {
			c.mu.Unlock()
			return
		}
		c.pairingState.Status = "waiting"
		c.pairingState.Code = code
		c.pairingState.QRSVG = qrSVG
		c.pairingState.UpdatedAt = time.Now().Format("15:04:05")
		c.mu.Unlock()
		c.appendLog("pairing code ready: %s (waiting for peer)", code)
		select {
		case codeReady <- code:
		default:
		}
	}

	go func() {
		defer cancel()
		out, err := c.node.PairHost(ctx, opts)
		c.mu.Lock()
		if c.pairingGen != gen {
			c.mu.Unlock()
			if err != nil {
				select {
				case errEarly <- err:
				default:
				}
			}
			return
		}
		if err != nil {
			status := "error"
			if errors.Is(err, context.Canceled) {
				status = "canceled"
			}
			c.pairingState.Status = status
			c.pairingState.Error = err.Error()
			c.pairingState.UpdatedAt = time.Now().Format("15:04:05")
			c.pairingState.cancelFunc = nil
			c.mu.Unlock()
			select {
			case errEarly <- err:
			default:
			}
			c.appendLog("pairing ended (%s): %v", status, err)
			return
		}
		c.pairingState.Status = "paired"
		c.pairingState.Peer = out.Peer
		c.pairingState.Verifier = out.Verifier
		c.pairingState.Error = ""
		c.pairingState.UpdatedAt = time.Now().Format("15:04:05")
		c.pairingState.cancelFunc = nil
		c.mu.Unlock()
		c.appendLog("paired with %s (%s)", out.Peer.Name, out.Peer.Platform)
		go c.notifyTray()
	}()

	select {
	case <-codeReady:
		c.mu.Lock()
		st := c.pairingState
		st.cancelFunc = nil
		c.mu.Unlock()
		return st, nil
	case err := <-errEarly:
		return PairingSession{}, err
	case <-time.After(20 * time.Second):
		c.mu.Lock()
		if c.pairingGen == gen {
			c.pairingGen++
			c.pairingState.Status = "error"
			c.pairingState.Error = "timed out requesting pairing code from rendezvous server"
			c.pairingState.UpdatedAt = time.Now().Format("15:04:05")
			c.pairingState.cancelFunc = nil
		}
		c.mu.Unlock()
		cancel()
		return PairingSession{}, errors.New("timed out requesting pairing code from rendezvous server")
	}
}

// CancelHostPairing aborts any active waiting pairing session.
func (c *Controller) CancelHostPairing() {
	c.mu.Lock()
	cancel := c.pairingState.cancelFunc
	if cancel != nil {
		c.pairingGen++
		c.pairingState.Status = "canceled"
		c.pairingState.cancelFunc = nil
		c.pairingState.UpdatedAt = time.Now().Format("15:04:05")
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// JoinPairing joins a peer's short code ("12-483920") and stores it in the
// multi-peer registry.
func (c *Controller) JoinPairing(ctx context.Context, code string, opts node.PairOptions) (*node.PairOutcome, error) {
	out, err := c.node.PairJoin(ctx, code, opts)
	if err != nil {
		c.appendLog("join pairing %s failed: %v", code, err)
		return nil, err
	}
	c.appendLog("joined and paired with %s (%s)", out.Peer.Name, out.Peer.Platform)
	c.notifyTray()
	return out, nil
}
