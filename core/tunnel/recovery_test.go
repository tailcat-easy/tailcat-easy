package tunnel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailscale/tailcat"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

type fakePeerClient struct {
	id         int
	dialTCPFn  func(ctx context.Context, port uint16) (net.Conn, error)
	pingFn     func(ctx context.Context) (tailcat.PingResult, error)
	discoFn    func(ctx context.Context) (*ipnstate.PingResult, error)
	region     *tailcfg.DERPRegion
	onClose    func()
	closed     atomic.Bool
	closeCount atomic.Int32
	dialCount  atomic.Int32
	discoCount atomic.Int32
}

func (f *fakePeerClient) DialTCPPort(ctx context.Context, port uint16) (net.Conn, error) {
	f.dialCount.Add(1)
	if f.dialTCPFn != nil {
		return f.dialTCPFn(ctx, port)
	}
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, nil
}

func (f *fakePeerClient) DialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	return f.DialTCPPort(ctx, ap.Port())
}

func (f *fakePeerClient) DialUDPPort(ctx context.Context, port uint16) (tailcat.ConnPacketConn, error) {
	return nil, errors.New("not implemented")
}

func (f *fakePeerClient) DialUDP(ctx context.Context, ap netip.AddrPort) (tailcat.ConnPacketConn, error) {
	return nil, errors.New("not implemented")
}

func (f *fakePeerClient) Ping(ctx context.Context) (tailcat.PingResult, error) {
	if f.pingFn != nil {
		return f.pingFn(ctx)
	}
	return tailcat.PingResult{Latency: 100 * time.Millisecond}, nil
}

func (f *fakePeerClient) DiscoPing(ctx context.Context) (*ipnstate.PingResult, error) {
	f.discoCount.Add(1)
	if f.discoFn != nil {
		return f.discoFn(ctx)
	}
	return &ipnstate.PingResult{DERPRegionCode: "tok", LatencySeconds: 0.1}, nil
}

func (f *fakePeerClient) DERPRegion() *tailcfg.DERPRegion {
	return f.region
}

func (f *fakePeerClient) Close() error {
	f.closed.Store(true)
	f.closeCount.Add(1)
	if f.onClose != nil {
		f.onClose()
	}
	return nil
}

func setupRecoveryManager(t *testing.T, factory func(idx int) *fakePeerClient) (*ClientManager, string) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addr, err := EnsurePersistentAddr(context.Background(), st, ServerOptions{Region: testDERPRegion()})
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestPeer(t, "p2p-pc", string(addr), true)
	if _, err := st.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}

	var seq atomic.Int32
	mgr := NewClientManager(st, ClientOptions{Logf: func(string, ...any) {}})
	mgr.dialAttemptTimeout = 60 * time.Millisecond
	mgr.dialRetryTimeout = 80 * time.Millisecond
	mgr.probeTimeout = 50 * time.Millisecond
	mgr.resetCooldown = 5 * time.Millisecond
	mgr.discoPingTimeout = 50 * time.Millisecond
	mgr.newClient = func(server tailcat.Addr, priv key.NodePrivate, derpURL string) peerClient {
		n := int(seq.Add(1))
		return factory(n)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr, peer.NodePublicKey
}

