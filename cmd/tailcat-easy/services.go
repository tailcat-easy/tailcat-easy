package main

import (
	"errors"
	"fmt"
	"os"

	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func newServiceCmd(gf *globalFlags) *cobra.Command {
	svcCmd := &cobra.Command{
		Use:   "service",
		Short: "Manage local or LAN services exposed by this node",
	}

	var proto string
	addCmd := &cobra.Command{
		Use:   "add <name> <listen-port> <target>",
		Short: "Expose a local or LAN TCP/UDP service (e.g. 'service add termux-ssh 8022 127.0.0.1:8022')",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			p, err := store.ParsePort(args[1])
			if err != nil {
				return err
			}
			rule := store.ServiceRule{
				Name:       args[0],
				ListenPort: p,
				Target:     args[2],
				Protocol:   proto,
				Enabled:    true,
			}
			if err := n.Store().UpsertService(rule); err != nil {
				return err
			}
			fmt.Printf("Saved service %q: port %d/%s -> %s\n", rule.Name, rule.ListenPort, rule.NormalizedProtocol(), rule.Target)
			return nil
		},
	}
	addCmd.Flags().StringVar(&proto, "proto", "tcp", "protocol: tcp, udp, or both")

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List configured exposed services",
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			svcs := n.Store().ListServices()
			if len(svcs) == 0 {
				fmt.Println("No services configured.")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tPORT\tPROTO\tTARGET\tENABLED")
			for _, s := range svcs {
				fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%v\n", s.Name, s.ListenPort, s.NormalizedProtocol(), s.Target, s.Enabled)
			}
			return tw.Flush()
		},
	}

	rmCmd := &cobra.Command{
		Use:   "remove <name|port|port/protocol>",
		Short: "Remove an exposed service rule",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			ok, err := n.Store().RemoveService(args[0])
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("service %q not found", args[0])
			}
			fmt.Printf("Removed service %q.\n", args[0])
			return nil
		},
	}

	svcCmd.AddCommand(addCmd, listCmd, rmCmd)
	return svcCmd
}

func parseExposeSpec(spec string) (store.ServiceRule, error) {
	// Format: [name=]listenPort:targetHost:targetPort[/tcp|udp|both]
	proto := "tcp"
	if idx := strings.LastIndex(spec, "/"); idx != -1 {
		proto = spec[idx+1:]
		spec = spec[:idx]
	}
	name := ""
	if idx := strings.Index(spec, "="); idx != -1 {
		name = strings.TrimSpace(spec[:idx])
		spec = spec[idx+1:]
	}
	colon := strings.Index(spec, ":")
	if colon == -1 {
		p, err := store.ParsePort(spec)
		if err != nil {
			return store.ServiceRule{}, fmt.Errorf("invalid expose spec %q", spec)
		}
		return store.ServiceRule{
			Name:       name,
			ListenPort: p,
			Target:     fmt.Sprintf("127.0.0.1:%d", p),
			Protocol:   proto,
			Enabled:    true,
		}, nil
	}
	lp, err := store.ParsePort(spec[:colon])
	if err != nil {
		return store.ServiceRule{}, err
	}
	target := spec[colon+1:]
	if target == "" {
		return store.ServiceRule{}, errors.New("expose target cannot be empty")
	}
	if !strings.Contains(target, ":") {
		tp, err := store.ParsePort(target)
		if err != nil {
			return store.ServiceRule{}, err
		}
		target = fmt.Sprintf("127.0.0.1:%d", tp)
	}
	return store.ServiceRule{
		Name:       name,
		ListenPort: lp,
		Target:     target,
		Protocol:   proto,
		Enabled:    true,
	}, nil
}
