// Package mcp exposes paired Easy Tailcat devices as a Model Context Protocol
// (MCP) stdio JSON-RPC 2.0 server so AI agents running on the user's computer
// can discover paired devices, forward ports, and—on devices where the user
// explicitly opted into Remote Control—run commands and read/write files.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/control"
	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
	"github.com/tailcat-easy/tailcat-easy/core/version"
)

const (
	serverName      = "easy-tailcat"
	protocolVersion = "2024-11-05"
)

// Server runs an MCP stdio server backed by an Easy Tailcat Node.
type Server struct {
	node *node.Node

	// mu guards fwdSeq, forwards, and closed. Tool handlers run concurrently.
	mu       sync.Mutex
	fwdSeq   int
	forwards map[string]*sessionForward
	closed   bool
}

type sessionForward struct {
	ID         string `json:"id"`
	Peer       string `json:"peer"`
	LocalAddr  string `json:"local_addr"`
	RemotePort uint16 `json:"remote_port"`

	handle *tunnel.ForwardHandle
	cancel context.CancelFunc
}

// NewServer creates an MCP Server over n.
func NewServer(n *node.Node) *Server {
	return &Server{
		node:     n,
		forwards: make(map[string]*sessionForward),
	}
}

// Close tears down all dynamic port forwards created during this MCP session.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	fwds := make([]*sessionForward, 0, len(s.forwards))
	for k, f := range s.forwards {
		fwds = append(fwds, f)
		delete(s.forwards, k)
	}
	s.mu.Unlock()

	for _, f := range fwds {
		f.cancel()
		_ = f.handle.Close()
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

const (
	// maxMessageBytes limits a single inbound MCP JSON-RPC line. It is larger
	// than control.MaxFrameBytes because JSON string escaping can inflate
	// device_write_file content well beyond its raw size.
	maxMessageBytes = 4 * control.MaxFrameBytes

	// eofGracePeriod is how long in-flight requests may keep running after the
	// client closes stdin before they are cancelled.
	eofGracePeriod = 2 * time.Second

	// shutdownWaitTimeout bounds how long Serve waits for cancelled handlers
	// to return before giving up on them.
	shutdownWaitTimeout = 5 * time.Second
)

type inflightRequest struct {
	cancel context.CancelFunc
	// cancelledByClient is set when the client sent notifications/cancelled
	// for this request; per the MCP spec no response is sent in that case.
	cancelledByClient atomic.Bool
}

type inboundLine struct {
	data    []byte
	tooLong bool
}

// Serve processes newline-delimited JSON-RPC 2.0 MCP messages from in and
// writes responses to out until EOF or ctx cancellation.
//
// Each request is handled in its own goroutine so a slow tool call (e.g.
// pair_device or a long device_run_command) never blocks ping, tools/list, or
// other tool calls. Responses are written atomically (one JSON line per
// response) and may be delivered out of order, as JSON-RPC permits. Clients
// can abort an in-flight request with notifications/cancelled.
//
// When ctx is cancelled (e.g. SIGINT/SIGTERM) all in-flight requests are
// cancelled immediately and Serve returns nil. When in reaches EOF, in-flight
// requests get a short grace period to finish and are then cancelled.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	defer s.Close()

	rootCtx, cancelRoot := context.WithCancel(ctx)
	defer cancelRoot()

	var (
		writeMu  sync.Mutex
		writeErr error
		stopped  bool
	)
	send := func(resp rpcResponse) {
		b, err := json.Marshal(resp)
		if err != nil {
			b, _ = json.Marshal(rpcResponse{
				JSONRPC: "2.0",
				ID:      resp.ID,
				Error:   &rpcError{Code: -32603, Message: "marshal response: " + err.Error()},
			})
		}
		b = append(b, '\n')
		writeMu.Lock()
		defer writeMu.Unlock()
		if stopped || writeErr != nil {
			return
		}
		if _, err := out.Write(b); err != nil {
			writeErr = err
			cancelRoot()
		}
	}

	var (
		inflightMu sync.Mutex
		inflight   = make(map[string]*inflightRequest)
		wg         sync.WaitGroup
	)

	// Read stdin in a separate goroutine so ctx cancellation is observed even
	// while blocked on a read.
	lines := make(chan inboundLine)
	readDone := make(chan struct{})
	var readErr error
	go func() {
		defer close(lines)
		br := bufio.NewReaderSize(in, 64*1024)
		for {
			data, tooLong, err := readMessageLine(br, maxMessageBytes)
			if len(data) > 0 || tooLong {
				select {
				case lines <- inboundLine{data: data, tooLong: tooLong}:
				case <-readDone:
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr = err
				}
				return
			}
		}
	}()

	handleLine := func(raw []byte) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			return
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			send(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			return
		}

		if req.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if err := json.Unmarshal(req.Params, &p); err == nil && len(p.RequestID) > 0 {
				key := requestKey(p.RequestID)
				inflightMu.Lock()
				ir := inflight[key]
				inflightMu.Unlock()
				if ir != nil {
					ir.cancelledByClient.Store(true)
					ir.cancel()
				}
			}
			return
		}

		// JSON-RPC notifications omit "id" (or send null) and expect no reply.
		isNotification := len(req.ID) == 0 || string(req.ID) == "null" || strings.HasPrefix(req.Method, "notifications/")
		if isNotification {
			return
		}

		key := requestKey(req.ID)
		reqCtx, cancel := context.WithCancel(rootCtx)
		ir := &inflightRequest{cancel: cancel}
		inflightMu.Lock()
		inflight[key] = ir
		inflightMu.Unlock()

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				cancel()
				inflightMu.Lock()
				if inflight[key] == ir {
					delete(inflight, key)
				}
				inflightMu.Unlock()
			}()

			resp := s.safeHandleRequest(reqCtx, req)
			if ir.cancelledByClient.Load() {
				return
			}
			send(resp)
		}()
	}

	eof := false
