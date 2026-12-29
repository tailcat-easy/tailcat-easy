package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
	corever "github.com/tailcat-easy/tailcat-easy/core/version"
)

var version = "dev"

type globalFlags struct {
	configDir          string
	rendezvousURL      string
	derpMapURL         string
	customDERP         string
	customDERPSTUNPort int
	customDERPInsecure bool
	forceDERP          bool
}

func main() {
	corever.Set(version)
	if err := newRootCmd().Execute(); err != nil {
		var ec *exitCodeError
		if errors.As(err, &ec) {
			// The command already reported its own output; just propagate the
			// status (deferred cleanup in RunE has run by now).
			os.Exit(ec.code)
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// exitCodeError is returned by RunE handlers that need the process to exit
// with a specific non-zero status. Returning it (instead of calling os.Exit
// directly) lets deferred cleanup such as node.Close run first.
type exitCodeError struct {
	code int
}

func (e *exitCodeError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

func newRootCmd() *cobra.Command {
	var gf globalFlags

	root := &cobra.Command{
		Use:   "tailcat-easy",
		Short: "Easy Tailcat — account-free short-code pairing, multi-peer port forwarding, and Exit Node over Tailcat",
		Long: `Easy Tailcat (tailcat-easy) combines Magic Wormhole SPAKE2 short-code pairing
(like 12-483920) with Tailscale's Tailcat WireGuard data plane.

Pair once with a short numeric code, then connect directly to multiple paired
Linux, Android, or desktop nodes without accounts, logins, or VPN slot conflicts.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVar(&gf.configDir, "config-dir", "", "config directory (default: $TAILCAT_EASY_DIR or user config dir)")
	root.PersistentFlags().StringVar(&gf.rendezvousURL, "rendezvous", "", "Magic Wormhole mailbox server URL override")
	root.PersistentFlags().StringVar(&gf.derpMapURL, "derp-map", "", "Tailcat DERP map URL override")
	root.PersistentFlags().StringVar(&gf.customDERP, "derp", "", "direct single self-hosted DERP node override (host[:port] or ip[:port], no derpmap.json needed)")
	root.PersistentFlags().IntVar(&gf.customDERPSTUNPort, "derp-stun-port", 0, "STUN UDP port for --derp (0 = default 3478, -1 = disable STUN)")
	root.PersistentFlags().BoolVar(&gf.customDERPInsecure, "derp-insecure", false, "allow self-signed TLS cert for --derp (useful for IP-only derper nodes)")
	root.PersistentFlags().BoolVar(&gf.forceDERP, "force-derp", false, "disallow direct P2P UDP and force all WireGuard traffic through DERP relays")

	root.AddCommand(
		newInitCmd(&gf),
		newPairCmd(&gf),
		newJoinCmd(&gf),
		newServeCmd(&gf),
		newServiceCmd(&gf),
		newPeerCmd(&gf),
		newForwardCmd(&gf),
		newSOCKSCmd(&gf),
		newExitNodeCmd(&gf),
		newMCPCmd(&gf),
		newExecCmd(&gf),
		newInfoCmd(&gf),
		newLSCmd(&gf),
		newCatCmd(&gf),
		newVersionCmd(),
	)
	return root
}

func openNode(gf *globalFlags) (*node.Node, error) {
	st, err := store.Open(gf.configDir)
	if err != nil {
		return nil, err
	}
	opts := node.Options{
		RendezvousURL: gf.rendezvousURL,
		DERPMapURL:    gf.derpMapURL,
		ForceDERP:     gf.forceDERP,
	}
	if strings.TrimSpace(gf.customDERP) != "" {
		reg, err := tunnel.ParseCustomDERP(gf.customDERP, gf.customDERPSTUNPort, gf.customDERPInsecure)
		if err != nil {
			return nil, err
		}
		opts.DERPRegion = reg
	}
	return node.New(st, opts), nil
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print Easy Tailcat version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "Easy Tailcat (tailcat-easy) %s\n", corever.Current())
		},
	}
}
