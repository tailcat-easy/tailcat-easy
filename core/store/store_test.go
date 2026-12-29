package store

import (
	"path/filepath"
	"testing"
	"time"

	"tailscale.com/types/key"
)

func newPubKey(t *testing.T) string {
	t.Helper()
	b, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOpenPersistenceAndIdentity(t *testing.T) {
	dir := t.TempDir()

	st1, err := Open(dir)
	if err != nil {
		t.Fatalf("Open 1: %v", err)
	}
	snap1 := st1.Snapshot()
	if snap1.Identity.NodePrivate == "" || snap1.Identity.PresharedKey == "" {
		t.Fatal("expected generated identity keys")
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("Open 2: %v", err)
	}
	snap2 := st2.Snapshot()
	if snap1.Identity.NodePublic != snap2.Identity.NodePublic {
		t.Fatalf("public key changed across reopen: %s vs %s", snap1.Identity.NodePublic, snap2.Identity.NodePublic)
	}
	if snap1.Identity.PresharedKey != snap2.Identity.PresharedKey {
		t.Fatal("preshared key changed across reopen")
	}
}

func TestMultiPeerUpsertDedupeAndReload(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	pubA := newPubKey(t)
	pubB := newPubKey(t)
	pubC := newPubKey(t)

	pA, err := st.UpsertPeer(Peer{
		Name:          "pixel-8",
		Platform:      "android",
		NodePublicKey: pubA,
		TailcatAddr:   "tcADDR_A",
		Policy:        DefaultPeerPolicy(),
	})
	if err != nil {
		t.Fatalf("upsert A: %v", err)
	}
	if pA.Name != "pixel-8" {
		t.Fatalf("got name %q, want pixel-8", pA.Name)
	}

	// Second distinct peer with same friendly device name should auto-suffix.
	pB, err := st.UpsertPeer(Peer{
		Name:          "pixel-8",
		Platform:      "android",
		NodePublicKey: pubB,
		TailcatAddr:   "tcADDR_B",
		Policy:        DefaultPeerPolicy(),
	})
	if err != nil {
		t.Fatalf("upsert B: %v", err)
	}
	if pB.Name != "pixel-8-2" {
		t.Fatalf("got name %q, want pixel-8-2", pB.Name)
	}

	// Third peer (Linux server).
	pC, err := st.UpsertPeer(Peer{
		Name:          "home-linux",
		Platform:      "linux",
		NodePublicKey: pubC,
		TailcatAddr:   "tcADDR_C",
		Policy:        DefaultPeerPolicy(),
	})
	if err != nil {
		t.Fatalf("upsert C: %v", err)
	}
	if len(st.ListPeers()) != 3 {
		t.Fatalf("got %d peers, want 3", len(st.ListPeers()))
	}

	// Re-pairing peer A updates its TailcatAddr without creating a 4th peer.
	pA2, err := st.UpsertPeer(Peer{
		Name:          "pixel-8-renamed-remotely",
		Platform:      "android",
		NodePublicKey: pubA,
		TailcatAddr:   "tcADDR_A_UPDATED",
		Policy:        DefaultPeerPolicy(),
	})
	if err != nil {
		t.Fatalf("re-upsert A: %v", err)
	}
	if len(st.ListPeers()) != 3 {
		t.Fatalf("re-pair created duplicate peer: count=%d", len(st.ListPeers()))
	}
	if pA2.TailcatAddr != "tcADDR_A_UPDATED" || pA2.Name != "pixel-8" {
		t.Fatalf("unexpected updated peer A: %+v", pA2)
	}

	// Simulate another process updating state.json on disk and check ReloadIfChanged.
	otherProc, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	if _, err := otherProc.RemovePeer(pC.Name); err != nil {
		t.Fatal(err)
	}
	reloaded, err := st.ReloadIfChanged()
	if err != nil {
		t.Fatalf("ReloadIfChanged: %v", err)
	}
	if !reloaded {
		t.Fatal("expected ReloadIfChanged to detect external modification")
	}
	if len(st.ListPeers()) != 2 {
		t.Fatalf("expected 2 peers after reload, got %d", len(st.ListPeers()))
	}
	if st.Path() != filepath.Join(dir, "state.json") {
		t.Fatalf("unexpected store path: %s", st.Path())
	}
}

func TestNormalizeLanguageAndPersistence(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"", "", true},
		{"auto", "", true},
		{" AUTO ", "", true},
		{"en", "en", true},
		{"en-US", "en", true},
		{"en_GB", "en", true},
		{"zh-TW", "zh-TW", true},
		{"zh_tw", "zh-TW", true},
		{"zh-HK", "zh-TW", true},
		{"zh-Hant", "zh-TW", true},
		{"zh-Hant-TW", "zh-TW", true},
		{"zh-CN", "zh-CN", true},
		{"zh_cn", "zh-CN", true},
		{"zh-SG", "zh-CN", true},
		{"zh-Hans", "zh-CN", true},
		{"zh", "zh-CN", true},
		{"fr-FR", "", false},
		{"invalid", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeLanguage(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeLanguage(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateSettings(func(s *Settings) {
		s.Language = "zh-CN"
	}); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.Snapshot().Settings.Language; got != "zh-CN" {
		t.Fatalf("expected persisted language zh-CN, got %q", got)
	}
}
