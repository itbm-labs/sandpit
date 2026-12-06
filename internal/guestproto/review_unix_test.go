//go:build unix

package guestproto

import (
	"path/filepath"
	"syscall"
	"testing"
)

// ReadReviewPrune refuses a FIFO, so it never waits for a writer.
func TestReadReviewPruneFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadReviewPrune(fifo); err == nil {
		t.Error("ReadReviewPrune read a FIFO")
	}
}
