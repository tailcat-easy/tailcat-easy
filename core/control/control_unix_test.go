//go:build unix

package control

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadAndWriteRejectFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "named.pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}

	cfg := HandlerConfig{Auditf: func(string, ...any) {}}

	readDone := make(chan error, 1)
	go func() {
		_, err := handleReadFile(ReadFileParams{Path: fifo}, cfg)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("expected non-regular file error on FIFO read, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handleReadFile hung on FIFO instead of rejecting immediately")
	}

	writeDone := make(chan error, 1)
	go func() {
		_, err := handleWriteFile(WriteFileParams{Path: fifo, Content: "boom"}, cfg)
		writeDone <- err
	}()
	select {
	case err := <-writeDone:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("expected non-regular file error on FIFO write, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handleWriteFile hung on FIFO instead of rejecting immediately")
	}
}

func TestWriteFileDefaultMode0600AndPreservesExisting(t *testing.T) {
	dir := t.TempDir()
	cfg := HandlerConfig{Auditf: func(string, ...any) {}}

	newFile := filepath.Join(dir, "secret.txt")
	if _, err := handleWriteFile(WriteFileParams{Path: newFile, Content: "private"}, cfg); err != nil {
		t.Fatalf("write new file: %v", err)
	}
	fi, err := os.Stat(newFile)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("new file perm = %04o, want 0600", perm)
	}

	appendFile := filepath.Join(dir, "append.txt")
	if _, err := handleWriteFile(WriteFileParams{Path: appendFile, Content: "line1\n", Append: true}, cfg); err != nil {
		t.Fatalf("append new file: %v", err)
	}
	fi, err = os.Stat(appendFile)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("append new file perm = %04o, want 0600", perm)
	}

	customFile := filepath.Join(dir, "shared.txt")
	if err := os.WriteFile(customFile, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(customFile, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := handleWriteFile(WriteFileParams{Path: customFile, Content: "new"}, cfg); err != nil {
		t.Fatalf("overwrite custom perm file: %v", err)
	}
	fi, err = os.Stat(customFile)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o640 {
		t.Fatalf("preserved perm = %04o, want 0640", perm)
	}
}
