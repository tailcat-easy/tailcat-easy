//go:build !android

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/control"
	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/internal/rendezvousservertest"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/logger"
)

func startEchoServer(t *testing.T, prefix string) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 1024)
				n, err := conn.Read(buf)
				if n > 0 && err == nil {
					_, _ = conn.Write([]byte(prefix + string(buf[:n])))
				}
			}(c)
		}
	}()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

func TestOptInRemoteControlAndMCPEndToEnd(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	echoPort := startEchoServer(t, "mcp-fwd:")

	// Target device (Server) — Remote Control defaults to OFF (opt-in).
	stSrv, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stSrv.SetIdentityMeta("work-pc", "linux")
	if stSrv.Snapshot().Settings.AllowRemoteControl {
		t.Fatal("expected AllowRemoteControl to default to false (opt-in)")
	}
	srvNode := node.New(stSrv, node.Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = srvNode.Close() })
	if _, err := srvNode.StartServer(ctx); err != nil {
		t.Fatalf("StartServer: %v", err)
	}

	// AI host machine (Client).
	stCli, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stCli.SetIdentityMeta("ai-laptop", "linux")
	cliNode := node.New(stCli, node.Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = cliNode.Close() })

	// Start MCP stdio server over io.Pipe BEFORE pairing, then pair via MCP pair_device!
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	mcpSrv := NewServer(cliNode)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- mcpSrv.Serve(ctx, inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		<-serveDone
	})

	reader := bufio.NewReader(outR)
	callMCP := func(id int, method string, params any) rpcResponse {
		t.Helper()
		rawParams, _ := json.Marshal(params)
		req := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  json.RawMessage(rawParams),
		}
		b, _ := json.Marshal(req)
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write MCP request %s: %v", method, err)
		}
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read MCP response %s: %v", method, err)
		}
		var resp rpcResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("decode MCP response: %v (%s)", err, string(line))
		}
		return resp
	}

	callTool := func(id int, name string, args map[string]any) toolCallResult {
		t.Helper()
		resp := callMCP(id, "tools/call", map[string]any{
			"name":      name,
			"arguments": args,
		})
		if resp.Error != nil {
			t.Fatalf("MCP protocol error on %s: %+v", name, resp.Error)
		}
		b, _ := json.Marshal(resp.Result)
		var out toolCallResult
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("decode toolCallResult: %v", err)
		}
		return out
	}

	// 1. Handshake & tool discovery.
	initResp := callMCP(1, "initialize", map[string]any{"protocolVersion": protocolVersion})
	if initResp.Error != nil {
		t.Fatalf("initialize failed: %+v", initResp.Error)
	}
	listToolsResp := callMCP(2, "tools/list", map[string]any{})
	if listToolsResp.Error != nil {
		t.Fatalf("tools/list failed: %+v", listToolsResp.Error)
	}

	// 1b. Pair srvNode and cliNode directly through the MCP pair_device tool!
	codeCh := make(chan string, 1)
	hostErrCh := make(chan error, 1)
	go func() {
		_, err := srvNode.PairHost(ctx, node.PairOptions{
			OnCode: func(code string) { codeCh <- code },
		})
		hostErrCh <- err
	}()
	shortCode := <-codeCh

	pairRes := callTool(20, "pair_device", map[string]any{
		"code": shortCode,
	})
	if pairRes.IsError || !strings.Contains(pairRes.Content[0].Text, `"name": "work-pc"`) {
		t.Fatalf("pair_device via MCP failed: %+v", pairRes)
	}
	if err := <-hostErrCh; err != nil {
		t.Fatalf("PairHost failed: %v", err)
	}

	// 2. list_devices finds newly paired work-pc.
	devsRes := callTool(3, "list_devices", map[string]any{})
	if devsRes.IsError || !strings.Contains(devsRes.Content[0].Text, "work-pc") {
		t.Fatalf("expected work-pc in list_devices, got %+v", devsRes)
	}

	// 3. Before opt-in: remote control MUST be denied!
	denied1 := callTool(4, "device_run_command", map[string]any{
		"peer":    "work-pc",
		"command": "echo should-not-run",
	})
	if !denied1.IsError || !strings.Contains(denied1.Content[0].Text, "disabled") {
		t.Fatalf("expected denied before opt-in, got %+v", denied1)
	}

	// 4. Master switch ON alone (without per-peer grant) MUST still be denied!
	if err := stSrv.UpdateSettings(func(s *store.Settings) { s.AllowRemoteControl = true }); err != nil {
		t.Fatal(err)
	}
	denied2 := callTool(5, "device_sys_info", map[string]any{"peer": "work-pc"})
	if !denied2.IsError || !strings.Contains(denied2.Content[0].Text, "disabled") {
		t.Fatalf("expected denied when peer lacks per-peer grant, got %+v", denied2)
	}

	// 5. Grant per-peer remote control to ai-laptop -> all control tools succeed!
	if _, err := stSrv.UpdatePeerPolicy("ai-laptop", func(p *store.PeerPolicy) {
		p.AllowRemoteControl = true
	}); err != nil {
		t.Fatal(err)
	}

	infoRes := callTool(6, "device_sys_info", map[string]any{"peer": "work-pc"})
	if infoRes.IsError || !strings.Contains(infoRes.Content[0].Text, `"device_name": "work-pc"`) {
		t.Fatalf("device_sys_info failed: %+v", infoRes)
	}

	execRes := callTool(7, "device_run_command", map[string]any{
		"peer":    "work-pc",
		"command": "printf easy-tailcat-ai",
	})
	if execRes.IsError {
		t.Fatalf("device_run_command failed: %+v", execRes)
	}
	var parsedExec control.ExecResult
	if err := json.Unmarshal([]byte(execRes.Content[0].Text), &parsedExec); err != nil {
		t.Fatalf("parse ExecResult: %v", err)
	}
	if parsedExec.ExitCode != 0 || parsedExec.Stdout != "easy-tailcat-ai" {
		t.Fatalf("unexpected ExecResult: %+v", parsedExec)
	}

	// Write + Read + List file via MCP
	testFile := filepath.Join(t.TempDir(), "ai-dir", "hello.txt")
	wRes := callTool(8, "device_write_file", map[string]any{
		"peer":          "work-pc",
		"path":          testFile,
		"content":       "written-by-ai",
		"mkdir_parents": true,
	})
	if wRes.IsError {
		t.Fatalf("device_write_file failed: %+v", wRes)
	}
	rRes := callTool(9, "device_read_file", map[string]any{
		"peer": "work-pc",
		"path": testFile,
	})
	if rRes.IsError || !strings.Contains(rRes.Content[0].Text, "written-by-ai") {
		t.Fatalf("device_read_file failed: %+v", rRes)
	}
	lsRes := callTool(10, "device_list_files", map[string]any{
		"peer": "work-pc",
		"path": filepath.Dir(testFile),
	})
	if lsRes.IsError || !strings.Contains(lsRes.Content[0].Text, "hello.txt") {
		t.Fatalf("device_list_files failed: %+v", lsRes)
	}

	// 6. Dynamic port forward via MCP (e.g. ADB 5555 or any service port).
	fwdRes := callTool(11, "forward_port", map[string]any{
		"peer":        "work-pc",
		"remote_port": int(echoPort),
	})
	if fwdRes.IsError {
		t.Fatalf("forward_port failed: %+v", fwdRes)
	}
	var sf sessionForward
	if err := json.Unmarshal([]byte(fwdRes.Content[0].Text), &sf); err != nil {
		t.Fatalf("parse sessionForward: %v", err)
	}
	c, err := net.DialTimeout("tcp", sf.LocalAddr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial forwarded port %s: %v", sf.LocalAddr, err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte("ping"))
	buf := make([]byte, 32)
	nRead, rErr := c.Read(buf)
	_ = c.Close()
	if rErr != nil || string(buf[:nRead]) != "mcp-fwd:ping" {
		t.Fatalf("unexpected forwarded echo: %q err=%v", string(buf[:nRead]), rErr)
	}

	stopRes := callTool(12, "stop_forward", map[string]any{"forward_id": sf.ID})
	if stopRes.IsError {
		t.Fatalf("stop_forward failed: %+v", stopRes)
	}

	// 7. Turning master switch OFF immediately blocks further commands without server restart!
	if err := stSrv.UpdateSettings(func(s *store.Settings) { s.AllowRemoteControl = false }); err != nil {
		t.Fatal(err)
	}
	denied3 := callTool(13, "device_run_command", map[string]any{
		"peer":    "work-pc",
		"command": "echo blocked-again",
	})
	if !denied3.IsError || !strings.Contains(denied3.Content[0].Text, "disabled") {
		t.Fatalf("expected immediate denial after disabling master switch, got %+v", denied3)
	}
}

