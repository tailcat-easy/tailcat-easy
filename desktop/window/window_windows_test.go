//go:build windows

package window

import "testing"

func TestScaleDPI(t *testing.T) {
	cases := []struct {
		logical int
		dpi     uint32
		want    int
	}{
		{440, 0, 440},
		{440, 72, 440},
		{440, 96, 440},
		{440, 120, 550},
		{440, 144, 660},
		{440, 192, 880},
		{700, 144, 1050},
	}
	for _, tc := range cases {
		if got := scaleDPI(tc.logical, tc.dpi); got != tc.want {
			t.Errorf("scaleDPI(%d, %d) = %d, want %d", tc.logical, tc.dpi, got, tc.want)
		}
	}
}

func TestNewManagerWindows(t *testing.T) {
	m := NewManager(true)
	if m == nil || !m.debug {
		t.Fatalf("NewManager(true) = %+v", m)
	}
	m.SetOnClose(func() {})
	// Close on an unopened Manager must be a safe no-op and block subsequent Open().
	m.Close()
	m.Open("http://127.0.0.1:0")
	m.mu.Lock()
	closed := m.closed
	opening := m.opening
	m.mu.Unlock()
	if !closed || opening {
		t.Fatalf("expected closed=true opening=false after Close+Open, got closed=%v opening=%v", closed, opening)
	}
}
