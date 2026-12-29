package control

import (
	"context"
	"encoding/base64"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newPipeClient(t *testing.T, allow bool) *Client {
	t.Helper()
	return NewClient(func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			if !allow {
				WriteDenied(c2, "remote control is disabled")
				return
			}
			ServeConn(ctx, c2, HandlerConfig{
				DeviceName: "test-host",
				PeerLabel:  "test-client",
			})
		}()
		return c1, nil
	})
}

func TestControlDeniedReturnsStructuredError(t *testing.T) {
	cl := newPipeClient(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := cl.SysInfo(ctx); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled error, got %v", err)
	}
}

func TestControlSysInfoExecAndFilesystem(t *testing.T) {
	cl := newPipeClient(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. SysInfo
	info, err := cl.SysInfo(ctx)
	if err != nil {
		t.Fatalf("SysInfo: %v", err)
	}
	if info.DeviceName != "test-host" || info.OS == "" || info.NumCPU <= 0 || len(info.Methods) == 0 {
		t.Fatalf("unexpected SysInfo: %+v", info)
	}

	// 2. Exec success + non-zero exit code + timeout
	successCmd := "printf hello-ai"
	failureCmd := "echo oops >&2; exit 7"
	timeoutCmd := "sleep 3"
	if runtime.GOOS == "windows" {
		successCmd = "[Console]::Out.Write('hello-ai')"
		failureCmd = "[Console]::Error.WriteLine('oops'); exit 7"
		timeoutCmd = "Start-Sleep -Seconds 3"
	}
	execRes, err := cl.Exec(ctx, ExecParams{Command: successCmd, Shell: true})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if execRes.ExitCode != 0 || execRes.Stdout != "hello-ai" {
		t.Fatalf("unexpected Exec result: %+v", execRes)
	}

	failRes, err := cl.Exec(ctx, ExecParams{Command: failureCmd, Shell: true})
	if err != nil {
		t.Fatalf("Exec non-zero: %v", err)
	}
	if failRes.ExitCode != 7 || !strings.Contains(failRes.Stderr, "oops") {
		t.Fatalf("unexpected non-zero Exec result: %+v", failRes)
	}

	timeoutRes, err := cl.Exec(ctx, ExecParams{Command: timeoutCmd, Shell: true, TimeoutSec: 1})
	if err != nil {
		t.Fatalf("Exec timeout: %v", err)
	}
	if !timeoutRes.TimedOut || timeoutRes.ExitCode != -1 {
		t.Fatalf("expected timed_out=true exit=-1, got %+v", timeoutRes)
	}

	// 3. Filesystem mkdir, write, append, read, binary base64, list
	tmp := t.TempDir()
	nestedFile := filepath.Join(tmp, "sub", "note.txt")
	wRes, err := cl.WriteFile(ctx, WriteFileParams{
		Path:         nestedFile,
		Content:      "line1\n",
		MkdirParents: true,
	})
	if err != nil || wRes.BytesWritten != 6 {
		t.Fatalf("WriteFile: res=%+v err=%v", wRes, err)
	}
	if _, err := cl.WriteFile(ctx, WriteFileParams{
		Path:    nestedFile,
		Content: "line2\n",
		Append:  true,
	}); err != nil {
		t.Fatalf("WriteFile append: %v", err)
	}

	rRes, err := cl.ReadFile(ctx, ReadFileParams{Path: nestedFile})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if rRes.Encoding != "utf8" || rRes.Content != "line1\nline2\n" || rRes.Truncated {
		t.Fatalf("unexpected ReadFile: %+v", rRes)
	}

	// Offset + MaxBytes truncation
	truncRes, err := cl.ReadFile(ctx, ReadFileParams{Path: nestedFile, Offset: 6, MaxBytes: 4})
	if err != nil {
		t.Fatalf("ReadFile slice: %v", err)
	}
	if truncRes.Content != "line" || !truncRes.Truncated {
		t.Fatalf("expected truncated 'line', got %+v", truncRes)
	}

	// Binary round-trip (invalid UTF-8 triggers base64 encoding on read)
	rawBin := []byte{0xff, 0x00, 0xfe, 0x01, 0xaa}
	binPath := filepath.Join(tmp, "sub", "blob.bin")
	if _, err := cl.WriteFile(ctx, WriteFileParams{
		Path:     binPath,
		Content:  base64.StdEncoding.EncodeToString(rawBin),
		Encoding: "base64",
	}); err != nil {
		t.Fatalf("WriteFile base64: %v", err)
	}
	binRead, err := cl.ReadFile(ctx, ReadFileParams{Path: binPath})
	if err != nil {
		t.Fatalf("ReadFile binary: %v", err)
	}
	if binRead.Encoding != "base64" || binRead.Content != base64.StdEncoding.EncodeToString(rawBin) {
		t.Fatalf("unexpected binary read: %+v", binRead)
	}

	// Hidden dotfile + ListDir
	if _, err := cl.WriteFile(ctx, WriteFileParams{
		Path:    filepath.Join(tmp, "sub", ".secret"),
		Content: "hidden",
	}); err != nil {
		t.Fatalf("WriteFile dotfile: %v", err)
	}
	lsRes, err := cl.ListDir(ctx, ListDirParams{Path: filepath.Join(tmp, "sub")})
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(lsRes.Entries) != 2 {
		t.Fatalf("expected 2 visible entries, got %+v", lsRes.Entries)
	}
	lsAll, err := cl.ListDir(ctx, ListDirParams{Path: filepath.Join(tmp, "sub"), ShowHidden: true})
	if err != nil {
		t.Fatalf("ListDir hidden: %v", err)
	}
	if len(lsAll.Entries) != 3 {
		t.Fatalf("expected 3 entries with show_hidden, got %+v", lsAll.Entries)
	}
}

func TestExecTimeoutKillsChildrenHoldingStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	cases := []string{
		"sleep 30 & sleep 30",
		"sleep 30 | cat",
	}
	for _, command := range cases {
		t.Run(command, func(t *testing.T) {
			start := time.Now()
			res, err := handleExec(context.Background(), ExecParams{Command: command, Shell: true, TimeoutSec: 1}, HandlerConfig{Auditf: func(string, ...any) {}})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("handleExec: %v", err)
			}
			if !res.TimedOut || res.ExitCode != -1 {
				t.Fatalf("expected timed_out=true exit=-1, got %+v", res)
			}
			if elapsed > 1*time.Second+execWaitDelay+2*time.Second {
				t.Fatalf("handleExec took %v; timeout did not terminate the process tree", elapsed)
			}
		})
	}
}

