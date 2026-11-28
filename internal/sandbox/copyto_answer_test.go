package sandbox

import (
	"bytes"
	"testing"
	"time"
)

// When the guest answers a copy before it read the whole stream, the copy
// ends at once, and does not wait for a stream that nobody reads.
func TestCopyToEndsAtTheAnswer(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	done := make(chan error, 1)
	go func() {
		done <- te.m.CopyTo(bg, sb.Name, "/early", bytes.NewReader(make([]byte, 4<<20)))
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the copy waits after the answer of the guest")
	}
}
