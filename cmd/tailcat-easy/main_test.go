package main

import (
	"bytes"
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
	corever "github.com/tailcat-easy/tailcat-easy/core/version"
	"tailscale.com/types/key"
)

func TestBuildRemoteCommandPOSIX(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"ls -la ~ | head"}, "ls -la ~ | head"},
		{[]string{"ls", "-la", "my dir"}, "ls -la 'my dir'"},
		{[]string{"echo", "it's", "$HOME", ""}, `echo 'it'\''s' '$HOME' ''`},
		{[]string{"cat", "/etc/hosts"}, "cat /etc/hosts"},
	}
	for _, tc := range cases {
		if got := buildRemoteCommand(tc.args, "linux"); got != tc.want {
			t.Errorf("buildRemoteCommand(%q, linux) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestBuildRemoteCommandPOSIXRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	args := []string{"printf", `%s\n`, "my dir", "it's", "$HOME", "a;b|c&d", "`id`", "*", "~", "", "tab\there", "new\nline"}
	cmd := buildRemoteCommand(args, "android")
	out, err := exec.Command("/bin/sh", "-c", cmd).Output()
	if err != nil {
		t.Fatalf("sh -c %q: %v", cmd, err)
	}
	want := strings.Join(args[2:], "\n") + "\n"
	if string(out) != want {
		t.Fatalf("round trip mismatch:\ncmd:  %q\ngot:  %q\nwant: %q", cmd, out, want)
	}
}

func TestBuildRemoteCommandWindows(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"Get-ChildItem C:\\ | Select -First 3"}, "Get-ChildItem C:\\ | Select -First 3"},
		{[]string{"dir", "C:\\Program Files"}, "dir 'C:\\Program Files'"},
		{[]string{"echo", "it's $env:USERNAME", "a,b"}, "echo 'it''s $env:USERNAME' 'a,b'"},
		{[]string{"C:\\Program Files\\app.exe", "-v"}, "& 'C:\\Program Files\\app.exe' -v"},
		{[]string{"echo", "\u2019x"}, "echo '\u2019\u2019x'"},
	}
	for _, tc := range cases {
		if got := buildRemoteCommand(tc.args, "Windows"); got != tc.want {
			t.Errorf("buildRemoteCommand(%q, windows) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestPortAndExposeParsers(t *testing.T) {
	if p, err := store.ParsePort("8022"); err != nil || p != 8022 {
		t.Fatalf("store.ParsePort(8022) = %d, %v", p, err)
	}
	for _, bad := range []string{"", "0", "-1", "70000", "abc"} {
		if _, err := store.ParsePort(bad); err == nil {
			t.Errorf("store.ParsePort(%q) expected error", bad)
		}
	}

	if p, err := store.ParsePortOrZero("0"); err != nil || p != 0 {
		t.Fatalf("store.ParsePortOrZero(0) = %d, %v", p, err)
	}
	if _, err := store.ParsePortOrZero("bad"); err == nil {
		t.Fatal("store.ParsePortOrZero(bad) expected error")
	}

	ports, err := store.ParsePortsCSV(" 22, , 8080 , 443 ")
	if err != nil || len(ports) != 3 || ports[0] != 22 || ports[1] != 8080 || ports[2] != 443 {
		t.Fatalf("store.ParsePortsCSV = %v, %v", ports, err)
	}
	if empty, err := store.ParsePortsCSV("   "); err != nil || len(empty) != 0 {
		t.Fatalf("store.ParsePortsCSV empty = %v, %v", empty, err)
	}
	if _, err := store.ParsePortsCSV("22,0"); err == nil {
		t.Fatal("store.ParsePortsCSV(22,0) expected error")
	}

	if got := formatPorts(nil); got != "-" {
		t.Fatalf("formatPorts(nil) = %q, want -", got)
	}
	if got := formatPorts([]uint16{22, 8080}); got != "22,8080" {
		t.Fatalf("formatPorts = %q, want 22,8080", got)
	}

	cases := []struct {
		spec       string
		wantName   string
		wantPort   uint16
		wantTarget string
		wantProto  string
	}{
		{"8022", "", 8022, "127.0.0.1:8022", "tcp"},
		{"ssh=2222:22", "ssh", 2222, "127.0.0.1:22", "tcp"},
		{"nas=5000:192.168.1.10:5000/both", "nas", 5000, "192.168.1.10:5000", "both"},
		{"dns=5353:127.0.0.1:53/udp", "dns", 5353, "127.0.0.1:53", "udp"},
	}
	for _, tc := range cases {
		rule, err := parseExposeSpec(tc.spec)
		if err != nil {
			t.Fatalf("parseExposeSpec(%q): %v", tc.spec, err)
		}
		if rule.Name != tc.wantName || rule.ListenPort != tc.wantPort || rule.Target != tc.wantTarget || rule.Protocol != tc.wantProto || !rule.Enabled {
			t.Errorf("parseExposeSpec(%q) = %+v", tc.spec, rule)
		}
	}
	for _, bad := range []string{"0", "abc", "80:", "80:bad", "0:127.0.0.1:80"} {
		if _, err := parseExposeSpec(bad); err == nil {
			t.Errorf("parseExposeSpec(%q) expected error", bad)
		}
	}

	if got := (&exitCodeError{code: 42}).Error(); got != "exit status 42" {
		t.Fatalf("exitCodeError.Error() = %q", got)
	}
}

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func TestCLIVersionInitServicePeerAndExitNodeCommands(t *testing.T) {
	corever.Set("v9.9.9-test")
	t.Cleanup(func() { corever.Set("dev") })

	out, err := runCLI(t, "version")
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if !strings.Contains(out, "v9.9.9-test") {
		t.Fatalf("version output = %q, want v9.9.9-test", out)
	}

	cfgDir := t.TempDir()

	// init sets identity, flags, and custom DERP settings persistently.
	if _, err := runCLI(t,
		"--config-dir", cfgDir,
		"--derp", "derp.example.com:443",
		"--derp-stun-port", "3478",
		"--derp-insecure",
		"init",
		"--name", "studio-box",
		"--platform", "linux",
		"--exit-node",
		"--allow-remote-control",
		"--no-direct",
		"--restrict-ports",
	); err != nil {
		t.Fatalf("init: %v", err)
	}

	st, err := store.Open(cfgDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	snap := st.Snapshot()
	if snap.Identity.DeviceName != "studio-box" || snap.Identity.Platform != "linux" {
		t.Fatalf("identity mismatch: %+v", snap.Identity)
	}
	if !snap.Settings.EnableExitNode || !snap.Settings.AllowRemoteControl || !snap.Settings.ForceDERP || !snap.Settings.RestrictPorts {
		t.Fatalf("settings mismatch: %+v", snap.Settings)
	}
	if snap.Settings.CustomDERP != "derp.example.com:443" || !snap.Settings.CustomDERPInsecure {
		t.Fatalf("custom DERP mismatch: %+v", snap.Settings)
	}

	// exit-node disable / enable
	if _, err := runCLI(t, "--config-dir", cfgDir, "exit-node", "disable"); err != nil {
		t.Fatalf("exit-node disable: %v", err)
	}
	_, _ = st.ReloadIfChanged()
	if st.Snapshot().Settings.EnableExitNode {
		t.Fatal("expected EnableExitNode=false after disable")
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "exit-node", "enable"); err != nil {
		t.Fatalf("exit-node enable: %v", err)
	}
	_, _ = st.ReloadIfChanged()
	if !st.Snapshot().Settings.EnableExitNode {
		t.Fatal("expected EnableExitNode=true after enable")
	}

	// service list (empty), add, invalid port, list (populated), remove, remove missing
	if _, err := runCLI(t, "--config-dir", cfgDir, "service", "list"); err != nil {
		t.Fatalf("service list (empty): %v", err)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "service", "add", "ssh", "0", "127.0.0.1:22"); err == nil {
		t.Fatal("expected error for service add port 0")
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "service", "add", "ssh", "2222", "127.0.0.1:22", "--proto", "both"); err != nil {
		t.Fatalf("service add: %v", err)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "service", "list"); err != nil {
		t.Fatalf("service list: %v", err)
	}
	_, _ = st.ReloadIfChanged()
	if svcs := st.ListServices(); len(svcs) != 1 || svcs[0].Name != "ssh" || svcs[0].ListenPort != 2222 {
		t.Fatalf("unexpected services: %+v", svcs)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "service", "remove", "ssh"); err != nil {
		t.Fatalf("service remove: %v", err)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "service", "remove", "ssh"); err == nil {
		t.Fatal("expected error removing missing service")
	}

	// peer list (empty), upsert a peer, then list / show / allow / rename / revoke
	if _, err := runCLI(t, "--config-dir", cfgDir, "peer", "list"); err != nil {
		t.Fatalf("peer list (empty): %v", err)
	}
	pub, _ := key.NewNode().Public().MarshalText()
	if _, err := st.UpsertPeer(store.Peer{
		Name:          "pixel-9",
		Platform:      "android",
		NodePublicKey: string(pub),
		TailcatAddr:   "tc-dummy",
		Capabilities:  []string{"services"},
		Services:      []store.ServiceHint{{Name: "ssh", ListenPort: 8022, Protocol: "tcp"}},
		Policy:        store.DefaultPeerPolicy(),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := runCLI(t, "--config-dir", cfgDir, "peer", "list"); err != nil {
		t.Fatalf("peer list: %v", err)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "peer", "show", "pixel-9"); err != nil {
		t.Fatalf("peer show: %v", err)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "peer", "allow", "pixel-9",
		"--exit-node", "--exit-lan", "--remote-control", "--ports", "22,8080", "--enabled=true"); err != nil {
		t.Fatalf("peer allow: %v", err)
	}
	_, _ = st.ReloadIfChanged()
	p, err := st.FindPeer("pixel-9")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Policy.AllowExitNode || !p.Policy.AllowExitLAN || !p.Policy.AllowRemoteControl || p.Policy.AllowAllServices || len(p.Policy.AllowedPorts) != 2 {
		t.Fatalf("unexpected updated policy: %+v", p.Policy)
	}

	if _, err := runCLI(t, "--config-dir", cfgDir, "peer", "rename", "pixel-9", "tablet-pro"); err != nil {
		t.Fatalf("peer rename: %v", err)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "peer", "revoke", "tablet-pro"); err != nil {
		t.Fatalf("peer revoke: %v", err)
	}
	if _, err := runCLI(t, "--config-dir", cfgDir, "peer", "show", "tablet-pro"); err == nil {
		t.Fatal("expected error showing revoked peer")
	}

	// openNode rejects invalid --derp
	if _, err := openNode(&globalFlags{configDir: cfgDir, customDERP: "://bad"}); err == nil {
		t.Fatal("expected error from openNode with invalid --derp")
	}
	n, err := openNode(&globalFlags{configDir: cfgDir, customDERP: "derp.example.com:443"})
	if err != nil {
		t.Fatalf("openNode valid custom DERP: %v", err)
	}
	defer n.Close()

	// startForwardSpec validation errors
	for _, spec := range []string{"bad", "0", "bad:80", "80:0", "bad:1.1.1.1:80", "8080:not-ip-port"} {
		if _, err := startForwardSpec(context.Background(), n, "missing", "127.0.0.1", spec); err == nil {
			t.Errorf("startForwardSpec(%q) expected error", spec)
		}
	}
	// Valid syntax with unknown peer returns peer-not-found error across all 3 spec forms.
	for _, spec := range []string{"8022", "2222:8022", "15000:192.168.1.10:80"} {
		if _, err := startForwardSpec(context.Background(), n, "missing", "127.0.0.1", spec); err == nil {
			t.Errorf("startForwardSpec(%q, missing) expected error", spec)
		}
	}
	if n.Store() == nil {
		t.Fatal("expected non-nil store on opened node")
	}
}

func TestFormatPingLine(t *testing.T) {
	direct := formatPingLine(&tunnel.PingInfo{
		PeerName:    "home-pc",
		DERPLatency: 420 * time.Millisecond,
		Direct:      true,
		Endpoint:    "203.0.113.5:41641",
		DiscoRTT:    18 * time.Millisecond,
	})
	if !strings.Contains(direct, "path=direct P2P (203.0.113.5:41641)") || !strings.Contains(direct, "disco_rtt=18ms") {
		t.Fatalf("unexpected direct ping line: %q", direct)
	}

	relayed := formatPingLine(&tunnel.PingInfo{
		PeerName:    "p2p-pc",
		DERPLatency: 865 * time.Millisecond,
		RelayCode:   "derp303b.tailscale.com",
		DiscoRTT:    423 * time.Millisecond,
	})
	if !strings.Contains(relayed, "path=DERP relay (derp303b.tailscale.com)") || !strings.Contains(relayed, "disco_rtt=423ms") {
		t.Fatalf("unexpected relayed ping line: %q", relayed)
	}

	discoFailed := formatPingLine(&tunnel.PingInfo{
		PeerName:    "p2p-pc",
		DERPLatency: 914 * time.Millisecond,
		RelayCode:   "",
		DiscoErr:    "context deadline exceeded",
	})
	if strings.Contains(discoFailed, "()") || strings.Contains(discoFailed, "disco_rtt=0s") {
		t.Fatalf("ping line should not contain empty parens or 0s disco_rtt: %q", discoFailed)
	}
	if !strings.Contains(discoFailed, "path=DERP relay ") || !strings.Contains(discoFailed, "disco_ping=context deadline exceeded") {
		t.Fatalf("unexpected disco error ping line: %q", discoFailed)
	}
}
