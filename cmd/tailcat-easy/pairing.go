package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func newPairCmd(gf *globalFlags) *cobra.Command {
	var (
		timeout            time.Duration
		alias              string
		allowExitNode      bool
		allowExitLAN       bool
		allowRemoteControl bool
		portsCSV           string
		showQR             bool
		codeDigits         int
	)

	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Generate a one-time short code (e.g. 12-483920) to pair a new peer",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			ports, err := store.ParsePortsCSV(portsCSV)
			if err != nil {
				return err
			}

			sigCtx, stop := signalContext()
			defer stop()
			ctx, cancel := context.WithTimeout(sigCtx, timeout)
			defer cancel()

			fmt.Fprintln(os.Stderr, "Preparing Tailcat address and requesting Wormhole pairing code...")
			out, err := n.PairHost(ctx, node.PairOptions{
				Alias:              alias,
				GrantExitNode:      allowExitNode,
				GrantExitLAN:       allowExitLAN,
				GrantRemoteControl: allowRemoteControl,
				AllowedPorts:       ports,
				CodeDigits:         codeDigits,
				OnCode: func(code string) {
					fmt.Printf("\n  Pairing code: %s\n\n", code)
					fmt.Printf("  On the other device run:\n")
					fmt.Printf("    tailcat-easy join %s\n\n", code)
					if showQR {
						qrterminal.GenerateHalfBlock(code, qrterminal.L, os.Stdout)
						fmt.Println()
					}
					fmt.Fprintln(os.Stderr, "Waiting for peer to join (Ctrl-C to cancel)...")
				},
			})
			if err != nil {
				return err
			}

			fmt.Printf("Paired successfully!\n")
			fmt.Printf("  Peer Name:      %s (%s)\n", out.Peer.Name, out.Peer.Platform)
			fmt.Printf("  Node Key:       %s\n", out.Peer.NodePublicKey)
			fmt.Printf("  Verifier:       %s\n", out.Verifier[:16])
			fmt.Printf("  Exit Node:      allowed=%v (lan=%v)\n", out.Peer.Policy.AllowExitNode, out.Peer.Policy.AllowExitLAN)
			fmt.Printf("  Remote Control: allowed=%v\n", out.Peer.Policy.AllowRemoteControl)
			fmt.Printf("\nSaved to allowlist (%s). Run 'tailcat-easy serve' to accept connections.\n", n.Store().Path())
			return nil
		},
	}

	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "pairing timeout")
	cmd.Flags().StringVar(&alias, "alias", "", "override local alias saved for the paired peer")
	cmd.Flags().BoolVar(&allowExitNode, "allow-exit-node", false, "allow this peer to use this node as an Exit Node")
	cmd.Flags().BoolVar(&allowExitLAN, "allow-exit-lan", false, "allow this peer to access LAN CIDRs via Exit Node")
	cmd.Flags().BoolVar(&allowRemoteControl, "allow-remote-control", false, "OPT-IN: allow this peer (and AI on it) to run commands and read/write files on this device")
	cmd.Flags().StringVar(&portsCSV, "ports", "", "comma-separated list of service ports allowed for this peer (default: all exposed services)")
	cmd.Flags().BoolVar(&showQR, "qr", false, "also display the pairing code as a terminal QR code")
	cmd.Flags().IntVar(&codeDigits, "digits", 6, "number of random digits in the pairing code (minimum 6)")
	return cmd
}

func newJoinCmd(gf *globalFlags) *cobra.Command {
	var (
		timeout         time.Duration
		alias           string
		advertiseServer bool
		allowExitNode   bool
		allowExitLAN    bool
	)

	cmd := &cobra.Command{
		Use:   "join <code>",
		Short: "Join a pairing session using a short code like 12-483920 (supports multi-pairing)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			sigCtx, stop := signalContext()
			defer stop()
			ctx, cancel := context.WithTimeout(sigCtx, timeout)
			defer cancel()

			fmt.Fprintf(os.Stderr, "Connecting to Wormhole pairing session %s...\n", args[0])
			out, err := n.PairJoin(ctx, args[0], node.PairOptions{
				Alias:               alias,
				AdvertiseServerAddr: advertiseServer,
				GrantExitNode:       allowExitNode,
				GrantExitLAN:        allowExitLAN,
			})
			if err != nil {
				return err
			}

			fmt.Printf("Paired successfully! (Total paired peers: %d)\n", len(n.Store().ListPeers()))
			fmt.Printf("  Peer Name:    %s (%s)\n", out.Peer.Name, out.Peer.Platform)
			fmt.Printf("  Node Key:     %s\n", out.Peer.NodePublicKey)
			fmt.Printf("  Capabilities: %s\n", strings.Join(out.Peer.Capabilities, ", "))
			fmt.Printf("  Verifier:     %s\n", out.Verifier[:16])
			if len(out.Peer.Services) > 0 {
				fmt.Printf("  Exposed Services:\n")
				for _, svc := range out.Peer.Services {
					fmt.Printf("    - %s (port %d/%s)\n", svc.Name, svc.ListenPort, svc.Protocol)
				}
			}
			fmt.Printf("\nTry:\n")
			fmt.Printf("  tailcat-easy peer ping %s\n", out.Peer.Name)
			fmt.Printf("  tailcat-easy forward %s <port>\n", out.Peer.Name)
			fmt.Printf("  tailcat-easy socks --exit-node %s\n", out.Peer.Name)
			fmt.Printf("  tailcat-easy exec %s \"hostname\"   (if remote control is enabled on peer)\n", out.Peer.Name)
			return nil
		},
	}

	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "pairing timeout")
	cmd.Flags().StringVar(&alias, "alias", "", "override local alias saved for this peer")
	cmd.Flags().BoolVar(&advertiseServer, "advertise-server", false, "also share this device's Tailcat server address for bidirectional reachability")
	cmd.Flags().BoolVar(&allowExitNode, "allow-exit-node", false, "if advertising server, allow the remote peer to use this node as an Exit Node")
	cmd.Flags().BoolVar(&allowExitLAN, "allow-exit-lan", false, "if advertising server, allow LAN access via Exit Node")
	return cmd
}
