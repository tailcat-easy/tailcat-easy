//go:build !linux

package app

type tunControlServer struct{}

func startTunControlServer(ctrl *Controller, sockPath string) (*tunControlServer, error) {
	return nil, nil
}

func (s *tunControlServer) StopActiveTUN() {}

func (s *tunControlServer) Close() error { return nil }
