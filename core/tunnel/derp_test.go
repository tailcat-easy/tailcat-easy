package tunnel

import "testing"

func TestParseCustomDERP(t *testing.T) {
	reg, err := ParseCustomDERP("", 0, false)
	if err != nil || reg != nil {
		t.Fatalf("empty input expected (nil, nil), got (%v, %v)", reg, err)
	}

	tests := []struct {
		name         string
		raw          string
		stun         int
		insecure     bool
		wantHost     string
		wantPort     int
		wantIPv4     string
		wantIPv6     string
		wantSTUN     int
		wantInsecure bool
	}{
		{
			name:     "bare domain defaults to 443",
			raw:      "derp.example.com",
			wantHost: "derp.example.com",
			wantPort: 443,
		},
		{
			name:     "domain with custom port and stun",
			raw:      "derp.example.com:8443",
			stun:     3479,
			wantHost: "derp.example.com",
			wantPort: 8443,
			wantSTUN: 3479,
		},
		{
			name:     "https URL with trailing slash",
			raw:      "https://derp.example.cn:9443/",
			stun:     -1,
			wantHost: "derp.example.cn",
			wantPort: 9443,
			wantSTUN: -1,
		},
		{
			name:         "IPv4 with port and self-signed cert",
			raw:          "1.2.3.4:12345",
			stun:         3478,
			insecure:     true,
			wantHost:     "1.2.3.4",
			wantPort:     12345,
			wantIPv4:     "1.2.3.4",
			wantIPv6:     "none",
			wantSTUN:     3478,
			wantInsecure: true,
		},
		{
			name:     "bare IPv4 defaults to 443",
			raw:      "10.0.0.5",
			wantHost: "10.0.0.5",
			wantPort: 443,
			wantIPv4: "10.0.0.5",
			wantIPv6: "none",
		},
		{
			name:     "bare IPv6 defaults to 443",
			raw:      "2001:db8::1",
			wantHost: "2001:db8::1",
			wantPort: 443,
			wantIPv4: "none",
			wantIPv6: "2001:db8::1",
		},
		{
			name:     "bracketed IPv6 with port",
			raw:      "[2001:db8::1]:8443",
			wantHost: "2001:db8::1",
			wantPort: 8443,
			wantIPv4: "none",
			wantIPv6: "2001:db8::1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ParseCustomDERP(tc.raw, tc.stun, tc.insecure)
			if err != nil {
				t.Fatalf("ParseCustomDERP(%q): %v", tc.raw, err)
			}
			if r == nil || len(r.Nodes) != 1 {
				t.Fatalf("expected 1 node, got %+v", r)
			}
			if r.RegionID != CustomDERPRegionID {
				t.Fatalf("RegionID = %d, want %d", r.RegionID, CustomDERPRegionID)
			}
			n := r.Nodes[0]
			if n.HostName != tc.wantHost || n.DERPPort != tc.wantPort ||
				n.IPv4 != tc.wantIPv4 || n.IPv6 != tc.wantIPv6 ||
				n.STUNPort != tc.wantSTUN || n.InsecureForTests != tc.wantInsecure {
				t.Fatalf("got node %+v, want host=%q port=%d ipv4=%q ipv6=%q stun=%d insecure=%v",
					n, tc.wantHost, tc.wantPort, tc.wantIPv4, tc.wantIPv6, tc.wantSTUN, tc.wantInsecure)
			}
		})
	}
}

func TestParseCustomDERPInvalid(t *testing.T) {
	badCases := []struct {
		raw  string
		stun int
	}{
		{"http://derp.example.com:8443", 0},
		{"https://derp.example.com/derpmap.json", 0},
		{"derp.example.com:0", 0},
		{"derp.example.com:70000", 0},
		{"derp.example.com:abc", 0},
		{":8443", 0},
		{"bad host", 0},
		{"derp.example.com:443", -2},
		{"derp.example.com:443", 65536},
	}
	for _, tc := range badCases {
		if r, err := ParseCustomDERP(tc.raw, tc.stun, false); err == nil {
			t.Fatalf("expected error for raw=%q stun=%d, got region %+v", tc.raw, tc.stun, r)
		}
	}
}