func TestDialResilientResetsDeadClientBeforeCreatingReplacement(t *testing.T) {
	var eventsMu sync.Mutex
	var events []string
	record := func(e string) {
		eventsMu.Lock()
		events = append(events, e)
		eventsMu.Unlock()
	}

	var c1, c2 *fakePeerClient
	mgr, peerKey := setupRecoveryManager(t, func(idx int) *fakePeerClient {
		record("create-" + string(rune('0'+idx)))
		if idx == 1 {
			c1 = &fakePeerClient{
				id: 1,
				dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
					return nil, context.DeadlineExceeded
				},
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					return nil, context.DeadlineExceeded
				},
				onClose: func() { record("close-1") },
			}
			return c1
		}
		c2 = &fakePeerClient{
			id: 2,
			dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
				a, b := net.Pipe()
				_ = b.Close()
				return a, nil
			},
		}
		return c2
	})

	conn, err := mgr.dialTCPPort(context.Background(), peerKey, 8080)
	if err != nil {
		t.Fatalf("dialTCPPort should recover on fresh client, got: %v", err)
	}
	_ = conn.Close()

	if c1 == nil || !c1.closed.Load() {
		t.Fatal("expected stale client 1 to be closed")
	}
	if c2 == nil || c2.dialCount.Load() != 1 {
		t.Fatalf("expected replacement client 2 to dial once, got c2=%v", c2)
	}
	// Guarantee old client closed BEFORE replacement client was created (prevents DERP NodeKey collision).
	eventsMu.Lock()
	gotEvents := append([]string(nil), events...)
	eventsMu.Unlock()
	want := []string{"create-1", "close-1", "create-2"}
	if len(gotEvents) != len(want) || gotEvents[0] != want[0] || gotEvents[1] != want[1] || gotEvents[2] != want[2] {
		t.Fatalf("event order = %v, want %v", gotEvents, want)
	}
}

func TestDialResilientRetriesWithoutResetWhenProbePasses(t *testing.T) {
	var created atomic.Int32
	var c1 *fakePeerClient
	mgr, peerKey := setupRecoveryManager(t, func(idx int) *fakePeerClient {
		created.Add(1)
		c1 = &fakePeerClient{
			id: idx,
			dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
				if c1.dialCount.Load() == 1 {
					return nil, context.DeadlineExceeded
				}
				a, b := net.Pipe()
				_ = b.Close()
				return a, nil
			},
			discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
				return &ipnstate.PingResult{DERPRegionCode: "tok", LatencySeconds: 0.2}, nil
			},
		}
		return c1
	})

	conn, err := mgr.dialTCPPort(context.Background(), peerKey, 8080)
	if err != nil {
		t.Fatalf("dialTCPPort should retry on same healthy client, got: %v", err)
	}
	_ = conn.Close()

	if created.Load() != 1 {
		t.Fatalf("created %d clients, want 1 (must not kill healthy client when probe passes)", created.Load())
	}
	if c1.closed.Load() {
		t.Fatal("healthy client must not be closed on transient single timeout")
	}
	if c1.dialCount.Load() != 2 {
		t.Fatalf("dialCount = %d, want 2", c1.dialCount.Load())
	}
}

func TestDialResilientResetsAfterTwoConsecutiveTimeoutsEvenIfProbePasses(t *testing.T) {
	var created atomic.Int32
	var c1, c2 *fakePeerClient
	mgr, peerKey := setupRecoveryManager(t, func(idx int) *fakePeerClient {
		created.Add(1)
		if idx == 1 {
			c1 = &fakePeerClient{
				id: 1,
				dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
					return nil, context.DeadlineExceeded
				},
				// Simulate WG session desync where disco over DERP still answers.
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					return &ipnstate.PingResult{DERPRegionCode: "tok", LatencySeconds: 0.2}, nil
				},
			}
			return c1
		}
		c2 = &fakePeerClient{
			id: 2,
			dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
				a, b := net.Pipe()
				_ = b.Close()
				return a, nil
			},
		}
		return c2
	})

	conn, err := mgr.dialTCPPort(context.Background(), peerKey, 8080)
	if err != nil {
		t.Fatalf("dialTCPPort should reset after 2 consecutive timeouts, got: %v", err)
	}
	_ = conn.Close()

	if created.Load() != 2 || !c1.closed.Load() || c2.dialCount.Load() != 1 {
		t.Fatalf("unexpected recovery state: created=%d c1Closed=%v c2Dials=%d",
			created.Load(), c1.closed.Load(), c2.dialCount.Load())
	}
}

func TestDialResilientDoesNotResetOnConnectionRefused(t *testing.T) {
	var c1 *fakePeerClient
	mgr, peerKey := setupRecoveryManager(t, func(idx int) *fakePeerClient {
		c1 = &fakePeerClient{
			id: idx,
			dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
				return nil, syscall.ECONNREFUSED
			},
		}
		return c1
	})

	if _, err := mgr.dialTCPPort(context.Background(), peerKey, 9999); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("expected ECONNREFUSED, got %v", err)
	}
	if c1.dialCount.Load() != 1 || c1.discoCount.Load() != 0 || c1.closed.Load() {
		t.Fatalf("connection refused must not probe or reset: dials=%d disco=%d closed=%v",
			c1.dialCount.Load(), c1.discoCount.Load(), c1.closed.Load())
	}
}

