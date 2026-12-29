package store

import (
	"errors"
	"os"
	"testing"
)

// TestCrossProcessRevokeNotOverwritten simulates a long-running process (GUI
// or `serve`) and a one-off CLI process sharing one state.json: a revoke made
// by the CLI must survive later writes from the long-running process.
func TestCrossProcessRevokeNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	gui, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gui.UpsertPeer(Peer{Name: "laptop", NodePublicKey: newPubKey(t), Policy: DefaultPeerPolicy()}); err != nil {
		t.Fatal(err)
	}

	cli, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.RemovePeer("laptop"); err != nil {
		t.Fatal(err)
	}

	// The GUI never called ReloadIfChanged; its next unrelated write must not
	// resurrect the revoked peer.
	if err := gui.UpdateSettings(func(s *Settings) { s.EnableExitNode = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := gui.FindPeer("laptop"); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("revoked peer resurrected in writer process: err=%v", err)
	}

	fresh, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.FindPeer("laptop"); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("revoked peer resurrected on disk: err=%v", err)
	}
	if !fresh.Snapshot().Settings.EnableExitNode {
		t.Fatal("settings change from writer process was lost")
	}
}

// TestReloadDetectsSameMtimeChange ensures change detection does not depend
// on file modification times (coarse on some filesystems).
func TestReloadDetectsSameMtimeChange(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(a.Path())
	if err != nil {
		t.Fatal(err)
	}
	gen := a.Generation()
	if err := b.UpdateSettings(func(s *Settings) { s.AllowRemoteControl = true }); err != nil {
		t.Fatal(err)
	}
	// Force identical mtime to emulate a coarse-timestamp filesystem.
	if err := os.Chtimes(a.Path(), fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	changed, err := a.ReloadIfChanged()
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !a.Snapshot().Settings.AllowRemoteControl {
		t.Fatal("external change not detected")
	}
	if a.Generation() == gen {
		t.Fatal("generation not bumped on reload")
	}
	if changed, _ := a.ReloadIfChanged(); changed {
		t.Fatal("unchanged file reported as changed")
	}
}

func TestRemoveMissingDoesNotError(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RemoveService("nope"); ok || err != nil {
		t.Fatalf("RemoveService missing = %v, %v", ok, err)
	}
	if ok, err := st.RemoveSavedForward("nope"); ok || err != nil {
		t.Fatalf("RemoveSavedForward missing = %v, %v", ok, err)
	}
}