loop:
	for {
		select {
		case <-rootCtx.Done():
			break loop
		case ln, ok := <-lines:
			if !ok {
				eof = true
				break loop
			}
			if ln.tooLong {
				send(rpcResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &rpcError{Code: -32600, Message: fmt.Sprintf("request exceeds max message size of %d bytes", maxMessageBytes)},
				})
				continue
			}
			handleLine(ln.data)
		}
	}
	close(readDone)

	allDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(allDone)
	}()

	if eof && rootCtx.Err() == nil {
		// Client closed stdin: let in-flight requests finish briefly, then cancel.
		select {
		case <-allDone:
		case <-rootCtx.Done():
		case <-time.After(eofGracePeriod):
		}
	}
	cancelRoot()
	select {
	case <-allDone:
	case <-time.After(shutdownWaitTimeout):
	}

	writeMu.Lock()
	stopped = true
	err := writeErr
	writeMu.Unlock()
	if err != nil {
		return err
	}
	if eof && readErr != nil && ctx.Err() == nil {
		return readErr
	}
	return nil
}

// readMessageLine reads one '\n'-terminated line of at most max bytes. Longer
// lines are consumed and discarded, reported with tooLong=true.
func readMessageLine(br *bufio.Reader, max int) (line []byte, tooLong bool, err error) {
	for {
		chunk, rerr := br.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(chunk) > max {
				tooLong = true
				line = nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		return line, tooLong, rerr
	}
}

// requestKey normalizes a JSON-RPC id (string or number) into a map key.
func requestKey(id json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, id); err != nil {
		return string(bytes.TrimSpace(id))
	}
	return buf.String()
}

func (s *Server) safeHandleRequest(ctx context.Context, req rpcRequest) (resp rpcResponse) {
	defer func() {
		if r := recover(); r != nil {
			resp = rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32603, Message: fmt.Sprintf("internal error: %v", r)},
			}
		}
	}()
	return s.handleRequest(ctx, req)
}