func TestDialResilientConcurrentFailuresCoalesceSingleReset(t *testing.T) {
	var created atomic.Int32
	var c1 *fakePeerClient
	mgr, peerKey := setupRecoveryManager(t, func(idx int) *fakePeerClient {
		created.Add(1)
		if idx == 1 {
			c1 = &fakePeerClient{
				id: 1,
				dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
					return nil, context.DeadlineExceeded
				},
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					return nil, context.DeadlineExceeded
				},
			}
			return c1
		}
		return &fakePeerClient{
			id: idx,
			dialTCPFn: func(ctx context.Context, port uint16) (net.Conn, error) {
				a, b := net.Pipe()
				_ = b.Close()
				return a, nil
			},
		}
	})

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := mgr.dialTCPPort(context.Background(), peerKey, 8080)
			if err != nil {
				errs <- err
				return
			}
			_ = conn.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent dial failed: %v", err)
	}
	if created.Load() != 2 {
		t.Fatalf("created %d clients across %d concurrent failures, want 2 (1 initial + 1 shared replacement)", created.Load(), workers)
	}
	if c1.closeCount.Load() != 1 {
		t.Fatalf("c1 closed %d times, want 1", c1.closeCount.Load())
	}
}

func TestPingPeerRetriesDiscoResolvesRelayHostAndRecoversCachedClient(t *testing.T) {
	embeddedRegion := &tailcfg.DERPRegion{
		RegionID:   1,
		RegionCode: "1",
		Nodes:      []*tailcfg.DERPNode{{HostName: "derp303b.tailscale.com"}},
	}

	t.Run("disco retry and hostname fallback", func(t *testing.T) {
		var fc *fakePeerClient
		mgr, _ := setupRecoveryManager(t, func(idx int) *fakePeerClient {
			fc = &fakePeerClient{
				id:     idx,
				region: embeddedRegion,
				pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
					return tailcat.PingResult{Latency: 850 * time.Millisecond}, nil
				},
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					if fc.discoCount.Load() == 1 {
						return nil, context.DeadlineExceeded
					}
					return &ipnstate.PingResult{DERPRegionID: 1, DERPRegionCode: "1", LatencySeconds: 0.42}, nil
				},
			}
			return fc
		})

		info, err := mgr.PingPeer(context.Background(), "p2p-pc")
		if err != nil {
			t.Fatalf("PingPeer: %v", err)
		}
		if info.RelayCode != "derp303b.tailscale.com" {
			t.Fatalf("RelayCode = %q, want derp303b.tailscale.com", info.RelayCode)
		}
		if info.DiscoErr != "" || info.DiscoRTT != 420*time.Millisecond {
			t.Fatalf("unexpected disco result: rtt=%v err=%q", info.DiscoRTT, info.DiscoErr)
		}
	})

	t.Run("disco failure keeps relay hostname and records error", func(t *testing.T) {
		mgr, _ := setupRecoveryManager(t, func(idx int) *fakePeerClient {
			return &fakePeerClient{
				id:     idx,
				region: embeddedRegion,
				pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
					return tailcat.PingResult{Latency: 900 * time.Millisecond}, nil
				},
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					return nil, errors.New("disco timeout")
				},
			}
		})

		info, err := mgr.PingPeer(context.Background(), "p2p-pc")
		if err != nil {
			t.Fatalf("PingPeer: %v", err)
		}
		if info.RelayCode != "derp303b.tailscale.com" {
			t.Fatalf("RelayCode = %q, want derp303b.tailscale.com", info.RelayCode)
		}
		if info.DiscoErr == "" {
			t.Fatal("expected non-empty DiscoErr when both DiscoPing attempts fail")
		}
	})

	t.Run("cached client with dead disco resets and recovers", func(t *testing.T) {
		var created atomic.Int32
		mgr, _ := setupRecoveryManager(t, func(idx int) *fakePeerClient {
			created.Add(1)
			if idx == 1 {
				return &fakePeerClient{
					id:     1,
					region: embeddedRegion,
					// Sub-millisecond Ping simulates already-closed meowWait on a reused cached client.
					pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
						return tailcat.PingResult{Latency: 50 * time.Microsecond}, nil
					},
					discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
						return nil, context.DeadlineExceeded
					},
				}
			}
			return &fakePeerClient{
				id:     2,
				region: embeddedRegion,
				pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
					return tailcat.PingResult{Latency: 400 * time.Millisecond}, nil
				},
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					return &ipnstate.PingResult{DERPRegionCode: "tok", LatencySeconds: 0.21}, nil
				},
			}
		})

		info, err := mgr.PingPeer(context.Background(), "p2p-pc")
		if err != nil {
			t.Fatalf("PingPeer cached recovery: %v", err)
		}
		if created.Load() != 2 || info.RelayCode != "tok" || info.DiscoErr != "" {
			t.Fatalf("expected reset to fresh client: created=%d info=%+v", created.Load(), info)
		}
	})
}

