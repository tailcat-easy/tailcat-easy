//go:build !android

package app

import (
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/internal/rendezvousservertest"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/logger"
)

func TestStartHostPairingGenerationPreventsClobber(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]
	if region == nil {
		t.Fatal("missing DERP test region")
	}

	ctrl, err := NewController(Options{
		ConfigDir:     t.TempDir(),
		RendezvousURL: rs.WebSocketURL(),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	ctrl.node = node.New(ctrl.node.Store(), node.Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          ctrl.appendLog,
	})

	sess1, err := ctrl.StartHostPairing(node.PairOptions{AdvertiseServerAddr: true}, 2*time.Minute)
	if err != nil {
		t.Fatalf("StartHostPairing #1: %v", err)
	}
	sess2, err := ctrl.StartHostPairing(node.PairOptions{AdvertiseServerAddr: true}, 2*time.Minute)
	if err != nil {
		t.Fatalf("StartHostPairing #2: %v", err)
	}
	if sess1.Code == "" || sess2.Code == "" || sess1.Code == sess2.Code {
		t.Fatalf("expected distinct pairing codes, got %q and %q", sess1.Code, sess2.Code)
	}

	// Give the canceled session #1 goroutine time to unwind; it must not clobber session #2.
	time.Sleep(150 * time.Millisecond)

	ctrl.mu.Lock()
	cur := ctrl.pairingState
	hasCancel := cur.cancelFunc != nil
	ctrl.mu.Unlock()

	if cur.Status != "waiting" || cur.Code != sess2.Code {
		t.Fatalf("session #1 clobbered session #2: got status=%q code=%q, want waiting/%q", cur.Status, cur.Code, sess2.Code)
	}
	if !hasCancel {
		t.Fatal("session #2 cancelFunc was cleared by canceled session #1")
	}

	ctrl.CancelHostPairing()
	if st := ctrl.SnapshotState().Pairing; st.Status != "canceled" {
		t.Fatalf("expected canceled after CancelHostPairing, got %q", st.Status)
	}
}
