package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailscale/tailcat"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

func testDERPRegion() *tailcfg.DERPRegion {
	return &tailcfg.DERPRegion{
		RegionID:   900,
		RegionCode: "test",
		RegionName: "Test Region",
		Nodes: []*tailcfg.DERPNode{{
			Name:     "900a",
			RegionID: 900,
			HostName: "derp.test.invalid",
			DERPPort: 443,
			STUNOnly: false,
		}},
	}
}

func TestNewServerDefaultsAndStatus(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.SetIdentityMeta("home-lab", "linux"); err != nil {
		t.Fatalf("SetIdentityMeta: %v", err)
	}
	if err := st.UpdateSettings(func(s *store.Settings) {
		s.EnableExitNode = true
		s.AllowRemoteControl = true
		s.ForceDERP = false
	}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	srv := NewServer(st, ServerOptions{ForceDERP: true})
	if srv.Policy() == nil {
		t.Fatal("expected non-nil default Policy")
	}
	if srv.Addr() != "" {
		t.Fatalf("expected empty Addr before Start, got %q", srv.Addr())
	}

	status := srv.Status()
	if status.Running {
		t.Fatal("expected Running=false before Start")
	}
	if status.DeviceName != "home-lab" {
		t.Fatalf("DeviceName = %q, want %q", status.DeviceName, "home-lab")
	}
	if !status.ExitNodeActive || !status.RemoteControlActive || !status.ForceDERP {
		t.Fatalf("unexpected status flags: %+v", status)
	}
	if status.NodePublicKey == "" {
		t.Fatal("expected NodePublicKey to be populated")
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("Close on unstarted server: %v", err)
	}
}

func TestServerCloseTerminatesTrackedSessions(t *testing.T) {
	srv := &Server{logf: func(string, ...any) {}}
	c1, c2 := net.Pipe()
	defer c1.Close()

	peer := key.NewNode().Public()
	untrack := srv.track(peer, func() bool { return true }, c2)
	defer untrack()

	if err := srv.Close(); err != nil {
		t.Fatalf("Server.Close: %v", err)
	}

	_ = c1.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := c1.Read(b[:]); err == nil {
		t.Fatal("expected tracked session to be closed when Server.Close() is called")
	}
}

func TestServerDisconnectPeerClosesOnlyMatchingSessions(t *testing.T) {
	srv := &Server{logf: func(string, ...any) {}}

	if _, err := srv.DisconnectPeer("not-a-valid-key"); err == nil {
		t.Fatal("expected error for invalid node public key")
	}

	peerA := key.NewNode().Public()
	peerB := key.NewNode().Public()

	a1, a2 := net.Pipe()
	defer a1.Close()
	b1, b2 := net.Pipe()
	defer b1.Close()

	untrackA := srv.track(peerA, func() bool { return true }, a2)
	defer untrackA()
	untrackB := srv.track(peerB, func() bool { return true }, b2)
	defer untrackB()

	pubA, err := peerA.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	disconnected, err := srv.DisconnectPeer(string(pubA))
	if err != nil {
		t.Fatalf("DisconnectPeer: %v", err)
	}
	if disconnected {
		t.Fatal("expected false when underlying tailcat.Server is nil")
	}

	// peerA's session must be closed.
	_ = a1.SetReadDeadline(time.Now().Add(time.Second))
	var buf [1]byte
	if _, err := a1.Read(buf[:]); err == nil {
		t.Fatal("expected peerA tracked session to be closed")
	}

	// peerB's session must remain open.
	done := make(chan error, 1)
	go func() {
		_, werr := b2.Write([]byte("ok"))
		done <- werr
	}()
	_ = b1.SetReadDeadline(time.Now().Add(time.Second))
	got := make([]byte, 2)
	if _, err := b1.Read(got); err != nil || string(got) != "ok" {
		t.Fatalf("expected peerB session to remain open, got %q err=%v", string(got), err)
	}
	if werr := <-done; werr != nil {
		t.Fatalf("peerB write: %v", werr)
	}
	_ = b2.Close()
}

func TestServerEnforcePolicyClosesRevokedSessionsOnly(t *testing.T) {
	srv := &Server{logf: func(string, ...any) {}}
	peerA := key.NewNode().Public()
	peerB := key.NewNode().Public()

	a1, a2 := net.Pipe()
	defer a1.Close()
	b1, b2 := net.Pipe()
	defer b1.Close()

	var allowA atomic.Bool
	allowA.Store(true)

	untrackA := srv.track(peerA, allowA.Load, a2)
	defer untrackA()
	untrackB := srv.track(peerB, func() bool { return true }, b2)
	defer untrackB()

	// While both allowed, EnforcePolicy keeps both open.
	srv.EnforcePolicy()

	allowA.Store(false)
	srv.EnforcePolicy()

	_ = a1.SetReadDeadline(time.Now().Add(time.Second))
	var one [1]byte
	if _, err := a1.Read(one[:]); err == nil {
		t.Fatal("expected revoked session to close on EnforcePolicy")
	}

	done := make(chan error, 1)
	go func() {
		_, werr := b2.Write([]byte("hi"))
		done <- werr
	}()
	_ = b1.SetReadDeadline(time.Now().Add(time.Second))
	got := make([]byte, 2)
	if _, err := b1.Read(got); err != nil || string(got) != "hi" {
		t.Fatalf("expected non-revoked session to stay open, got %q err=%v", string(got), err)
	}
	if werr := <-done; werr != nil {
		t.Fatalf("write: %v", werr)
	}
	_ = b2.Close()
}

type stubCloser struct {
	err    error
	closed bool
}

func (s *stubCloser) Close() error {
	s.closed = true
	return s.err
}

func TestMultiCloserJoinsErrors(t *testing.T) {
	err1 := errors.New("close one")
	err2 := errors.New("close two")
	c1 := &stubCloser{err: err1}
	c2 := &stubCloser{}
	c3 := &stubCloser{err: err2}

	err := (multiCloser{nil, c1, c2, c3}).Close()
	if !c1.closed || !c2.closed || !c3.closed {
		t.Fatal("expected every non-nil closer to be closed")
	}
	if !errors.Is(err, err1) || !errors.Is(err, err2) {
		t.Fatalf("expected joined errors, got %v", err)
	}
}

func TestExtractPeerStatuses(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := extractPeerStatuses(nil, st); got != nil {
		t.Fatalf("expected nil for nil status, got %+v", got)
	}
	if got := extractPeerStatuses(&ipnstate.Status{}, st); got != nil {
		t.Fatalf("expected nil for empty peers, got %+v", got)
	}

	knownKey := key.NewNode().Public()
	knownPub, _ := knownKey.MarshalText()
	if _, err := st.UpsertPeer(store.Peer{
		Name:          "pixel-phone",
		Platform:      "android",
		NodePublicKey: string(knownPub),
		Policy:        store.DefaultPeerPolicy(),
	}); err != nil {
		t.Fatal(err)
	}
	unknownKey := key.NewNode().Public()

	ipn := &ipnstate.Status{
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{
			knownKey: {
				PublicKey: knownKey,
				CurAddr:   "203.0.113.5:41641",
				Relay:     "tok",
				Online:    true,
			},
			unknownKey: {
				PublicKey: unknownKey,
				Relay:     "sfo",
				Online:    false,
			},
		},
	}

	statuses := extractPeerStatuses(ipn, st)
	if len(statuses) != 2 {
		t.Fatalf("got %d statuses, want 2", len(statuses))
	}
	byKey := map[string]PeerStatus{}
	for _, ps := range statuses {
		byKey[ps.NodePublicKey] = ps
	}
	kStat := byKey[string(knownPub)]
	if kStat.Name != "pixel-phone" || !kStat.Direct || !kStat.Online || kStat.Relay != "tok" {
		t.Fatalf("unexpected known peer status: %+v", kStat)
	}
	unkPub, _ := unknownKey.MarshalText()
	uStat := byKey[string(unkPub)]
	if uStat.Name != unknownKey.ShortString() || uStat.Direct || uStat.Online || uStat.Relay != "sfo" {
		t.Fatalf("unexpected unknown peer status: %+v", uStat)
	}
}

func TestEnsurePersistentAddr(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Build and persist an address using an explicit DERP region (offline).
	addr, err := EnsurePersistentAddr(context.Background(), st, ServerOptions{
		Region: testDERPRegion(),
	})
	if err != nil {
		t.Fatalf("EnsurePersistentAddr with region: %v", err)
	}
	if addr == "" {
		t.Fatal("expected non-empty TailcatAddr")
	}
	if _, err := tailcat.ParseAddr(addr); err != nil {
		t.Fatalf("ParseAddr(%q): %v", addr, err)
	}

	// Subsequent call without region override must reuse persisted LastAddr offline.
	reused, err := EnsurePersistentAddr(context.Background(), st, ServerOptions{})
	if err != nil {
		t.Fatalf("EnsurePersistentAddr reuse: %v", err)
	}
	if reused != addr {
		t.Fatalf("reused addr = %q, want %q", reused, addr)
	}

	// Invalid CustomDERP setting must surface a clear error.
	if err := st.UpdateSettings(func(s *store.Settings) {
		s.CustomDERP = "://bad-url"
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePersistentAddr(context.Background(), st, ServerOptions{}); err == nil {
		t.Fatal("expected error for invalid CustomDERP setting")
	}
}

func TestTrackRechecksPermissionAfterDial(t *testing.T) {
	srv := &Server{}
	client, backend := net.Pipe()
	defer client.Close()
	defer backend.Close()
	unregister := srv.track(key.NewNode().Public(), func() bool { return false }, backend)
	defer unregister()
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := client.Read(b[:]); err != io.EOF {
		t.Fatalf("backend still connected after permission change: %v", err)
	}
}

func TestServerCloseWaitsForPolicyWatcher(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	srv := &Server{serveCancel: cancel, watchDone: done}
	returned := make(chan error, 1)
	go func() { returned <- srv.Close() }()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("watcher was not canceled")
	}
	select {
	case err := <-returned:
		t.Fatalf("Close returned before watcher finished: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(done)
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not finish")
	}
}

func TestServerDialToTrackTOCTOUAbortsOnPolicyRevokeAndClose(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateSettings(func(s *store.Settings) {
		s.EnableExitNode = true
	}); err != nil {
		t.Fatal(err)
	}
	peerKey := key.NewNode().Public()
	pubTxt, _ := peerKey.MarshalText()
	pol := store.DefaultPeerPolicy()
	pol.AllowExitNode = true
	if _, err := st.UpsertPeer(store.Peer{
		Name:          "client",
		NodePublicKey: string(pubTxt),
		Policy:        pol,
	}); err != nil {
		t.Fatal(err)
	}

	t.Run("policy tighten aborts in-flight exit dial and rejects late upstream", func(t *testing.T) {
		dialStarted := make(chan struct{})
		releaseDial := make(chan struct{})
		var dialCtxCanceled atomic.Bool

		upClient, upRemote := net.Pipe()
		defer upRemote.Close()

		srv := NewServer(st, ServerOptions{Logf: func(string, ...any) {}})
		srv.dialCtxFn = func(ctx context.Context, network, addr string) (net.Conn, error) {
			close(dialStarted)
			<-ctx.Done()
			dialCtxCanceled.Store(true)
			<-releaseDial
			// Simulate a dial that raced and returned an upstream conn right as revocation happened.
			return upClient, nil
		}

		cClient, cServer := net.Pipe()
		defer cClient.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			srv.handleExitTCPForPeer(context.Background(), peerKey, netip.MustParseAddrPort("1.1.1.1:443"), cServer)
		}()

		<-dialStarted
		if _, err := st.UpdatePeerPolicy("client", func(p *store.PeerPolicy) {
			p.AllowExitNode = false
		}); err != nil {
			t.Fatal(err)
		}
		srv.EnforcePolicy()

		// Allow the simulated late dial to return upClient; trackIfAllowed must close it immediately.
		close(releaseDial)

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("handleExitTCPForPeer did not exit after policy revocation")
		}
		if !dialCtxCanceled.Load() {
			t.Fatal("expected in-flight dial context to be canceled by EnforcePolicy")
		}
		_ = upRemote.SetReadDeadline(time.Now().Add(time.Second))
		var b [1]byte
		if _, err := upRemote.Read(b[:]); err == nil {
			t.Fatal("expected late upstream connection to be closed immediately after policy revocation")
		}
	})

	t.Run("server close cancels in-flight service dial", func(t *testing.T) {
		dialStarted := make(chan struct{})
		var dialCanceled atomic.Bool

		srv := NewServer(st, ServerOptions{Logf: func(string, ...any) {}})
		serveCtx, serveCancel := context.WithCancel(context.Background())
		srv.mu.Lock()
		srv.serveCancel = serveCancel
		srv.mu.Unlock()

		srv.dialCtxFn = func(ctx context.Context, network, addr string) (net.Conn, error) {
			close(dialStarted)
			<-ctx.Done()
			dialCanceled.Store(true)
			return nil, ctx.Err()
		}

		cClient, cServer := net.Pipe()
		defer cClient.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			srv.handleServiceTCPForPeer(serveCtx, peerKey, 8080, cServer)
		}()

		<-dialStarted
		if err := srv.Close(); err != nil {
			t.Fatalf("Server.Close: %v", err)
		}

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("handleServiceTCPForPeer did not abort on Server.Close")
		}
		if !dialCanceled.Load() {
			t.Fatal("expected service dial context to be canceled on Server.Close")
		}
	})
}

