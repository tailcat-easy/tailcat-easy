package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
)

func newSOCKSCmd(gf *globalFlags) *cobra.Command {
	var (
		listenAddr string
		exitPeer   string
		remoteDNS  bool
		dnsServer  string
	)

	cmd := &cobra.Command{
		Use:   "socks",
		Short: "Start a local multi-peer SOCKS5 proxy (supports <peer>.easy:<port> and optional Exit Node)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSOCKS(gf, listenAddr, exitPeer, remoteDNS, dnsServer)
		},
	}
	cmd.Flags().StringVar(&listenAddr, "listen", "127.0.0.1:1080", "local SOCKS5 listen address")
	cmd.Flags().StringVar(&exitPeer, "exit-node", "", "paired peer name to route general internet traffic through")
	cmd.Flags().BoolVar(&remoteDNS, "remote-dns", true, "resolve hostnames through the exit node's DNS when --exit-node is set")
	cmd.Flags().StringVar(&dnsServer, "dns-server", "1.1.1.1:53", "DNS server dialed through the exit node when --remote-dns is enabled")
	return cmd
}

func newExitNodeCmd(gf *globalFlags) *cobra.Command {
	exitCmd := &cobra.Command{
		Use:   "exit-node",
		Short: "Enable/disable Exit Node hosting or route through a paired peer's Exit Node",
	}

	enableCmd := &cobra.Command{
		Use:   "enable",
		Short: "Allow this node to serve as an Exit Node for authorized peers",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()
			if err := n.Store().UpdateSettings(func(s *store.Settings) { s.EnableExitNode = true }); err != nil {
				return err
			}
			fmt.Println("Exit Node enabled on this device. Grant per-peer access with 'tailcat-easy peer allow <peer> --exit-node'.")
			return nil
		},
	}

	disableCmd := &cobra.Command{
		Use:   "disable",
		Short: "Disable Exit Node hosting on this device",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()
			if err := n.Store().UpdateSettings(func(s *store.Settings) { s.EnableExitNode = false }); err != nil {
				return err
			}
			fmt.Println("Exit Node disabled on this device.")
			return nil
		},
	}

	var (
		listenAddr string
		remoteDNS  bool
		dnsServer  string
	)
	useCmd := &cobra.Command{
		Use:   "use <peer>",
		Short: "Start a local SOCKS5 proxy routing all traffic through <peer>'s Exit Node",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSOCKS(gf, listenAddr, args[0], remoteDNS, dnsServer)
		},
	}
	useCmd.Flags().StringVar(&listenAddr, "listen", "127.0.0.1:1080", "local SOCKS5 listen address")
	useCmd.Flags().BoolVar(&remoteDNS, "remote-dns", true, "resolve DNS through the remote Exit Node")
	useCmd.Flags().StringVar(&dnsServer, "dns-server", "1.1.1.1:53", "DNS server dialed through the remote Exit Node")

	exitCmd.AddCommand(enableCmd, disableCmd, useCmd)
	return exitCmd
}

func runSOCKS(gf *globalFlags, listenAddr, exitPeer string, remoteDNS bool, dnsServer string) error {
	n, err := openNode(gf)
	if err != nil {
		return err
	}
	defer n.Close()

	ctx, stop := signalContext()
	defer stop()

	h, err := n.StartSOCKS5(ctx, tunnel.SOCKS5Options{
		ListenAddr:      listenAddr,
		ExitPeer:        exitPeer,
		RemoteDNS:       remoteDNS,
		RemoteDNSServer: dnsServer,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Easy Tailcat SOCKS5 proxy running at socks5h://%s\n", h.ListenAddr)
	fmt.Printf("  Multi-peer access: http://<peer-name>.easy:<port>/\n")
	if h.ExitPeer != "" {
		fmt.Printf("  Default Exit Node: %s (remote-dns=%v)\n", h.ExitPeer, remoteDNS)
	} else {
		fmt.Printf("  Default Exit Node: none (paired <peer-name>.easy hosts only)\n")
	}
	fmt.Println("Press Ctrl-C to stop.")

	<-ctx.Done()
	_ = h.Close()
	h.Wait()
	return nil
}
