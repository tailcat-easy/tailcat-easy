package main

import (
	"os"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/mcp"
)

func newMCPCmd(gf *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run a stdio MCP (Model Context Protocol) server so local AI agents can control paired devices",
		Long: `Starts an MCP JSON-RPC 2.0 server over stdin/stdout exposing paired Easy Tailcat
devices to local MCP-compatible AI assistants.

Remote command execution and file read/write tools only succeed on target devices
where the user explicitly opted into Remote Control and authorized this client.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			ctx, stop := signalContext()
			defer stop()

			srv := mcp.NewServer(n)
			defer srv.Close()
			return srv.Serve(ctx, os.Stdin, os.Stdout)
		},
	}
}