func TestPingPeerCachedClientErrorsNotMasked(t *testing.T) {
	t.Run("tight deadline still resets dead cached client and returns error", func(t *testing.T) {
		var created atomic.Int32
		mgr, _ := setupRecoveryManager(t, func(idx int) *fakePeerClient {
			created.Add(1)
			if idx == 1 {
				return &fakePeerClient{
					id: 1,
					pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
						return tailcat.PingResult{Latency: 50 * time.Microsecond}, nil
					},
					discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
						<-ctx.Done()
						return nil, ctx.Err()
					},
				}
			}
			return &fakePeerClient{
				id: 2,
				pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
					return tailcat.PingResult{}, errors.New("server unreachable")
				},
			}
		})
		mgr.probeTimeout = 200 * time.Millisecond

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		if info, err := mgr.PingPeer(ctx, "p2p-pc"); err == nil {
			t.Fatalf("expected error for dead cached peer, got success %+v", info)
		}
		if created.Load() != 2 {
			t.Fatalf("created = %d, want 2 (initial probe should leave budget for reset + fresh Ping)", created.Load())
		}
	})

	t.Run("revoked peer error after reset is propagated", func(t *testing.T) {
		var mgr *ClientManager
		mgr, _ = setupRecoveryManager(t, func(idx int) *fakePeerClient {
			return &fakePeerClient{
				id: idx,
				pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
					return tailcat.PingResult{Latency: 50 * time.Microsecond}, nil
				},
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					// Simulate concurrent peer disable before reset completes.
					_, _ = mgr.store.UpdatePeerPolicy("p2p-pc", func(p *store.PeerPolicy) {
						p.Enabled = false
					})
					return nil, errors.New("disco failed")
				},
			}
		})

		if info, err := mgr.PingPeer(context.Background(), "p2p-pc"); err == nil {
			t.Fatalf("expected disabled peer error to propagate, got success %+v", info)
		}
	})

	t.Run("cooldown blocking reset returns error instead of false success", func(t *testing.T) {
		mgr, peerKey := setupRecoveryManager(t, func(idx int) *fakePeerClient {
			return &fakePeerClient{
				id: idx,
				pingFn: func(ctx context.Context) (tailcat.PingResult, error) {
					return tailcat.PingResult{Latency: 50 * time.Microsecond}, nil
				},
				discoFn: func(ctx context.Context) (*ipnstate.PingResult, error) {
					return nil, errors.New("disco dead")
				},
			}
		})
		mgr.resetCooldown = time.Hour
		slot := mgr.slotForKey(peerKey)
		slot.mu.Lock()
		slot.lastResetAt = time.Now()
		slot.mu.Unlock()

		if info, err := mgr.PingPeer(context.Background(), "p2p-pc"); err == nil {
			t.Fatalf("expected error when cooldown prevents cached client reset, got success %+v", info)
		}
	})
}
