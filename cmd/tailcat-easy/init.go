package main

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func newInitCmd(gf *globalFlags) *cobra.Command {
	var name string
	var platform string
	var enableExit bool
	var allowRemoteControl bool
	var persistForceDERP bool
	var restrictPorts bool

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize or inspect this node's persistent Easy Tailcat identity",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			if name != "" || platform != "" {
				if err := n.Store().SetIdentityMeta(name, platform); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("exit-node") || cmd.Flags().Changed("allow-remote-control") || cmd.Flags().Changed("no-direct") || cmd.Flags().Changed("restrict-ports") {
				if err := n.Store().UpdateSettings(func(s *store.Settings) {
					if cmd.Flags().Changed("exit-node") {
						s.EnableExitNode = enableExit
					}
					if cmd.Flags().Changed("allow-remote-control") {
						s.AllowRemoteControl = allowRemoteControl
					}
					if cmd.Flags().Changed("no-direct") {
						s.ForceDERP = persistForceDERP
					}
					if cmd.Flags().Changed("restrict-ports") {
						s.RestrictPorts = restrictPorts
					}
				}); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("derp") || cmd.Flags().Changed("derp-stun-port") || cmd.Flags().Changed("derp-insecure") {
				cur := n.Store().Snapshot().Settings
				nextAddr := cur.CustomDERP
				nextSTUN := cur.CustomDERPSTUNPort
				nextInsec := cur.CustomDERPInsecure
				if cmd.Flags().Changed("derp") {
					nextAddr = gf.customDERP
				}
				if cmd.Flags().Changed("derp-stun-port") {
					nextSTUN = gf.customDERPSTUNPort
				}
				if cmd.Flags().Changed("derp-insecure") {
					nextInsec = gf.customDERPInsecure
				}
				if err := n.SetCustomDERP(context.Background(), nextAddr, nextSTUN, nextInsec); err != nil {
					return err
				}
			}

			snap := n.Store().Snapshot()
			portMode := "all local ports (default)"
			if snap.Settings.RestrictPorts {
				portMode = "restricted to configured services only"
			}
			derpDesc := snap.Settings.DERPMapURL
			if snap.Settings.CustomDERP != "" {
				derpDesc = fmt.Sprintf("single node %s (stun=%d, insecure=%v)", snap.Settings.CustomDERP, snap.Settings.CustomDERPSTUNPort, snap.Settings.CustomDERPInsecure)
			}
			fmt.Printf("Easy Tailcat identity ready\n")
			fmt.Printf("  Config:         %s\n", n.Store().Path())
			fmt.Printf("  Device Name:    %s (%s)\n", snap.Identity.DeviceName, snap.Identity.Platform)
			fmt.Printf("  Node Key:       %s\n", snap.Identity.NodePublic)
			fmt.Printf("  DERP Relay:     %s\n", derpDesc)
			fmt.Printf("  Open Ports:     %s\n", portMode)
			fmt.Printf("  Exit Node:      %v\n", snap.Settings.EnableExitNode)
			fmt.Printf("  Remote Control: %v (opt-in)\n", snap.Settings.AllowRemoteControl)
			fmt.Printf("  Force DERP:     %v\n", snap.Settings.ForceDERP)
			fmt.Printf("  Peers:          %d\n", len(snap.Peers))
			if snap.Settings.AllowRemoteControl {
				fmt.Printf("  WARNING:        Remote control is ENABLED — explicitly authorized clients/AI can run commands and read/write files on this device.\n")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "friendly device name shown to peers during pairing")
	cmd.Flags().StringVar(&platform, "platform", "", "override platform label (linux, android, darwin, windows)")
	cmd.Flags().BoolVar(&enableExit, "exit-node", false, "enable serving as an Exit Node for authorized peers (saved persistently; disable with --exit-node=false)")
	cmd.Flags().BoolVar(&allowRemoteControl, "allow-remote-control", false, "OPT-IN: allow explicitly authorized clients/AI to run commands and read/write files on this device (saved persistently until turned off with --allow-remote-control=false)")
	cmd.Flags().BoolVar(&persistForceDERP, "no-direct", false, "persist opt-in DERP-only mode (disallow direct P2P UDP; saved persistently, disable with --no-direct=false)")
	cmd.Flags().BoolVar(&restrictPorts, "restrict-ports", false, "restrict paired peers to only explicitly listed service ports (default: open all local ports; saved persistently, disable with --restrict-ports=false)")
	return cmd
}