// mcpTestHarness drives Server.Serve over in-memory pipes.
type mcpTestHarness struct {
	t         *testing.T
	inW       *io.PipeWriter
	responses chan rpcResponse
	serveDone chan error
}

func startMCPHarness(t *testing.T, ctx context.Context, srv *Server) *mcpTestHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	h := &mcpTestHarness{
		t:         t,
		inW:       inW,
		responses: make(chan rpcResponse, 16),
		serveDone: make(chan error, 1),
	}
	go func() {
		h.serveDone <- srv.Serve(ctx, inR, outW)
		_ = outW.Close()
	}()
	go func() {
		defer close(h.responses)
		br := bufio.NewReader(outR)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var resp rpcResponse
			if err := json.Unmarshal(line, &resp); err != nil {
				t.Errorf("decode MCP response: %v (%s)", err, line)
				return
			}
			h.responses <- resp
		}
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return h
}

func (h *mcpTestHarness) send(msg map[string]any) {
	h.t.Helper()
	msg["jsonrpc"] = "2.0"
	b, _ := json.Marshal(msg)
	if _, err := h.inW.Write(append(b, '\n')); err != nil {
		h.t.Fatalf("write MCP message: %v", err)
	}
}

func (h *mcpTestHarness) next(timeout time.Duration) rpcResponse {
	h.t.Helper()
	select {
	case resp, ok := <-h.responses:
		if !ok {
			h.t.Fatal("MCP output closed unexpectedly")
		}
		return resp
	case <-time.After(timeout):
		h.t.Fatal("timed out waiting for MCP response")
	}
	return rpcResponse{}
}

