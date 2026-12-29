package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/tailcat-easy/tailcat-easy/core/control"
)

func newExecCmd(gf *globalFlags) *cobra.Command {
	var (
		cwd        string
		timeoutSec int
	)
	cmd := &cobra.Command{
		Use:   "exec <peer> <command...>",
		Short: "Run a command on a paired device that has opted into Remote Control",
		Long: `Run a command on a paired device that has opted into Remote Control.

A single command argument is passed verbatim to the remote shell (/bin/sh -c
on Linux/macOS/Android, PowerShell on Windows), so shell syntax works:

  tailcat-easy exec home-pc "ls -la ~ | head"

Multiple arguments are quoted individually for the remote shell, preserving
spaces and special characters in each argument:

  tailcat-easy exec home-pc -- ls -la "my dir"

The local process exits with the remote command's exit status.`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			cc, peer, err := n.ControlClient(args[0])
			if err != nil {
				return err
			}
			remotePlatform := ""
			if peer != nil {
				remotePlatform = peer.Platform
			}
			sigCtx, stop := signalContext()
			defer stop()
			wait := 45 * time.Second
			if timeoutSec > 0 {
				wait = time.Duration(timeoutSec+15) * time.Second
			}
			ctx, cancel := context.WithTimeout(sigCtx, wait)
			defer cancel()

			res, err := cc.Exec(ctx, control.ExecParams{
				Command:    buildRemoteCommand(args[1:], remotePlatform),
				Shell:      true,
				Cwd:        cwd,
				TimeoutSec: timeoutSec,
			})
			if err != nil {
				return err
			}
			if res.Stdout != "" {
				fmt.Fprint(os.Stdout, res.Stdout)
			}
			if res.Stderr != "" {
				fmt.Fprint(os.Stderr, res.Stderr)
			}
			if res.TimedOut {
				return errors.New("remote command timed out")
			}
			if res.ExitCode != 0 {
				code := res.ExitCode
				if code < 0 || code > 255 {
					code = 1
				}
				return &exitCodeError{code: code}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory on remote device")
	cmd.Flags().IntVar(&timeoutSec, "timeout", 30, "command timeout in seconds (max 300)")
	return cmd
}

func newInfoCmd(gf *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "info <peer>",
		Short: "Show system information from a paired device that has opted into Remote Control",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			cc, _, err := n.ControlClient(args[0])
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			info, err := cc.SysInfo(ctx)
			if err != nil {
				return err
			}
			fmt.Printf("Device:    %s (%s)\n", info.DeviceName, info.Hostname)
			fmt.Printf("Platform:  %s/%s (%d CPUs)\n", info.OS, info.Arch, info.NumCPU)
			fmt.Printf("Shell:     %s\n", info.DefaultShell)
			fmt.Printf("Home:      %s\n", info.HomeDir)
			fmt.Printf("Cwd:       %s\n", info.Cwd)
			fmt.Printf("Uptime:    %ds (PID %d)\n", info.UptimeSec, info.PID)
			fmt.Printf("Methods:   %s\n", strings.Join(info.Methods, ", "))
			return nil
		},
	}
}

func newLSCmd(gf *globalFlags) *cobra.Command {
	var showHidden bool
	cmd := &cobra.Command{
		Use:   "ls <peer> [path]",
		Short: "List files on a paired device that has opted into Remote Control",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			cc, _, err := n.ControlClient(args[0])
			if err != nil {
				return err
			}
			path := ""
			if len(args) > 1 {
				path = args[1]
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			res, err := cc.ListDir(ctx, control.ListDirParams{
				Path:       path,
				ShowHidden: showHidden,
			})
			if err != nil {
				return err
			}
			fmt.Printf("Path: %s\n", res.Path)
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "MODE\tSIZE\tMODIFIED\tNAME")
			for _, e := range res.Entries {
				name := e.Name
				if e.IsDir {
					name += "/"
				}
				fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", e.Mode, e.Size, e.ModTime, name)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVarP(&showHidden, "all", "a", false, "include hidden dotfiles")
	return cmd
}

func newCatCmd(gf *globalFlags) *cobra.Command {
	var maxBytes int
	cmd := &cobra.Command{
		Use:   "cat <peer> <remote-path>",
		Short: "Read a file from a paired device that has opted into Remote Control",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := openNode(gf)
			if err != nil {
				return err
			}
			defer n.Close()

			cc, _, err := n.ControlClient(args[0])
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()

			res, err := cc.ReadFile(ctx, control.ReadFileParams{
				Path:     args[1],
				MaxBytes: maxBytes,
			})
			if err != nil {
				return err
			}
			if res.Encoding == "base64" {
				fmt.Fprintf(os.Stderr, "[binary file encoded as base64, %d bytes]\n", res.Size)
			}
			fmt.Print(res.Content)
			if res.Truncated {
				fmt.Fprintf(os.Stderr, "\n[truncated at %d of %d bytes]\n", len(res.Content), res.Size)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&maxBytes, "max-bytes", 0, "maximum bytes to read (default 1 MiB, max 8 MiB)")
	return cmd
}

// buildRemoteCommand turns the command arguments given to `exec` into a single
// shell command string for the remote device. A single argument is treated as
// a ready-made shell expression and passed through unchanged. Multiple
// arguments are quoted individually for the remote platform's shell (see
// control.buildShellCmd: PowerShell on Windows, POSIX sh elsewhere) so that
// arguments containing spaces or shell metacharacters survive intact.
func buildRemoteCommand(args []string, remotePlatform string) string {
	if len(args) == 1 {
		return args[0]
	}
	windows := strings.HasPrefix(strings.ToLower(strings.TrimSpace(remotePlatform)), "windows")
	parts := make([]string, len(args))
	for i, a := range args {
		if windows {
			parts[i] = powershellQuote(a)
		} else {
			parts[i] = posixQuote(a)
		}
	}
	if windows && parts[0] != args[0] {
		// A quoted first token is a string literal in PowerShell; use the call
		// operator to invoke it as a command.
		return "& " + strings.Join(parts, " ")
	}
	return strings.Join(parts, " ")
}

// posixQuote quotes s for a POSIX shell, leaving plainly safe words unquoted.
func posixQuote(s string) string {
	if s == "" {
		return "''"
	}
	if isSafeShellWord(s, "_@%+=:,./-") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// powershellQuote quotes s as a PowerShell verbatim (single-quoted) string,
// in which no variable or subexpression expansion occurs. PowerShell also
// treats typographic single quotes as quote characters, so those are doubled
// as well.
func powershellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if isSafeShellWord(s, "_./:\\-") {
		return s
	}
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\'', '\u2018', '\u2019', '\u201a', '\u201b':
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}

func isSafeShellWord(s, extra string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r < 0x80 && strings.ContainsRune(extra, r):
		default:
			return false
		}
	}
	return true
}
