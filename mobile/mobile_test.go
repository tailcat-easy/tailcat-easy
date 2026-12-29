package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
)

func TestMobileEngineLifecycle(t *testing.T) {
	eng, err := NewEngine(t.TempDir(), "pixel-8", "android")
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	if err := eng.SetExitNodeEnabled(true); err != nil {
		t.Fatalf("SetExitNodeEnabled: %v", err)
	}
	if err := eng.UpsertService("termux-ssh", 8022, "127.0.0.1:8022", "tcp", true); err != nil {
		t.Fatalf("UpsertService: %v", err)
	}

	svcsJSON, err := eng.ListServicesJSON()
	if err != nil {
		t.Fatalf("ListServicesJSON: %v", err)
	}
	var svcs []map[string]any
	if err := json.Unmarshal([]byte(svcsJSON), &svcs); err != nil || len(svcs) != 1 {
		t.Fatalf("unexpected services JSON: %s (%v)", svcsJSON, err)
	}

	if eng.ForceDERP() {
		t.Fatalf("expected ForceDERP to be opt-in (false by default)")
	}
	if err := eng.SetForceDERP(true); err != nil {
		t.Fatalf("SetForceDERP(true): %v", err)
	}
	if !eng.ForceDERP() {
		t.Fatalf("expected ForceDERP=true after SetForceDERP(true)")
	}

	statusJSON, err := eng.StatusJSON()
	if err != nil {
		t.Fatalf("StatusJSON: %v", err)
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(statusJSON), &status); err != nil {
		t.Fatalf("parse status JSON: %v", err)
	}
	if status["device_name"] != "pixel-8" || status["exit_node_active"] != true || status["force_derp"] != true {
		t.Fatalf("unexpected status: %v", status)
	}

	if err := eng.SetForceDERP(false); err != nil {
		t.Fatalf("SetForceDERP(false): %v", err)
	}
}

func TestProxyShutdownIsFinal(t *testing.T) {
	e, err := NewEngine(t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.StartSOCKS5("127.0.0.1:0", "", false); err != nil {
		t.Fatal(err)
	}
	e.StopClientProxies()
	if _, err = e.StartSOCKS5("127.0.0.1:0", "", false); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e.StopClientProxies()
	if _, err = e.StartSOCKS5("127.0.0.1:0", "", false); err == nil {
		t.Fatal("proxy restarted after Close")
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMobileLocalhostSOCKS5AndClosedDERPGuards(t *testing.T) {
	e, err := NewEngine(t.TempDir(), "phone", "android")
	if err != nil {
		t.Fatal(err)
	}

	// Pick a free port on localhost and test repeated StartSOCKS5("localhost:<port>").
	probe, err := net.Listen("tcp", "localhost:0")
	if err == nil {
		_, port, splitErr := net.SplitHostPort(probe.Addr().String())
		_ = probe.Close()
		if splitErr == nil {
			addr1, err := e.StartSOCKS5("localhost:"+port, "", false)
			if err != nil {
				t.Fatalf("first StartSOCKS5(localhost:%s): %v", port, err)
			}
			addr2, err := e.StartSOCKS5("localhost:"+port, "", true)
			if err != nil {
				t.Fatalf("second StartSOCKS5(localhost:%s): %v", port, err)
			}
			if addr1 != addr2 {
				t.Fatalf("expected same bound address, got %q vs %q", addr1, addr2)
			}
		}
	}

	// Negative MTU must be rejected.
	if err := e.StartExitVPN("missing", 0, -1); err == nil {
		t.Fatal("expected error for negative MTU")
	}

	// Restrictive policy toggles must succeed cleanly and invoke EnforcePolicy without panicking.
	if err := e.SetExitNodeEnabled(false); err != nil {
		t.Fatal(err)
	}
	if err := e.SetRemoteControlEnabled(false); err != nil {
		t.Fatal(err)
	}
	if err := e.SetRestrictPorts(true); err != nil {
		t.Fatal(err)
	}
	if err := e.UpsertService("ssh", 22, "127.0.0.1:22", "tcp", false); err != nil {
		t.Fatal(err)
	}
	if removed, err := e.RemoveService("22/tcp"); err != nil || !removed {
		t.Fatalf("RemoveService(22/tcp) = (%v, %v), want (true, nil)", removed, err)
	}

	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	// Post-Close DERP configuration calls must fail with context.Canceled and not mutate state.
	if err := e.ConfigureCustomDERP("derp.example.com:8443", 3478, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("ConfigureCustomDERP after Close = %v, want context.Canceled", err)
	}
	if err := e.SetForceDERP(true); !errors.Is(err, context.Canceled) {
		t.Fatalf("SetForceDERP after Close = %v, want context.Canceled", err)
	}
	if e.ForceDERP() {
		t.Fatal("SetForceDERP after Close mutated store")
	}
}
