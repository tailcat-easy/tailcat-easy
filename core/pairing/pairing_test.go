package pairing

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/internal/rendezvousservertest"
)

var numericCodeRe = regexp.MustCompile(`^\d+-\d{6}$`)

func TestBidirectionalPairingSuccess(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	defer rs.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostPayload := Payload{
		DeviceName:    "pixel-8",
		Platform:      "android",
		NodePublicKey: "nodekey:1111111111111111111111111111111111111111111111111111111111111111",
		TailcatAddr:   "tcEXAMPLE_PIXEL_ADDR",
		Capabilities:  []string{"port_forward", "exit_node"},
		Services: []store.ServiceHint{
			{Name: "termux-ssh", ListenPort: 8022, Protocol: "tcp"},
		},
	}
	joinPayload := Payload{
		DeviceName:    "dev-laptop",
		Platform:      "linux",
		NodePublicKey: "nodekey:2222222222222222222222222222222222222222222222222222222222222222",
		Capabilities:  []string{"port_forward"},
	}

	codeCh := make(chan string, 1)
	hostDone := make(chan struct {
		res *Result
		err error
	}, 1)

	go func() {
		res, err := Host(ctx, hostPayload, Options{
			RendezvousURL: rs.WebSocketURL(),
			OnCode: func(code string) {
				codeCh <- code
			},
		})
		hostDone <- struct {
			res *Result
			err error
		}{res, err}
	}()

	var code string
	select {
	case code = <-codeCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for pairing code")
	}

	if !numericCodeRe.MatchString(code) {
		t.Fatalf("unexpected pairing code format %q, expected e.g. 12-483920", code)
	}

	// Verify spaces in user-entered code are normalized smoothly.
	spacedCode := " " + code[:len(code)-3] + " " + code[len(code)-3:] + " "
	joinRes, err := Join(ctx, spacedCode, joinPayload, Options{
		RendezvousURL: rs.WebSocketURL(),
	})
	if err != nil {
		t.Fatalf("Join failed: %v", err)
	}

	hOut := <-hostDone
	if hOut.err != nil {
		t.Fatalf("Host failed: %v", hOut.err)
	}

	if joinRes.Verifier == "" || joinRes.Verifier != hOut.res.Verifier {
		t.Fatalf("verifier mismatch: host=%q join=%q", hOut.res.Verifier, joinRes.Verifier)
	}
	if joinRes.RemotePeer.TailcatAddr != hostPayload.TailcatAddr {
		t.Fatalf("join got addr %q, want %q", joinRes.RemotePeer.TailcatAddr, hostPayload.TailcatAddr)
	}
	if joinRes.RemotePeer.DeviceName != "pixel-8" || len(joinRes.RemotePeer.Services) != 1 {
		t.Fatalf("unexpected host payload received by joiner: %+v", joinRes.RemotePeer)
	}
	if hOut.res.RemotePeer.NodePublicKey != joinPayload.NodePublicKey || hOut.res.RemotePeer.DeviceName != "dev-laptop" {
		t.Fatalf("unexpected joiner payload received by host: %+v", hOut.res.RemotePeer)
	}
}

func TestPairingWrongCodeFails(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	defer rs.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	codeCh := make(chan string, 1)
	hostErrCh := make(chan error, 1)

	go func() {
		_, err := Host(ctx, Payload{
			DeviceName:    "host",
			Platform:      "linux",
			NodePublicKey: "nodekey:aaaa",
		}, Options{
			RendezvousURL: rs.WebSocketURL(),
			OnCode:        func(code string) { codeCh <- code },
		})
		hostErrCh <- err
	}()

	code := <-codeCh
	parts := strings.SplitN(code, "-", 2)
	wrongSecret := "000000"
	if parts[1] == "000000" {
		wrongSecret = "999999"
	}
	wrongCode := parts[0] + "-" + wrongSecret

	_, joinErr := Join(ctx, wrongCode, Payload{
		DeviceName:    "attacker",
		Platform:      "linux",
		NodePublicKey: "nodekey:bbbb",
	}, Options{
		RendezvousURL: rs.WebSocketURL(),
	})

	hostErr := <-hostErrCh

	if !errors.Is(joinErr, ErrInvalidCode) {
		t.Fatalf("expected join ErrInvalidCode, got: %v", joinErr)
	}
	if !errors.Is(hostErr, ErrInvalidCode) {
		t.Fatalf("expected host ErrInvalidCode, got: %v", hostErr)
	}
}

func TestPeerVersion(t *testing.T) {
	for _, v := range []int{0, -1, ProtocolVersion, ProtocolVersion + 1} {
		if err := checkPeerVersion(v); (err == nil) != (v == ProtocolVersion) {
			t.Errorf("version %d: %v", v, err)
		}
	}
}
