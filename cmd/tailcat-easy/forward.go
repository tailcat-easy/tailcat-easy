package main

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
)

func newForwardCmd(gf *globalFlags) *cobra.Command {
	var bindHost string

	cmd := &cobra.Command{
		Use:   "forward <peer> <port-spec> [<port-spec>...]",
		Short: "Forward local TCP port(s) to a paired peer (e.g. 'forward pixel-8 8022' or 'forward home 2222:22')",
		Long: `Forward one or more local TCP ports to a paired peer.

Port spec formats:
  8022                   -> 127.0.0.1:8022 to <peer>:8022
  2222:8022              -> 127.0.0.1:2222 to <peer>:8022
  15000:192.168.1.10:80  -> 127.0.0.1:15000 through <peer>'s Exit Node to 192.168.1.10:80`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			ctx, stop := signalContext()
			defer stop()

			peerName := args[0]
			var handles []*tunnel.ForwardHandle
			for _, spec := range args[1:] {
				h, err := startForwardSpec(ctx, n, peerName, bindHost, spec)
				if err != nil {
					for _, prev := range handles {
						_ = prev.Close()
					}
					return err
				}
				handles = append(handles, h)
				fmt.Printf("Forwarding %s -> %s\n", h.LocalAddr, h.RemoteDesc)
			}
			fmt.Println("Press Ctrl-C to stop.")

			<-ctx.Done()
			for _, h := range handles {
				_ = h.Close()
				h.Wait()
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&bindHost, "bind", "127.0.0.1", "local bind host for forwarded ports")
	return cmd
}

func forwardListenAddr(host string, port uint16) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}

func startForwardSpec(ctx context.Context, n *node.Node, peerName, bindHost, spec string) (*tunnel.ForwardHandle, error) {
	parts := strings.Split(spec, ":")
	switch len(parts) {
	case 1:
		p, err := store.ParsePort(parts[0])
		if err != nil {
			return nil, err
		}
		return n.ForwardTCP(ctx, peerName, forwardListenAddr(bindHost, p), p)
	case 2:
		lp, err := store.ParsePortOrZero(parts[0])
		if err != nil {
			return nil, err
		}
		rp, err := store.ParsePort(parts[1])
		if err != nil {
			return nil, err
		}
		return n.ForwardTCP(ctx, peerName, forwardListenAddr(bindHost, lp), rp)
	default:
		// localPort:remoteIP:remotePort (supports IPv6 like 15000:[fd7a::1]:80)
		lp, err := store.ParsePortOrZero(parts[0])
		if err != nil {
			return nil, err
		}
		targetStr := strings.Join(parts[1:], ":")
		targetAP, err := netip.ParseAddrPort(targetStr)
		if err != nil {
			return nil, fmt.Errorf("invalid forward target %q (expected IP:port): %w", targetStr, err)
		}
		return n.ForwardTCPTarget(ctx, peerName, forwardListenAddr(bindHost, lp), targetAP)
	}
}