func TestExecBackgroundChildDoesNotBlockReturn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	start := time.Now()
	res, err := handleExec(context.Background(), ExecParams{Command: "echo started; sleep 20 &", Shell: true, TimeoutSec: 60}, HandlerConfig{Auditf: func(string, ...any) {}})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("handleExec: %v", err)
	}
	if res.TimedOut || res.ExitCode != 0 || !strings.Contains(res.Stdout, "started") {
		t.Fatalf("unexpected result: %+v", res)
	}
	if elapsed > execWaitDelay+3*time.Second {
		t.Fatalf("handleExec took %v; background child held Run open", elapsed)
	}
}

func TestExecCancelledWhenClientDisconnects(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	served := make(chan time.Duration, 1)
	cl := NewClient(func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			start := time.Now()
			ServeConn(context.Background(), c2, HandlerConfig{DeviceName: "test-host"})
			served <- time.Since(start)
		}()
		return c1, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := cl.Exec(ctx, ExecParams{Command: "sleep 30", Shell: true, TimeoutSec: 60}); err == nil {
		t.Fatal("expected client-side context error")
	}
	select {
	case d := <-served:
		if d > 500*time.Millisecond+execWaitDelay+3*time.Second {
			t.Fatalf("server-side exec ran for %v after client disconnect", d)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("server-side exec was not cancelled after client disconnect")
	}
}

func TestExecCancelledWhenServerClosesConn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	c1, c2 := net.Pipe()
	defer c1.Close()
	served := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		ServeConn(context.Background(), c2, HandlerConfig{DeviceName: "test-host"})
		served <- time.Since(start)
	}()
	go func() {
		// Read and discard whatever the server writes so it never blocks.
		_, _ = io.Copy(io.Discard, c1)
	}()
	if _, err := c1.Write([]byte(`{"v":1,"method":"exec.run","params":{"command":"sleep 30","shell":true,"timeout_sec":60}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	// Simulate core/tunnel revoking the peer: close the server side of the conn.
	_ = c2.Close()
	select {
	case d := <-served:
		if d > 300*time.Millisecond+execWaitDelay+3*time.Second {
			t.Fatalf("server-side exec ran for %v after conn close", d)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("server-side exec was not cancelled after conn close")
	}
}

func TestClientRetriesIdempotentOnTransportError(t *testing.T) {
	var dials int
	var transportErrs int
	cl := NewClient(func(ctx context.Context) (net.Conn, error) {
		dials++
		c1, c2 := net.Pipe()
		if dials == 1 {
			// Simulate DERP drop after request write: drain request then close without response.
			go func() {
				_, _ = readRequest(c2)
				_ = c2.Close()
			}()
			return c1, nil
		}
		go ServeConn(context.Background(), c2, HandlerConfig{DeviceName: "recovered-host"})
		return c1, nil
	}).WithOnTransportError(func(error) {
		transportErrs++
	})

	info, err := cl.SysInfo(context.Background())
	if err != nil {
		t.Fatalf("SysInfo should recover on retry, got: %v", err)
	}
	if info.DeviceName != "recovered-host" {
		t.Fatalf("DeviceName = %q, want recovered-host", info.DeviceName)
	}
	if dials != 2 || transportErrs != 1 {
		t.Fatalf("dials=%d transportErrs=%d, want 2 and 1", dials, transportErrs)
	}
}

func TestClientDoesNotRetryExecAfterWrite(t *testing.T) {
	var dials int
	var transportErrs int
	cl := NewClient(func(ctx context.Context) (net.Conn, error) {
		dials++
		c1, c2 := net.Pipe()
		go func() {
			_, _ = readRequest(c2)
			_ = c2.Close()
		}()
		return c1, nil
	}).WithOnTransportError(func(error) {
		transportErrs++
	})

	_, err := cl.Exec(context.Background(), ExecParams{Command: "echo hi", Shell: true})
	if err == nil {
		t.Fatal("expected error when exec response connection drops")
	}
	if !strings.Contains(err.Error(), "request was sent") {
		t.Fatalf("expected actionable error explaining request was already sent, got: %v", err)
	}
	if dials != 1 {
		t.Fatalf("non-idempotent exec.run must not retry after write: dials=%d, want 1", dials)
	}
	if transportErrs != 1 {
		t.Fatalf("expected onTransportError to fire once, got %d", transportErrs)
	}
}

func TestClientCancellationDoesNotTriggerOnTransportError(t *testing.T) {
	t.Run("explicit cancel", func(t *testing.T) {
		var transportErrs int
		reqReceived := make(chan struct{})
		cl := NewClient(func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				_, _ = readRequest(c2)
				close(reqReceived)
				// Hold the response open until caller cancels.
				<-time.After(5 * time.Second)
			}()
			return c1, nil
		}).WithOnTransportError(func(error) {
			transportErrs++
		})

		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := cl.Exec(ctx, ExecParams{Command: "sleep 30", Shell: true})
			errCh <- err
		}()

		<-reqReceived
		cancel()

		if err := <-errCh; err == nil {
			t.Fatal("expected error when caller cancels RPC")
		}
		if transportErrs != 0 {
			t.Fatalf("caller cancel must not invoke onTransportError, got %d", transportErrs)
		}
	})

	t.Run("parent deadline exceeded", func(t *testing.T) {
		var transportErrs int
		cl := NewClient(func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				_, _ = readRequest(c2)
				<-time.After(5 * time.Second)
			}()
			return c1, nil
		}).WithOnTransportError(func(error) {
			transportErrs++
		})

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		if _, err := cl.Exec(ctx, ExecParams{Command: "sleep 30", Shell: true}); err == nil {
			t.Fatal("expected error when parent deadline expires")
		}
		if transportErrs != 0 {
			t.Fatalf("parent deadline expiry must not invoke onTransportError, got %d", transportErrs)
		}
	})
}

func TestControlRequiresCurrentVersion(t *testing.T) {
	for _, v := range []int{0, -1, ProtocolVersion + 1} {
		resp := dispatch(context.Background(), Request{Version: v, Method: "sys.info"}, HandlerConfig{Auditf: func(string, ...any) { t.Fatal("request reached handler") }})
		if resp.OK || !strings.Contains(resp.Error, "unsupported control protocol version") {
			t.Fatalf("version %d: %+v", v, resp)
		}
	}
}
