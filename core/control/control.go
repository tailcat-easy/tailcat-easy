// Package control implements Easy Tailcat's opt-in remote device control
// protocol (system info, shell/command execution, and filesystem read/write)
// over an authenticated, WireGuard-encrypted Tailcat tunnel.
//
// Remote control is STRICTLY opt-in and fail-closed: both the target device's
// global AllowRemoteControl switch and the caller peer's per-peer
// AllowRemoteControl policy must be enabled before any request is executed.
package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// VirtualPort is the internal Tailcat tunnel port intercepted by the
	// Easy Tailcat server for opt-in remote control RPCs. It is never bound on
	// the host OS network stack.
	VirtualPort uint16 = 65421

	// ProtocolVersion is the current wire version of the control RPC envelope.
	ProtocolVersion = 1

	// MaxFrameBytes limits a single JSON request/response line.
	MaxFrameBytes = 16 << 20 // 16 MiB

	// MaxFileBytes limits a single fs.read or fs.write payload.
	MaxFileBytes = 8 << 20 // 8 MiB

	// DefaultReadBytes is used when fs.read omits max_bytes.
	DefaultReadBytes = 1 << 20 // 1 MiB

	// MaxOutputBytes limits captured stdout and stderr per exec.run call.
	MaxOutputBytes = 2 << 20 // 2 MiB

	// DefaultExecTimeout is used when exec.run omits timeout_sec.
	DefaultExecTimeout = 30 * time.Second

	// MaxExecTimeout caps the maximum duration of a single exec.run call.
	MaxExecTimeout = 5 * time.Minute

	// MaxListEntries caps the number of directory entries returned by fs.list.
	MaxListEntries = 5000
)

var (
	processStartTime = time.Now()
	listDirLimit     = MaxListEntries
)

// Request is a single newline-delimited JSON RPC frame sent from client to server.
type Request struct {
	Version int             `json:"v"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a single newline-delimited JSON RPC frame returned by the server.
type Response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// SysInfoResult describes basic runtime and platform information of the target device.
type SysInfoResult struct {
	DeviceName   string   `json:"device_name"`
	Hostname     string   `json:"hostname"`
	OS           string   `json:"os"`
	Arch         string   `json:"arch"`
	NumCPU       int      `json:"num_cpu"`
	HomeDir      string   `json:"home_dir,omitempty"`
	Cwd          string   `json:"cwd,omitempty"`
	PID          int      `json:"pid"`
	UptimeSec    int64    `json:"uptime_sec"`
	GoVersion    string   `json:"go_version"`
	DefaultShell string   `json:"default_shell"`
	Methods      []string `json:"methods"`
}

// ExecParams specifies a remote command to execute on the target device.
type ExecParams struct {
	Command    string            `json:"command"`
	Args       []string          `json:"args,omitempty"`
	Shell      bool              `json:"shell,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
}

// ExecResult reports the captured outcome of a remote command execution.
type ExecResult struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// ListDirParams specifies a directory to list on the target device.
type ListDirParams struct {
	Path       string `json:"path,omitempty"`
	ShowHidden bool   `json:"show_hidden,omitempty"`
}

// FileEntry describes one directory item returned by fs.list.
type FileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime string `json:"mod_time"`
}

// ListDirResult contains the resolved path and sorted entries of a directory.
type ListDirResult struct {
	Path      string      `json:"path"`
	Entries   []FileEntry `json:"entries"`
	Truncated bool        `json:"truncated,omitempty"`
}

