package store

import (
	"errors"
	"fmt"
	"testing"
)

func TestServiceValidationAtomic(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	good := ServiceRule{ListenPort: 65535, Target: "localhost:80", Protocol: "tcp"}
	bad := good
	bad.Protocol = "bad"
	var invalid *ValidationError
	err = s.ApplyServerConfig(nil, []ServiceRule{good, bad})
	if !errors.As(err, &invalid) || invalid.Field != "protocol" || len(s.ListServices()) != 0 {
		t.Fatalf("partial save or unexpected error: %v", err)
	}
	if err = s.UpsertService(good); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkParsePortsCSV(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ParsePortsCSV("22, 443, 8080, 8443, 65535"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSnapshot(b *testing.B) {
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("peers-%d", size), func(b *testing.B) {
			s := &Store{}
			for i := range size {
				s.state.Peers = append(s.state.Peers, &Peer{Name: fmt.Sprintf("device-%d", i), Policy: PeerPolicy{Enabled: true, AllowedPorts: []uint16{22, 443}}})
			}
			b.ReportAllocs()
			for b.Loop() {
				s.Snapshot()
			}
		})
	}
}
