package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
)

func newPeerCmd(gf *globalFlags) *cobra.Command {
	peerCmd := &cobra.Command{
		Use:   "peer",
		Short: "Manage multiple paired devices and per-peer permissions",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all paired peers",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			peers := n.Store().ListPeers()
			if len(peers) == 0 {
				fmt.Println("No paired peers yet. Run 'tailcat-easy pair' or 'tailcat-easy join <code>'.")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tPLATFORM\tSERVER\tEXIT_GRANTED\tCONTROL\tPORTS\tENABLED")
			for _, p := range peers {
				hasServer := "no"
				if p.TailcatAddr != "" {
					hasServer = "yes"
				}
				portsDesc := "all"
				if !p.Policy.AllowAllServices {
					portsDesc = formatPorts(p.Policy.AllowedPorts)
				}
				exitDesc := "no"
				if p.Policy.AllowExitNode {
					exitDesc = "yes"
					if p.Policy.AllowExitLAN {
						exitDesc = "yes+lan"
					}
				}
				ctrlDesc := "no"
				if p.Policy.AllowRemoteControl {
					ctrlDesc = "YES"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%v\n", p.Name, p.Platform, hasServer, exitDesc, ctrlDesc, portsDesc, p.Policy.Enabled)
			}
			return tw.Flush()
		},
	}

	showCmd := &cobra.Command{
		Use:   "show <name-or-key>",
		Short: "Show details of a paired peer",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			p, err := n.Store().FindPeer(args[0])
			if err != nil {
				return err
			}
			fmt.Printf("Peer: %s\n", p.Name)
			fmt.Printf("  Platform:       %s\n", p.Platform)
			fmt.Printf("  Node Key:       %s\n", p.NodePublicKey)
			fmt.Printf("  Tailcat Addr:   %s\n", p.TailcatAddr)
			fmt.Printf("  Capabilities:   %s\n", strings.Join(p.Capabilities, ", "))
			fmt.Printf("  Enabled:        %v\n", p.Policy.Enabled)
			fmt.Printf("  Allow ExitNode: %v (LAN: %v)\n", p.Policy.AllowExitNode, p.Policy.AllowExitLAN)
			fmt.Printf("  Allow Control:  %v\n", p.Policy.AllowRemoteControl)
			fmt.Printf("  Allow All Svcs: %v (Ports: %s)\n", p.Policy.AllowAllServices, formatPorts(p.Policy.AllowedPorts))
			fmt.Printf("  Paired At:      %s\n", p.PairedAt.Format(time.RFC3339))
			if len(p.Services) > 0 {
				fmt.Printf("  Advertised Services:\n")
				for _, s := range p.Services {
					fmt.Printf("    - %s (port %d/%s)\n", s.Name, s.ListenPort, s.Protocol)
				}
			}
			return nil
		},
	}

	renameCmd := &cobra.Command{
		Use:   "rename <old-name> <new-name>",
		Short: "Rename a paired peer's friendly alias",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			p, err := n.Store().RenamePeer(args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Printf("Renamed peer to %q.\n", p.Name)
			return nil
		},
	}

	var (
		allowExit          bool
		allowExitLAN       bool
		allowRemoteControl bool
		allowAllSvcs       bool
		enabled            bool
		portsCSV           string
	)
	allowCmd := &cobra.Command{
		Use:   "allow <name-or-key>",
		Short: "Update per-peer permissions (Exit Node, Remote Control, LAN access, allowed ports)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			var parsedPorts []uint16
			if cmd.Flags().Changed("ports") {
				parsedPorts, err = store.ParsePortsCSV(portsCSV)
				if err != nil {
					return err
				}
			}
			var patch node.PeerPolicyPatch
			if cmd.Flags().Changed("exit-node") {
				patch.AllowExitNode = &allowExit
			}
			if cmd.Flags().Changed("exit-lan") {
				patch.AllowExitLAN = &allowExitLAN
			}
			if cmd.Flags().Changed("remote-control") {
				patch.AllowRemoteControl = &allowRemoteControl
			}
			if cmd.Flags().Changed("all-services") {
				patch.AllowAllServices = &allowAllSvcs
			}
			if cmd.Flags().Changed("ports") {
				patch.AllowedPorts = &parsedPorts
				if len(parsedPorts) > 0 && !cmd.Flags().Changed("all-services") {
					allowAllSvcs = false
					patch.AllowAllServices = &allowAllSvcs
				}
			}
			if cmd.Flags().Changed("enabled") {
				patch.Enabled = &enabled
			}
			p, err := n.UpdatePeerPolicy(args[0], patch)
			if err != nil {
				return err
			}
			fmt.Printf("Updated policy for %q: enabled=%v exit-node=%v exit-lan=%v remote-control=%v all-services=%v ports=%s\n",
				p.Name, p.Policy.Enabled, p.Policy.AllowExitNode, p.Policy.AllowExitLAN, p.Policy.AllowRemoteControl, p.Policy.AllowAllServices, formatPorts(p.Policy.AllowedPorts))
			if p.Policy.AllowRemoteControl {
				fmt.Printf("  [!] WARNING: Peer %q is now authorized to execute commands and read/write files on this device (when serve --allow-remote-control is active).\n", p.Name)
			}
			return nil
		},
	}
	allowCmd.Flags().BoolVar(&allowExit, "exit-node", false, "allow peer to use this node as an Exit Node")
	allowCmd.Flags().BoolVar(&allowExitLAN, "exit-lan", false, "allow peer to reach LAN CIDRs via Exit Node")
	allowCmd.Flags().BoolVar(&allowRemoteControl, "remote-control", false, "OPT-IN: allow peer (and AI on it) to execute commands and read/write files on this device")
	allowCmd.Flags().BoolVar(&allowAllSvcs, "all-services", true, "allow peer to reach all exposed services")
	allowCmd.Flags().StringVar(&portsCSV, "ports", "", "restrict peer to comma-separated service ports")
	allowCmd.Flags().BoolVar(&enabled, "enabled", true, "enable or temporarily suspend this peer")

	revokeCmd := &cobra.Command{
		Use:   "revoke <name-or-key>",
		Short: "Revoke and remove a paired peer",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			removed, err := n.RevokePeer(args[0])
			if err != nil {
				return err
			}
			fmt.Printf("Revoked peer %q (%s).\n", removed.Name, removed.NodePublicKey)
			return nil
		},
	}

	pingCmd := &cobra.Command{
		Use:   "ping <name-or-key>",
		Short: "Ping a paired peer and check direct P2P vs DERP relay path",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()

			info, err := n.Clients().PingPeer(ctx, args[0])
			if err != nil {
				return err
			}
			fmt.Println(formatPingLine(info))
			return nil
		},
	}

	peerCmd.AddCommand(listCmd, showCmd, renameCmd, allowCmd, revokeCmd, pingCmd)
	return peerCmd
}

func formatPorts(ports []uint16) string {
	if len(ports) == 0 {
		return "-"
	}
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(int(p))
	}
	return strings.Join(parts, ",")
}

func formatPingLine(info *tunnel.PingInfo) string {
	path := "DERP relay"
	if info.Direct {
		path = "direct P2P (" + info.Endpoint + ")"
	} else if info.RelayCode != "" {
		path = "DERP relay (" + info.RelayCode + ")"
	}
	if info.DiscoErr != "" {
		return fmt.Sprintf("Peer %s reachable: derp_rtt=%v path=%s disco_ping=%s",
			info.PeerName, info.DERPLatency.Round(time.Millisecond), path, info.DiscoErr)
	}
	return fmt.Sprintf("Peer %s reachable: derp_rtt=%v path=%s disco_rtt=%v",
		info.PeerName, info.DERPLatency.Round(time.Millisecond), path, info.DiscoRTT.Round(time.Millisecond))
}