func TestServerStartDoesNotBlockStatusAndCloseCancelsStart(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, ServerOptions{Logf: func(string, ...any) {}})
	started := make(chan struct{})
	srv.startTSFn = func(ctx context.Context, ts *tailcat.Server) (tailcat.Addr, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}

	startErrCh := make(chan error, 1)
	go func() {
		_, err := srv.Start(context.Background())
		startErrCh <- err
	}()

	<-started

	// Status and Addr must return immediately while Start is blocked.
	statusDone := make(chan ServerStatus, 1)
	go func() { statusDone <- srv.Status() }()
	select {
	case stSnap := <-statusDone:
		if stSnap.Running {
			t.Fatal("expected Running=false while Start is still in flight")
		}
	case <-time.After(time.Second):
		t.Fatal("Server.Status blocked on in-flight Server.Start")
	}
	if addr := srv.Addr(); addr != "" {
		t.Fatalf("Addr() = %q while starting, want empty", addr)
	}

	// Close must cancel the in-flight Start and return promptly.
	closeDone := make(chan error, 1)
	go func() { closeDone <- srv.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Server.Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Server.Close blocked on in-flight Server.Start")
	}
	select {
	case err := <-startErrCh:
		if err == nil {
			t.Fatal("expected Start to fail after Close canceled it")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Server.Start did not return after Close")
	}
	if srv.Status().Running || srv.Addr() != "" {
		t.Fatalf("server remained running/populated after Close: %+v", srv.Status())
	}
}