// ReadFileParams specifies a file slice to read from the target device.
type ReadFileParams struct {
	Path     string `json:"path"`
	Offset   int64  `json:"offset,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// ReadFileResult returns file contents encoded as "utf8" (if valid UTF-8) or "base64".
type ReadFileResult struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Offset    int64  `json:"offset"`
	Encoding  string `json:"encoding"` // "utf8" or "base64"
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

// WriteFileParams writes UTF-8 or base64 content to a file on the target device.
type WriteFileParams struct {
	Path         string `json:"path"`
	Content      string `json:"content"`
	Encoding     string `json:"encoding,omitempty"` // "utf8" (default) or "base64"
	Append       bool   `json:"append,omitempty"`
	MkdirParents bool   `json:"mkdir_parents,omitempty"`
}

// WriteFileResult confirms bytes written to the resolved target path.
type WriteFileResult struct {
	Path         string `json:"path"`
	BytesWritten int    `json:"bytes_written"`
}

// MkdirParams creates a directory on the target device.
type MkdirParams struct {
	Path string `json:"path"`
}

// MkdirResult confirms the created directory path.
type MkdirResult struct {
	Path string `json:"path"`
}

// HandlerConfig configures a server-side control connection handler.
type HandlerConfig struct {
	DeviceName string
	PeerLabel  string
	Auditf     func(format string, args ...any)
}

// WriteDenied sends a structured permission-denied response over conn and closes it.
func WriteDenied(conn net.Conn, reason string) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	// Drain request line if sent so TCP reset doesn't race with client write.
	r := bufio.NewReaderSize(conn, 4096)
	_, _ = r.ReadSlice('\n')
	if reason == "" {
		reason = "remote control is disabled on this device or not authorized for this peer"
	}
	_ = writeResponse(conn, Response{OK: false, Error: reason})
}

// ServeConn handles one control RPC request on conn and closes conn afterward.
func ServeConn(ctx context.Context, conn net.Conn, cfg HandlerConfig) {
	defer conn.Close()
	if cfg.Auditf == nil {
		cfg.Auditf = func(string, ...any) {}
	}
	if cfg.PeerLabel == "" {
		cfg.PeerLabel = "unknown-peer"
	}

	const frameIODeadline = 60 * time.Second
	_ = conn.SetReadDeadline(time.Now().Add(frameIODeadline))
	req, err := readRequest(conn)
	if err != nil {
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = writeResponse(conn, Response{OK: false, Error: fmt.Sprintf("invalid control request: %v", err)})
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	// The protocol is strictly one request per connection and clients never
	// send anything after the request frame, so a read returning here means the
	// caller hung up (or cancelled), or the conn was closed locally (e.g. the
	// tunnel server revoking this peer's access). Cancel in-flight work such as
	// a long exec.run so the remote process tree does not outlive its caller.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:])
		cancel()
	}()

	resp := dispatch(ctx, req, cfg)
	_ = conn.SetWriteDeadline(time.Now().Add(frameIODeadline))
	_ = writeResponse(conn, resp)
}

func dispatch(ctx context.Context, req Request, cfg HandlerConfig) Response {
	if req.Version != ProtocolVersion {
		return Response{OK: false, Error: fmt.Sprintf("unsupported control protocol version %d", req.Version)}
	}

	switch req.Method {
	case "sys.info":
		cfg.Auditf("remote control [%s]: sys.info", cfg.PeerLabel)
		return okResponse(buildSysInfo(cfg.DeviceName))

	case "exec.run":
		var p ExecParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return Response{OK: false, Error: fmt.Sprintf("parse exec.run params: %v", err)}
		}
		res, err := handleExec(ctx, p, cfg)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return okResponse(res)

	case "fs.list":
		var p ListDirParams
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return Response{OK: false, Error: fmt.Sprintf("parse fs.list params: %v", err)}
			}
		}
		res, err := handleListDir(p, cfg)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return okResponse(res)

	case "fs.read":
		var p ReadFileParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return Response{OK: false, Error: fmt.Sprintf("parse fs.read params: %v", err)}
		}
		res, err := handleReadFile(p, cfg)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return okResponse(res)

	case "fs.write":
		var p WriteFileParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return Response{OK: false, Error: fmt.Sprintf("parse fs.write params: %v", err)}
		}
		res, err := handleWriteFile(p, cfg)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return okResponse(res)

	case "fs.mkdir":
		var p MkdirParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return Response{OK: false, Error: fmt.Sprintf("parse fs.mkdir params: %v", err)}
		}
		res, err := handleMkdir(p, cfg)
		if err != nil {
			return Response{OK: false, Error: err.Error()}
		}
		return okResponse(res)

	default:
		return Response{OK: false, Error: fmt.Sprintf("unknown control method %q", req.Method)}
	}
}

func okResponse(v any) Response {
	raw, err := json.Marshal(v)
	if err != nil {
		return Response{OK: false, Error: fmt.Sprintf("marshal result: %v", err)}
	}
	return Response{OK: true, Result: raw}
}

func isAndroidRuntime() bool {
	if runtime.GOOS == "android" || os.Getenv("EASY_TAILCAT_ANDROID") == "1" {
		return true
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/bin/sh"); err != nil {
			if _, err2 := os.Stat("/system/bin/sh"); err2 == nil {
				return true
			}
		}
	}
	return false
}

func defaultShellLabel() string {
	switch {
	case runtime.GOOS == "windows":
		return "powershell"
	case isAndroidRuntime():
		return "/system/bin/sh"
	default:
		return "/bin/sh"
	}
}

func buildSysInfo(deviceName string) SysInfoResult {
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	osName := runtime.GOOS
	if isAndroidRuntime() {
		osName = "android"
	}
	return SysInfoResult{
		DeviceName:   deviceName,
		Hostname:     host,
		OS:           osName,
		Arch:         runtime.GOARCH,
		NumCPU:       runtime.NumCPU(),
		HomeDir:      home,
		Cwd:          cwd,
		PID:          os.Getpid(),
		UptimeSec:    int64(time.Since(processStartTime).Seconds()),
		GoVersion:    runtime.Version(),
		DefaultShell: defaultShellLabel(),
		Methods:      []string{"sys.info", "exec.run", "fs.list", "fs.read", "fs.write", "fs.mkdir"},
	}
}

func handleExec(ctx context.Context, p ExecParams, cfg HandlerConfig) (ExecResult, error) {
	cmdText := strings.TrimSpace(p.Command)
	if cmdText == "" {
		return ExecResult{}, errors.New("command is required")
	}

	timeout := DefaultExecTimeout
	if p.TimeoutSec > 0 {
		timeout = time.Duration(p.TimeoutSec) * time.Second
		if timeout > MaxExecTimeout {
			timeout = MaxExecTimeout
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	useShell := p.Shell || len(p.Args) == 0
	var cmd *exec.Cmd
	if useShell {
		cmd = buildShellCmd(runCtx, cmdText)
	} else {
		cmd = exec.CommandContext(runCtx, cmdText, p.Args...)
	}

	if strings.TrimSpace(p.Cwd) != "" {
		resolvedCwd, err := expandPath(p.Cwd)
		if err != nil {
			return ExecResult{}, fmt.Errorf("resolve cwd: %w", err)
		}
		cmd.Dir = resolvedCwd
	}

	if len(p.Env) > 0 {
		env := os.Environ()
		for k, v := range p.Env {
			if k != "" && !strings.Contains(k, "=") {
				env = append(env, k+"="+v)
			}
		}
		cmd.Env = env
	}

	summary := cmdText
	if len(p.Args) > 0 && !useShell {
		summary = cmdText + " " + strings.Join(p.Args, " ")
	}
	summary = truncateRunes(summary, 120)
	cfg.Auditf("remote control [%s]: exec %q", cfg.PeerLabel, summary)

	stdoutBuf := &cappedBuffer{limit: MaxOutputBytes}
	stderrBuf := &cappedBuffer{limit: MaxOutputBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	// Put the command in its own process group (unix) / kill its whole process
	// tree (windows) on cancellation, and bound how long Wait may block on
	// stdout/stderr pipes held open by orphaned grandchildren (for example
	// "sleep 999 | cat" or "server &"). Without this, Run can block forever
	// even after the timeout fires.
	configureProcessTree(cmd)
	cmd.WaitDelay = execWaitDelay

	start := time.Now()
	runErr := cmd.Run()
	dur := time.Since(start)

	res := ExecResult{
		Stdout:     stdoutBuf.String(),
		Stderr:     stderrBuf.String(),
		DurationMs: dur.Milliseconds(),
		Truncated:  stdoutBuf.truncated || stderrBuf.truncated,
	}

	if runErr != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			res.TimedOut = true
			res.ExitCode = -1
			return res, nil
		}
		if errors.Is(runErr, exec.ErrWaitDelay) {
			// The command itself exited successfully, but a background process
			// it spawned kept stdout/stderr open; we stopped capturing output
			// after execWaitDelay and left that background process running.
			res.Stderr += fmt.Sprintf("\n[easy-tailcat] command exited but a background process kept its output open; stopped capturing after %s\n", execWaitDelay)
			return res, nil
		}
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, fmt.Errorf("execute command: %w", runErr)
	}
	return res, nil
}

// execWaitDelay bounds how long exec.run waits for stdout/stderr to close
// after the command exits or is killed. It is a variable so tests can shorten it.
var execWaitDelay = 2 * time.Second

func buildShellCmd(ctx context.Context, command string) *exec.Cmd {
	switch {
	case runtime.GOOS == "windows":
		if path, err := exec.LookPath("powershell.exe"); err == nil {
			return exec.CommandContext(ctx, path, "-NoProfile", "-NonInteractive", "-Command", command)
		}
		return exec.CommandContext(ctx, "cmd.exe", "/C", command)
	case isAndroidRuntime():
		return exec.CommandContext(ctx, "/system/bin/sh", "-c", command)
	default:
		return exec.CommandContext(ctx, "/bin/sh", "-c", command)
	}
}

func handleListDir(p ListDirParams, cfg HandlerConfig) (ListDirResult, error) {
	target := strings.TrimSpace(p.Path)
	if target == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			target = "."
		} else {
			target = home
		}
	}
	resolved, err := expandPath(target)
	if err != nil {
		return ListDirResult{}, err
	}
	cfg.Auditf("remote control [%s]: fs.list %s", cfg.PeerLabel, resolved)

	dir, err := os.Open(resolved)
	if err != nil {
		return ListDirResult{}, err
	}
	defer dir.Close()

	limit := listDirLimit
	if limit <= 0 {
		limit = MaxListEntries
	}
	maxRawScan := limit * 10
	if maxRawScan < 50000 {
		maxRawScan = 50000
	}

	entries := make([]FileEntry, 0, min(limit, 256))
	truncated := false
	scanned := 0
	for !truncated {
		batch, readErr := dir.ReadDir(256)
		for _, de := range batch {
			scanned++
			name := de.Name()
			if !p.ShowHidden && strings.HasPrefix(name, ".") {
				if scanned >= maxRawScan {
					truncated = true
					break
				}
				continue
			}
			if len(entries) >= limit {
				truncated = true
				break
			}
			info, err := de.Info()
			if err != nil {
				continue
			}
			entries = append(entries, FileEntry{
				Name:    name,
				Path:    filepath.Join(resolved, name),
				IsDir:   de.IsDir(),
				Size:    info.Size(),
				Mode:    info.Mode().String(),
				ModTime: info.ModTime().UTC().Format(time.RFC3339),
			})
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return ListDirResult{}, readErr
		}
	}

	slices.SortFunc(entries, func(a, b FileEntry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	return ListDirResult{
		Path:      resolved,
		Entries:   entries,
		Truncated: truncated,
	}, nil
}

func handleReadFile(p ReadFileParams, cfg HandlerConfig) (ReadFileResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return ReadFileResult{}, errors.New("path is required")
	}
	if p.Offset < 0 {
		return ReadFileResult{}, errors.New("offset cannot be negative")
	}
	maxBytes := p.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultReadBytes
	}
	if maxBytes > MaxFileBytes {
		maxBytes = MaxFileBytes
	}

	resolved, err := expandPath(p.Path)
	if err != nil {
		return ReadFileResult{}, err
	}
	cfg.Auditf("remote control [%s]: fs.read %s", cfg.PeerLabel, resolved)

	preInfo, err := os.Stat(resolved)
	if err != nil {
		return ReadFileResult{}, err
	}
	if preInfo.IsDir() {
		return ReadFileResult{}, fmt.Errorf("%s is a directory", resolved)
	}
	if !preInfo.Mode().IsRegular() {
		return ReadFileResult{}, fmt.Errorf("%s is not a regular file (%s)", resolved, preInfo.Mode().Type())
	}

	f, err := openReadNoBlock(resolved)
	if err != nil {
		return ReadFileResult{}, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return ReadFileResult{}, err
	}
	if fi.IsDir() {
		return ReadFileResult{}, fmt.Errorf("%s is a directory", resolved)
	}
	if !fi.Mode().IsRegular() {
		return ReadFileResult{}, fmt.Errorf("%s is not a regular file (%s)", resolved, fi.Mode().Type())
	}

	if p.Offset > 0 {
		if _, err := f.Seek(p.Offset, io.SeekStart); err != nil {
			return ReadFileResult{}, err
		}
	}

	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return ReadFileResult{}, err
	}
	truncated := false
	if len(data) > maxBytes {
		data = data[:maxBytes]
		truncated = true
	}

	enc := "base64"
	content := ""
	if utf8.Valid(data) {
		enc = "utf8"
		content = string(data)
	} else {
		content = base64.StdEncoding.EncodeToString(data)
	}

	return ReadFileResult{
		Path:      resolved,
		Size:      fi.Size(),
		Offset:    p.Offset,
		Encoding:  enc,
		Content:   content,
		Truncated: truncated,
	}, nil
}

func handleWriteFile(p WriteFileParams, cfg HandlerConfig) (WriteFileResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return WriteFileResult{}, errors.New("path is required")
	}
	resolved, err := expandPath(p.Path)
	if err != nil {
		return WriteFileResult{}, err
	}

	var data []byte
	switch strings.ToLower(strings.TrimSpace(p.Encoding)) {
	case "", "utf8", "utf-8", "text":
		data = []byte(p.Content)
	case "base64":
		data, err = base64.StdEncoding.DecodeString(p.Content)
		if err != nil {
			return WriteFileResult{}, fmt.Errorf("decode base64 content: %w", err)
		}
	default:
		return WriteFileResult{}, fmt.Errorf("unsupported encoding %q (use utf8 or base64)", p.Encoding)
	}

	if len(data) > MaxFileBytes {
		return WriteFileResult{}, fmt.Errorf("payload %d bytes exceeds max %d bytes", len(data), MaxFileBytes)
	}

	if p.MkdirParents {
		if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
			return WriteFileResult{}, err
		}
	}

	perm := os.FileMode(0o600)
	if fi, statErr := os.Stat(resolved); statErr == nil {
		if fi.IsDir() {
			return WriteFileResult{}, fmt.Errorf("%s is a directory", resolved)
		}
		if !fi.Mode().IsRegular() {
			return WriteFileResult{}, fmt.Errorf("%s is not a regular file (%s)", resolved, fi.Mode().Type())
		}
		perm = fi.Mode().Perm()
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return WriteFileResult{}, statErr
	}

	cfg.Auditf("remote control [%s]: fs.write %s (%d bytes, append=%v)", cfg.PeerLabel, resolved, len(data), p.Append)

	if p.Append {
		f, err := os.OpenFile(resolved, os.O_CREATE|os.O_WRONLY|os.O_APPEND, perm)
		if err != nil {
			return WriteFileResult{}, err
		}
		n, wErr := f.Write(data)
		sErr := f.Sync()
		cErr := f.Close()
		if wErr != nil {
			return WriteFileResult{}, wErr
		}
		if sErr != nil {
			return WriteFileResult{}, sErr
		}
		if cErr != nil {
			return WriteFileResult{}, cErr
		}
		return WriteFileResult{Path: resolved, BytesWritten: n}, nil
	}

	if err := writeFileAtomic(resolved, data, perm); err != nil {
		return WriteFileResult{}, err
	}
	return WriteFileResult{Path: resolved, BytesWritten: len(data)}, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tailcat-write-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	// os.CreateTemp already creates files with 0600 on Unix; only chmod when
	// preserving a different existing permission (best-effort for FUSE/sdcardfs).
	if perm != 0o600 {
		_ = tmp.Chmod(perm)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

func handleMkdir(p MkdirParams, cfg HandlerConfig) (MkdirResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return MkdirResult{}, errors.New("path is required")
	}
	resolved, err := expandPath(p.Path)
	if err != nil {
		return MkdirResult{}, err
	}
	cfg.Auditf("remote control [%s]: fs.mkdir %s", cfg.PeerLabel, resolved)
	if err := os.MkdirAll(resolved, 0o755); err != nil {
		return MkdirResult{}, err
	}
	return MkdirResult{Path: resolved}, nil
}

func expandPath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		if raw == "~" {
			raw = home
		} else {
			raw = filepath.Join(home, raw[2:])
		}
	}
	return filepath.Abs(raw)
}

// Client invokes remote control RPCs against a paired Easy Tailcat server over
// a caller-provided dial function (typically tailcat.Client.DialTCPPort).
type Client struct {
	dial             func(ctx context.Context) (net.Conn, error)
	onTransportError func(err error)
}

// NewClient constructs a control Client using dialFn to open tunnel connections.
func NewClient(dialFn func(ctx context.Context) (net.Conn, error)) *Client {
	return &Client{dial: dialFn}
}

// WithOnTransportError registers an optional callback invoked when an active
// RPC hits a transport-level timeout or unexpected EOF so the caller (e.g.
// tunnel.ClientManager) can reset a stale tunnel client.
func (c *Client) WithOnTransportError(fn func(err error)) *Client {
	c.onTransportError = fn
	return c
}

func isIdempotentMethod(method string) bool {
	switch method {
	case "sys.info", "fs.list", "fs.read":
		return true
	default:
		return false
	}
}

func isTransportFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset")
}

// Call executes one remote control RPC method and unmarshals the JSON result into out.
// Read-only idempotent methods (sys.info, fs.list, fs.read) automatically retry
// once on transport timeout/EOF; mutating methods (exec.run, fs.write, fs.mkdir)
// are never re-sent once written to avoid duplicate execution.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	var rawParams json.RawMessage
	if params != nil {
		var err error
		rawParams, err = json.Marshal(params)
		if err != nil {
			return fmt.Errorf("marshal params: %w", err)
		}
	}

	reqBytes, err := json.Marshal(Request{
		Version: ProtocolVersion,
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		return err
	}
	reqBytes = append(reqBytes, '\n')

	maxAttempts := 1
	if isIdempotentMethod(method) {
		maxAttempts = 2
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		// For fast idempotent metadata calls (sys.info / fs.list), split a
		// caller deadline so attempt 1 fails fast enough to leave budget for a
		// client reset + retry if a DERP frame was dropped.
		attemptCtx := ctx
		var attemptCancel context.CancelFunc
		if attempt == 1 && maxAttempts > 1 && (method == "sys.info" || method == "fs.list") {
			if dl, ok := ctx.Deadline(); ok {
				if rem := time.Until(dl); rem >= 10*time.Second {
					half := rem / 2
					if half > 15*time.Second {
						half = 15 * time.Second
					}
					attemptCtx, attemptCancel = context.WithTimeout(ctx, half)
				}
			}
		}

		resp, stage, callErr := c.callOnce(attemptCtx, reqBytes)
		if attemptCancel != nil {
			attemptCancel()
		}
		if callErr == nil {
			if !resp.OK {
				if resp.Error == "" {
					return errors.New("remote control request failed")
				}
				return errors.New(resp.Error)
			}
			if out != nil && len(resp.Result) > 0 {
				if err := json.Unmarshal(resp.Result, out); err != nil {
					return fmt.Errorf("decode control result: %w", err)
				}
			}
			return nil
		}

		parentExpired := ctx.Err() != nil
		if !parentExpired {
			if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) {
				parentExpired = true
			}
		}
		if stage != "dial" && isTransportFailure(callErr) && !parentExpired {
			if c.onTransportError != nil {
				c.onTransportError(callErr)
			}
			if attempt < maxAttempts {
				if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > 2*time.Second {
					continue
				}
			}
		}

		switch stage {
		case "dial":
			return callErr
		case "write":
			return fmt.Errorf("send control request: %w", callErr)
		default:
			if !isIdempotentMethod(method) && isTransportFailure(callErr) {
				return fmt.Errorf("read control response: %w (request was sent; DERP stall or concurrent tailcat-easy process sharing this node key may have dropped the reply)", callErr)
			}
			return fmt.Errorf("read control response: %w", callErr)
		}
	}

	return errors.New("control call failed")
}

func (c *Client) callOnce(ctx context.Context, reqBytes []byte) (Response, string, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return Response{}, "dial", err
	}
	defer conn.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(MaxExecTimeout + 15*time.Second))
	}

	// Ensure context cancellation interrupts blocking reads cleanly.
	stopWatch := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopWatch()

	if _, err := conn.Write(reqBytes); err != nil {
		return Response{}, "write", err
	}

	resp, err := readResponse(conn)
	if err != nil {
		return Response{}, "read", err
	}
	return resp, "", nil
}

// SysInfo fetches basic OS and hardware details from the remote device.
func (c *Client) SysInfo(ctx context.Context) (*SysInfoResult, error) {
	var out SysInfoResult
	if err := c.Call(ctx, "sys.info", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Exec executes a command on the remote device.
func (c *Client) Exec(ctx context.Context, p ExecParams) (*ExecResult, error) {
	var out ExecResult
	if err := c.Call(ctx, "exec.run", p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListDir lists entries in a directory on the remote device.
func (c *Client) ListDir(ctx context.Context, p ListDirParams) (*ListDirResult, error) {
	var out ListDirResult
	if err := c.Call(ctx, "fs.list", p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReadFile reads a file from the remote device.
func (c *Client) ReadFile(ctx context.Context, p ReadFileParams) (*ReadFileResult, error) {
	var out ReadFileResult
	if err := c.Call(ctx, "fs.read", p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WriteFile writes content to a file on the remote device.
func (c *Client) WriteFile(ctx context.Context, p WriteFileParams) (*WriteFileResult, error) {
	var out WriteFileResult
	if err := c.Call(ctx, "fs.write", p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Mkdir creates a directory on the remote device.
func (c *Client) Mkdir(ctx context.Context, path string) (*MkdirResult, error) {
	var out MkdirResult
	if err := c.Call(ctx, "fs.mkdir", MkdirParams{Path: path}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func readLineLimited(r io.Reader, max int) ([]byte, error) {
	lr := io.LimitReader(r, int64(max)+1)
	br := bufio.NewReaderSize(lr, 64*1024)
	line, err := br.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(line) > max {
		return nil, fmt.Errorf("frame exceeds max %d bytes", max)
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil, io.EOF
	}
	return line, nil
}

func readRequest(r io.Reader) (Request, error) {
	line, err := readLineLimited(r, MaxFrameBytes)
	if err != nil {
		return Request{}, err
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return Request{}, err
	}
	return req, nil
}

func readResponse(r io.Reader) (Response, error) {
	line, err := readLineLimited(r, MaxFrameBytes)
	if err != nil {
		return Response{}, err
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}

func writeResponse(w io.Writer, resp Response) error {
	b, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

type cappedBuffer struct {
	limit     int
	buf       bytes.Buffer
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	return b.buf.String()
}