func (s *Server) handleRequest(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    serverName,
					"version": version.Current(),
				},
			},
		}

	case "ping":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolDefinitions(),
			},
		}

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()},
			}
		}
		res := s.callTool(ctx, params.Name, params.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func toolDefinitions() []toolDef {
	return []toolDef{
		{
			Name:        "list_devices",
			Description: "List all paired Easy Tailcat devices, their platforms, capabilities (all_ports, exit_node, remote_control), and exposed service hints.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "pair_device",
			Description: "Pair with a remote Easy Tailcat device using a one-time short code (e.g. 12-483920) shown on that device. Saves the paired device locally so you can immediately ping, forward ports, or control it (when Remote Control is enabled on the target device).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":  map[string]any{"type": "string", "description": "One-time pairing short code shown on the remote device (e.g. 12-483920)"},
					"alias": map[string]any{"type": "string", "description": "Optional friendly alias for this device (e.g. home-pc, my-vps)"},
				},
				"required": []string{"code"},
			},
		},
		{
			Name:        "ping_device",
			Description: "Test connectivity to a paired Easy Tailcat device and report direct P2P vs DERP relay latency.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer": map[string]any{"type": "string", "description": "Paired device name or node public key"},
				},
				"required": []string{"peer"},
			},
		},
		{
			Name:        "device_sys_info",
			Description: "Query OS, architecture, hostname, home directory, CPU count, and shell on a paired device. Requires opt-in Remote Control enabled on that device.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer": map[string]any{"type": "string", "description": "Paired device name or node public key"},
				},
				"required": []string{"peer"},
			},
		},
		{
			Name:        "device_run_command",
			Description: "Execute a shell command on a paired device and return exit_code, stdout, stderr, and duration_ms. Requires opt-in Remote Control enabled and authorized for this client on the target device.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer":        map[string]any{"type": "string", "description": "Paired device name or node public key"},
					"command":     map[string]any{"type": "string", "description": "Command or shell expression to run"},
					"cwd":         map[string]any{"type": "string", "description": "Optional working directory on the remote device"},
					"timeout_sec": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 30, max 300)"},
				},
				"required": []string{"peer", "command"},
			},
		},
		{
			Name:        "device_list_files",
			Description: "List files and directories at path on a paired device (defaults to user home directory). Requires opt-in Remote Control on the target device.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer":        map[string]any{"type": "string", "description": "Paired device name or node public key"},
					"path":        map[string]any{"type": "string", "description": "Remote directory path (supports ~)"},
					"show_hidden": map[string]any{"type": "boolean", "description": "Include dotfiles when true"},
				},
				"required": []string{"peer"},
			},
		},
		{
			Name:        "device_read_file",
			Description: "Read a file from a paired device (returned as utf8 text or base64 for binary files). Requires opt-in Remote Control on the target device.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer":      map[string]any{"type": "string", "description": "Paired device name or node public key"},
					"path":      map[string]any{"type": "string", "description": "Remote file path (supports ~)"},
					"offset":    map[string]any{"type": "integer", "description": "Optional byte offset"},
					"max_bytes": map[string]any{"type": "integer", "description": "Optional max bytes to read (default 1 MiB, max 8 MiB)"},
				},
				"required": []string{"peer", "path"},
			},
		},
		{
			Name:        "device_write_file",
			Description: "Write or append content to a file on a paired device. Requires opt-in Remote Control on the target device.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer":          map[string]any{"type": "string", "description": "Paired device name or node public key"},
					"path":          map[string]any{"type": "string", "description": "Remote file path (supports ~)"},
					"content":       map[string]any{"type": "string", "description": "UTF-8 text or base64-encoded bytes"},
					"encoding":      map[string]any{"type": "string", "enum": []string{"utf8", "base64"}, "description": "Payload encoding (default utf8)"},
					"append":        map[string]any{"type": "boolean", "description": "Append to existing file instead of overwriting"},
					"mkdir_parents": map[string]any{"type": "boolean", "description": "Create parent directories automatically"},
				},
				"required": []string{"peer", "path", "content"},
			},
		},
		{
			Name:        "forward_port",
			Description: "Open a local loopback TCP forward (127.0.0.1:<port>) to a remote port on a paired device (for example Android ADB 5555, SSH 22, web UI 8080, or databases).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"peer":        map[string]any{"type": "string", "description": "Paired device name or node public key"},
					"remote_port": map[string]any{"type": "integer", "description": "Target TCP port on the remote device (1..65535)"},
					"local_port":  map[string]any{"type": "integer", "description": "Optional local loopback port (0 or omitted picks a free ephemeral port)"},
				},
				"required": []string{"peer", "remote_port"},
			},
		},
		{
			Name:        "list_forwards",
			Description: "List active local TCP port forwards opened in this MCP session.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "stop_forward",
			Description: "Close an active local TCP port forward by forward_id.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"forward_id": map[string]any{"type": "string", "description": "Forward ID returned by forward_port"},
				},
				"required": []string{"forward_id"},
			},
		},
	}
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) toolCallResult {
	switch name {
	case "list_devices":
		_, _ = s.node.Store().ReloadIfChanged()
		peers := s.node.Store().ListPeers()
		type peerSummary struct {
			Name          string              `json:"name"`
			Platform      string              `json:"platform"`
			Connectable   bool                `json:"connectable"`
			Capabilities  []string            `json:"capabilities,omitempty"`
			Services      []store.ServiceHint `json:"services,omitempty"`
			NodePublicKey string              `json:"node_public_key"`
		}
		out := make([]peerSummary, 0, len(peers))
		for _, p := range peers {
			out = append(out, peerSummary{
				Name:          p.Name,
				Platform:      p.Platform,
				Connectable:   strings.TrimSpace(p.TailcatAddr) != "",
				Capabilities:  p.Capabilities,
				Services:      p.Services,
				NodePublicKey: p.NodePublicKey,
			})
		}
		return jsonToolOK(map[string]any{"devices": out})

	case "pair_device":
		var a struct {
			Code  string `json:"code"`
			Alias string `json:"alias"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		code := strings.ToLower(strings.Join(strings.Fields(a.Code), ""))
		if code == "" {
			return toolErr(fmt.Errorf("pairing code is required (e.g. 12-483920)"))
		}
		_, _ = s.node.Store().ReloadIfChanged()
		pctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		outcome, err := s.node.PairJoin(pctx, code, node.PairOptions{
			Alias:               strings.TrimSpace(a.Alias),
			AdvertiseServerAddr: false,
		})
		if err != nil {
			return toolErr(err)
		}
		p := outcome.Peer
		rcAdvertised := false
		for _, cap := range p.Capabilities {
			if cap == "remote_control" {
				rcAdvertised = true
				break
			}
		}
		resp := map[string]any{
			"paired":               true,
			"name":                 p.Name,
			"platform":             p.Platform,
			"connectable":          strings.TrimSpace(p.TailcatAddr) != "",
			"capabilities":         p.Capabilities,
			"remote_control_ready": rcAdvertised,
			"services":             p.Services,
			"node_public_key":      p.NodePublicKey,
		}
		if !rcAdvertised {
			resp["hint"] = "Paired successfully. To run commands or access files, make sure Remote Control is enabled on the target device and this client is granted control permission."
		}
		return jsonToolOK(resp)

	case "ping_device":
		var a struct {
			Peer string `json:"peer"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		info, err := s.node.Clients().PingPeer(pctx, a.Peer)
		if err != nil {
			return toolErr(err)
		}
		return jsonToolOK(info)

	case "device_sys_info":
		var a struct {
			Peer string `json:"peer"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		cc, _, err := s.node.ControlClient(a.Peer)
		if err != nil {
			return toolErr(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		info, err := cc.SysInfo(cctx)
		if err != nil {
			return toolErr(err)
		}
		return jsonToolOK(info)

	case "device_run_command":
		var a struct {
			Peer       string `json:"peer"`
			Command    string `json:"command"`
			Cwd        string `json:"cwd"`
			TimeoutSec int    `json:"timeout_sec"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		cc, _, err := s.node.ControlClient(a.Peer)
		if err != nil {
			return toolErr(err)
		}
		wait := 45 * time.Second
		if a.TimeoutSec > 0 {
			wait = time.Duration(a.TimeoutSec+15) * time.Second
		}
		cctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		res, err := cc.Exec(cctx, control.ExecParams{
			Command:    a.Command,
			Shell:      true,
			Cwd:        a.Cwd,
			TimeoutSec: a.TimeoutSec,
		})
		if err != nil {
			return toolErr(err)
		}
		return jsonToolOK(res)

	case "device_list_files":
		var a struct {
			Peer       string `json:"peer"`
			Path       string `json:"path"`
			ShowHidden bool   `json:"show_hidden"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		cc, _, err := s.node.ControlClient(a.Peer)
		if err != nil {
			return toolErr(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		res, err := cc.ListDir(cctx, control.ListDirParams{
			Path:       a.Path,
			ShowHidden: a.ShowHidden,
		})
		if err != nil {
			return toolErr(err)
		}
		return jsonToolOK(res)

	case "device_read_file":
		var a struct {
			Peer     string `json:"peer"`
			Path     string `json:"path"`
			Offset   int64  `json:"offset"`
			MaxBytes int    `json:"max_bytes"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		cc, _, err := s.node.ControlClient(a.Peer)
		if err != nil {
			return toolErr(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		res, err := cc.ReadFile(cctx, control.ReadFileParams{
			Path:     a.Path,
			Offset:   a.Offset,
			MaxBytes: a.MaxBytes,
		})
		if err != nil {
			return toolErr(err)
		}
		return jsonToolOK(res)

	case "device_write_file":
		var a struct {
			Peer         string `json:"peer"`
			Path         string `json:"path"`
			Content      string `json:"content"`
			Encoding     string `json:"encoding"`
			Append       bool   `json:"append"`
			MkdirParents bool   `json:"mkdir_parents"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		cc, _, err := s.node.ControlClient(a.Peer)
		if err != nil {
			return toolErr(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		res, err := cc.WriteFile(cctx, control.WriteFileParams{
			Path:         a.Path,
			Content:      a.Content,
			Encoding:     a.Encoding,
			Append:       a.Append,
			MkdirParents: a.MkdirParents,
		})
		if err != nil {
			return toolErr(err)
		}
		return jsonToolOK(res)

	case "forward_port":
		var a struct {
			Peer       string `json:"peer"`
			RemotePort int    `json:"remote_port"`
			LocalPort  int    `json:"local_port"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		if a.RemotePort < 1 || a.RemotePort > 65535 {
			return toolErr(fmt.Errorf("remote_port must be 1..65535"))
		}
		if a.LocalPort < 0 || a.LocalPort > 65535 {
			return toolErr(fmt.Errorf("local_port must be 0..65535"))
		}
		localAddr := fmt.Sprintf("127.0.0.1:%d", a.LocalPort)
		fctx, cancel := context.WithCancel(context.Background())
		h, err := s.node.ForwardTCP(fctx, a.Peer, localAddr, uint16(a.RemotePort))
		if err != nil {
			cancel()
			return toolErr(err)
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			cancel()
			_ = h.Close()
			return toolErr(fmt.Errorf("MCP session is shutting down"))
		}
		s.fwdSeq++
		id := fmt.Sprintf("fwd-%d", s.fwdSeq)
		sf := &sessionForward{
			ID:         id,
			Peer:       h.PeerName,
			LocalAddr:  h.LocalAddr,
			RemotePort: uint16(a.RemotePort),
			handle:     h,
			cancel:     cancel,
		}
		s.forwards[id] = sf
		s.mu.Unlock()
		return jsonToolOK(sf)

	case "list_forwards":
		s.mu.Lock()
		list := make([]*sessionForward, 0, len(s.forwards))
		for _, f := range s.forwards {
			list = append(list, f)
		}
		s.mu.Unlock()
		slices.SortFunc(list, func(a, b *sessionForward) int {
			return strings.Compare(a.ID, b.ID)
		})
		return jsonToolOK(map[string]any{"forwards": list})

	case "stop_forward":
		var a struct {
			ForwardID string `json:"forward_id"`
		}
		if err := json.Unmarshal(rawArgs, &a); err != nil {
			return toolErr(err)
		}
		s.mu.Lock()
		sf, ok := s.forwards[a.ForwardID]
		if ok {
			delete(s.forwards, a.ForwardID)
		}
		s.mu.Unlock()
		if !ok {
			return toolErr(fmt.Errorf("forward %q not found", a.ForwardID))
		}
		sf.cancel()
		_ = sf.handle.Close()
		return jsonToolOK(map[string]any{"stopped": a.ForwardID})

	default:
		return toolErr(fmt.Errorf("unknown tool %q", name))
	}
}

func jsonToolOK(v any) toolCallResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return toolErr(err)
	}
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: string(b)}},
	}
}

func toolErr(err error) toolCallResult {
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: err.Error()}},
		IsError: true,
	}
}