func TestMCPConcurrentRequestsAndCancellation(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := node.New(st, node.Options{RendezvousURL: rs.WebSocketURL(), Logf: t.Logf})
	t.Cleanup(func() { _ = n.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	h := startMCPHarness(t, ctx, NewServer(n))

	// A pair_device call for a code nobody is hosting blocks (waiting for the
	// other side) until its context is cancelled.
	h.send(map[string]any{
		"id":     1,
		"method": "tools/call",
		"params": map[string]any{"name": "pair_device", "arguments": map[string]any{"code": "12-483920"}},
	})
	time.Sleep(200 * time.Millisecond)

	// Notifications (no id) never get a reply.
	h.send(map[string]any{"method": "notifications/initialized"})

	// ping and tools/list must not be blocked by the slow pair_device.
	h.send(map[string]any{"id": 2, "method": "ping"})
	if resp := h.next(5 * time.Second); string(resp.ID) != "2" || resp.Error != nil {
		t.Fatalf("expected ping response id=2 while pair_device in flight, got id=%s err=%+v", resp.ID, resp.Error)
	}
	h.send(map[string]any{"id": "list-3", "method": "tools/list"})
	if resp := h.next(5 * time.Second); string(resp.ID) != `"list-3"` || resp.Error != nil {
		t.Fatalf("expected tools/list response id=list-3, got id=%s err=%+v", resp.ID, resp.Error)
	}

	// Cancel the slow request: no response must be sent for it.
	h.send(map[string]any{
		"method": "notifications/cancelled",
		"params": map[string]any{"requestId": 1, "reason": "test"},
	})
	time.Sleep(300 * time.Millisecond)
	h.send(map[string]any{"id": 4, "method": "ping"})
	if resp := h.next(5 * time.Second); string(resp.ID) != "4" {
		t.Fatalf("expected ping response id=4 (cancelled request must not reply), got id=%s", resp.ID)
	}

	// The cancelled handler must have actually returned: on stdin EOF Serve
	// should exit without waiting out the EOF grace period.
	closedAt := time.Now()
	_ = h.inW.Close()
	select {
	case err := <-h.serveDone:
		if err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
		if d := time.Since(closedAt); d >= eofGracePeriod {
			t.Fatalf("Serve took %v after EOF; cancelled pair_device handler still running", d)
		}
	case <-time.After(eofGracePeriod + shutdownWaitTimeout + 5*time.Second):
		t.Fatal("Serve did not return after stdin EOF")
	}
}

func TestMCPServeStopsOnContextCancel(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := node.New(st, node.Options{RendezvousURL: rs.WebSocketURL(), Logf: t.Logf})
	t.Cleanup(func() { _ = n.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := startMCPHarness(t, ctx, NewServer(n))

	h.send(map[string]any{
		"id":     1,
		"method": "tools/call",
		"params": map[string]any{"name": "pair_device", "arguments": map[string]any{"code": "12-483920"}},
	})
	time.Sleep(200 * time.Millisecond)

	// Simulate SIGINT/SIGTERM while stdin stays open and a tool is running.
	cancelledAt := time.Now()
	cancel()
	select {
	case err := <-h.serveDone:
		if err != nil {
			t.Fatalf("Serve returned error on shutdown: %v", err)
		}
		if d := time.Since(cancelledAt); d > 3*time.Second {
			t.Fatalf("Serve took %v to stop after context cancellation", d)
		}
	case <-time.After(shutdownWaitTimeout + 5*time.Second):
		t.Fatal("Serve did not return after context cancellation")
	}
}

func TestReadMessageLineRejectsOversizeAndContinues(t *testing.T) {
	in := strings.NewReader(strings.Repeat("x", 100) + "\n" + `{"ok":true}` + "\n" + "tail")
	br := bufio.NewReaderSize(in, 16)
	line, tooLong, err := readMessageLine(br, 50)
	if err != nil || !tooLong || line != nil {
		t.Fatalf("expected oversize line rejected, got line=%q tooLong=%v err=%v", line, tooLong, err)
	}
	line, tooLong, err = readMessageLine(br, 50)
	if err != nil || tooLong || string(line) != "{\"ok\":true}\n" {
		t.Fatalf("expected next line, got line=%q tooLong=%v err=%v", line, tooLong, err)
	}
	line, tooLong, err = readMessageLine(br, 50)
	if err != io.EOF || tooLong || string(line) != "tail" {
		t.Fatalf("expected final unterminated line with EOF, got line=%q tooLong=%v err=%v", line, tooLong, err)
	}
}
