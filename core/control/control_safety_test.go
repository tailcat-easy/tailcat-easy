package control

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateRunesUTF8(t *testing.T) {
	short := "清理遠端檔案"
	if got := truncateRunes(short, 120); got != short {
		t.Fatalf("short string changed: got %q, want %q", got, short)
	}

	cjk := strings.Repeat("繁體中文測試", 30) // 180 runes, 540 bytes
	got := truncateRunes(cjk, 120)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated string is invalid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected ellipsis suffix, got %q", got)
	}
	if gotRunes := utf8.RuneCountInString(got); gotRunes != 121 {
		t.Fatalf("expected 120 runes + ellipsis (121), got %d", gotRunes)
	}
}

func TestListDirCapAndTruncated(t *testing.T) {
	prev := listDirLimit
	listDirLimit = 3
	t.Cleanup(func() { listDirLimit = prev })

	dir := t.TempDir()
	for i := 0; i < 5; i++ {
		p := filepath.Join(dir, fmt.Sprintf("file-%02d.txt", i))
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	res, err := handleListDir(ListDirParams{Path: dir}, HandlerConfig{Auditf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("handleListDir: %v", err)
	}
	if len(res.Entries) != 3 || !res.Truncated {
		t.Fatalf("expected 3 entries with truncated=true, got len=%d truncated=%v", len(res.Entries), res.Truncated)
	}
}

func TestWriteFileAtomicLeavesNoTempAndRejectsDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.txt")

	cfg := HandlerConfig{Auditf: func(string, ...any) {}}
	if _, err := handleWriteFile(WriteFileParams{Path: target, Content: "first"}, cfg); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if _, err := handleWriteFile(WriteFileParams{Path: target, Content: "second"}, cfg); err != nil {
		t.Fatalf("overwrite: %v", err)
	}

	data, err := os.ReadFile(target)
	if err != nil || string(data) != "second" {
		t.Fatalf("read back: %q err=%v", string(data), err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.txt" {
		t.Fatalf("unexpected leftover files after atomic write: %v", entries)
	}

	if _, err := handleWriteFile(WriteFileParams{Path: dir, Content: "nope"}, cfg); err == nil {
		t.Fatal("expected error writing over a directory")
	}
}
