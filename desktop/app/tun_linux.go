//go:build linux

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

type tunControlRequest struct {
	Action string `json:"action"` // "start" or "stop"
	Peer   string `json:"peer,omitempty"`
	MTU    uint32 `json:"mtu,omitempty"`
}

type tunControlResponse struct {
	OK    bool   `json:"ok"`
	Peer  string `json:"peer,omitempty"`
	Error string `json:"error,omitempty"`
}

// tunControlServer receives Android VpnService TUN file descriptors over an
// app-private Unix domain socket (SCM_RIGHTS) and bridges them to Node.StartExitTUN.
type tunControlServer struct {
	ctrl *Controller
	path string
	ln   *net.UnixListener

	mu      sync.Mutex
	ownedFD int
	closed  bool
}

func startTunControlServer(ctrl *Controller, sockPath string) (*tunControlServer, error) {
	sockPath = strings.TrimSpace(sockPath)
	if sockPath == "" {
		return nil, nil
	}
	_ = os.Remove(sockPath)

	addr, err := net.ResolveUnixAddr("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("resolve tun control unix addr: %w", err)
	}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, fmt.Errorf("listen tun control socket %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)

	s := &tunControlServer{
		ctrl:    ctrl,
		path:    sockPath,
		ln:      ln,
		ownedFD: -1,
	}
	go s.serve()
	ctrl.appendLog("Android TUN control socket listening at %s", sockPath)
	return s, nil
}

func (s *tunControlServer) serve() {
	for {
		conn, err := s.ln.AcceptUnix()
		if err != nil {
			s.mu.Lock()
			done := s.closed
			s.mu.Unlock()
			if done || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go s.handleConn(conn)
	}
}

func (s *tunControlServer) handleConn(conn *net.UnixConn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	buf := make([]byte, 4096)
	oob := make([]byte, syscall.CmsgSpace(4*4))
	n, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
	if err != nil {
		s.writeResp(conn, tunControlResponse{OK: false, Error: err.Error()})
		return
	}

	var fds []int
	if oobn > 0 {
		scms, parseErr := syscall.ParseSocketControlMessage(oob[:oobn])
		if parseErr != nil {
			s.writeResp(conn, tunControlResponse{OK: false, Error: fmt.Sprintf("parse cmsg: %v", parseErr)})
			return
		}
		for _, scm := range scms {
			got, fdErr := syscall.ParseUnixRights(&scm)
			if fdErr == nil {
				fds = append(fds, got...)
			}
		}
	}
	closeUnusedFDs := func(keepIdx int) {
		for i, fd := range fds {
			if i != keepIdx && fd >= 0 {
				_ = syscall.Close(fd)
			}
		}
	}

	var req tunControlRequest
	if err := json.Unmarshal(buf[:n], &req); err != nil {
		closeUnusedFDs(-1)
		s.writeResp(conn, tunControlResponse{OK: false, Error: fmt.Sprintf("decode request: %v", err)})
		return
	}

	// Serialize descriptor handoff with controller shutdown and peer removal.
	s.ctrl.clientMu.Lock()
	defer s.ctrl.clientMu.Unlock()
	if s.ctrl.closeCtx.Err() != nil {
		closeUnusedFDs(-1)
		s.writeResp(conn, tunControlResponse{OK: false, Error: "controller closed"})
		return
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "start":
		if len(fds) == 0 {
			s.writeResp(conn, tunControlResponse{OK: false, Error: "missing TUN file descriptor"})
			return
		}
		tunFD := fds[0]
		closeUnusedFDs(0)

		peer := strings.TrimSpace(req.Peer)
		if peer == "" {
			_ = syscall.Close(tunFD)
			s.writeResp(conn, tunControlResponse{OK: false, Error: "peer is required"})
			return
		}
		if err := s.startTUN(peer, tunFD, req.MTU); err != nil {
			_ = syscall.Close(tunFD)
			s.writeResp(conn, tunControlResponse{OK: false, Error: err.Error()})
			return
		}
		s.writeResp(conn, tunControlResponse{OK: true, Peer: s.ctrl.Node().ActiveExitTUNPeer()})

	case "stop":
		closeUnusedFDs(-1)
		s.StopActiveTUN()
		s.writeResp(conn, tunControlResponse{OK: true})

	default:
		closeUnusedFDs(-1)
		s.writeResp(conn, tunControlResponse{OK: false, Error: fmt.Sprintf("unknown action %q", req.Action)})
	}
}

func (s *tunControlServer) startTUN(peer string, tunFD int, mtu uint32) error {
	s.ctrl.cancelStartupServer()
	_ = s.ctrl.Node().StopServer()
	s.StopActiveTUN()

	if err := s.ctrl.Node().StartExitTUN(peer, tunFD, mtu); err != nil {
		return err
	}
	s.mu.Lock()
	s.ownedFD = tunFD
	s.mu.Unlock()
	s.ctrl.appendLog("Android Exit VPN started via %s (mtu=%d)", peer, mtu)
	return nil
}

// StopActiveTUN stops the active gVisor TUN bridge and closes its received FD.
func (s *tunControlServer) StopActiveTUN() {
	if s == nil {
		return
	}
	wasActive := s.ctrl.Node().ActiveExitTUNPeer() != ""
	_ = s.ctrl.Node().StopExitTUN()

	s.mu.Lock()
	fd := s.ownedFD
	s.ownedFD = -1
	s.mu.Unlock()
	if fd >= 0 {
		_ = syscall.Close(fd)
	}
	if wasActive {
		s.ctrl.appendLog("Android Exit VPN stopped")
	}
}

func (s *tunControlServer) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.StopActiveTUN()
	err := s.ln.Close()
	_ = os.Remove(s.path)
	return err
}

func (s *tunControlServer) writeResp(conn *net.UnixConn, resp tunControlResponse) {
	b, _ := json.Marshal(resp)
	b = append(b, '\n')
	_, _ = conn.Write(b)
}
