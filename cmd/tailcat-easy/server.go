package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func newServeCmd(gf *globalFlags) *cobra.Command {
	var (
		exitNode           bool
		allowRemoteControl bool
		restrictPorts      bool
		exposes            []string
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the persistent Easy Tailcat server (admits paired peers, forwards all local ports & Exit Node)",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			rules := make([]store.ServiceRule, 0, len(exposes))
			for _, spec := range exposes {
				rule, err := parseExposeSpec(spec)
				if err != nil {
					return err
				}
				rules = append(rules, rule)
			}
			if len(rules) > 0 || cmd.Flags().Changed("exit-node") || cmd.Flags().Changed("allow-remote-control") || cmd.Flags().Changed("restrict-ports") {
				if err := n.Store().ApplyServerConfig(func(s *store.Settings) {
					if cmd.Flags().Changed("exit-node") {
						s.EnableExitNode = exitNode
					}
					if cmd.Flags().Changed("allow-remote-control") {
						s.AllowRemoteControl = allowRemoteControl
					}
					if cmd.Flags().Changed("restrict-ports") {
						s.RestrictPorts = restrictPorts
					}
				}, rules); err != nil {
					return err
				}
			}

			ctx, stop := signalContext()
			defer stop()

			startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			addr, err := n.StartServer(startCtx)
			cancel()
			if err != nil {
				return err
			}

			snap := n.Store().Snapshot()
			portMode := "all local TCP/UDP ports (default)"
			if snap.Settings.RestrictPorts {
				portMode = "restricted to listed services only"
			}
			derpDesc := snap.Settings.DERPMapURL
			if gf.customDERP != "" {
				derpDesc = fmt.Sprintf("single node %s (cli override, stun=%d, insecure=%v)", gf.customDERP, gf.customDERPSTUNPort, gf.customDERPInsecure)
			} else if snap.Settings.CustomDERP != "" {
				derpDesc = fmt.Sprintf("single node %s (stun=%d, insecure=%v)", snap.Settings.CustomDERP, snap.Settings.CustomDERPSTUNPort, snap.Settings.CustomDERPInsecure)
			}
			fmt.Printf("Easy Tailcat server is running\n")
			fmt.Printf("  Device:         %s (%s)\n", snap.Identity.DeviceName, snap.Identity.Platform)
			fmt.Printf("  Node Key:       %s\n", snap.Identity.NodePublic)
			fmt.Printf("  Address:        %s\n", addr)
			fmt.Printf("  DERP Relay:     %s\n", derpDesc)
			fmt.Printf("  Open Ports:     %s\n", portMode)
			fmt.Printf("  Exit Node:      %v\n", snap.Settings.EnableExitNode)
			fmt.Printf("  Remote Control: %v (opt-in)\n", snap.Settings.AllowRemoteControl)
			fmt.Printf("  Force DERP:     %v (no direct UDP)\n", gf.forceDERP || snap.Settings.ForceDERP)
			fmt.Printf("  Allowlist:      %d paired peer(s) (auto-reloads on new 'pair' or 'peer revoke')\n", len(snap.Peers))
			if snap.Settings.AllowRemoteControl {
				fmt.Printf("  [!] WARNING:    Remote Control is ACTIVE. Explicitly authorized clients/AI can execute commands & read/write files on this device.\n")
			}
			if len(snap.Services) == 0 && snap.Settings.RestrictPorts && !snap.Settings.EnableExitNode {
				fmt.Printf("  Note:           Port restriction is active with no services listed. Run 'tailcat-easy service add <name> <port> <target>'.\n")
			} else {
				for _, svc := range snap.Services {
					if svc.Enabled {
						fmt.Printf("  Service:        %-14s port %-5d (%s) -> %s\n", svc.Name, svc.ListenPort, svc.NormalizedProtocol(), svc.Target)
					}
				}
			}
			fmt.Printf("\nPress Ctrl-C to stop.\n")

			<-ctx.Done()
			fmt.Fprintln(os.Stderr, "\nShutting down Easy Tailcat server...")
			return nil
		},
	}

	cmd.Flags().BoolVar(&exitNode, "exit-node", false, "enable serving as an Exit Node (TCP + UDP) for authorized peers (saved persistently; disable with --exit-node=false)")
	cmd.Flags().BoolVar(&allowRemoteControl, "allow-remote-control", false, "OPT-IN: allow explicitly authorized clients/AI to execute commands & read/write files on this device (saved persistently and stays on for future runs until turned off with --allow-remote-control=false)")
	cmd.Flags().BoolVar(&restrictPorts, "restrict-ports", false, "restrict paired peers to only explicitly listed service ports (default: open all local ports; saved persistently, disable with --restrict-ports=false)")
	cmd.Flags().StringArrayVar(&exposes, "expose", nil, "expose a custom service rule or shortcut: [name=]listenPort:targetHost:targetPort[/tcp|udp|both] (repeatable; saved persistently, remove with 'service remove')")
	return cmd
}
