//go:build linux

package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// TestReattachRestoresModes checks a second attach to a program whose first
// output left the ring: the client gets the terminal modes again, and the
// program draws its screen again, although the terminal has the same size.
func TestReattachRestoresModes(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	const id = "00000000000a"
	script := `printf '\033[?1049h\033[?1000h\033[?1006h\033[?25l\033[>1u'
trap 'printf "drawn %s." "$(stty size)"' WINCH
read -r go
i=0; while [ $i -lt 5000 ]; do printf '%0100d\r\n' $i; i=$((i+1)); done
printf 'filled.'
while :; do sleep 0.02; done`
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: id, TTY: true, Rows: 30, Cols: 90, Argv: []string{"/bin/sh", "-c", script}, User: execUser()})
	if err != nil || !resp.OK {
		t.Fatalf("start: %+v, %v", resp, err)
	}
	read := func(input, end string) string {
		t.Helper()
		st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpExecAttach, ExecID: id})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		_ = st.SetDeadline(time.Now().Add(60 * time.Second))
		if err := guestproto.WriteTyped(st, guestproto.FrameResize, []byte(`{"rows":30,"cols":90}`)); err != nil {
			t.Fatal(err)
		}
		if err := guestproto.WriteTyped(st, guestproto.FrameStdin, []byte(input)); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for !strings.HasSuffix(out.String(), end) {
			typ, data, err := guestproto.ReadTyped(st)
			if err != nil {
				t.Fatalf("read the output: %v; it ends with %q", err, tail(out.String(), 200))
			}
			if typ == guestproto.FrameStdout {
				out.Write(data)
			}
		}
		return out.String()
	}
	// The program fills the ring only after the first client gave its size:
	// before, no output is lost.
	if out := read("\n", "filled."); strings.Contains(out, "drawn") {
		t.Errorf("a client with the same size made the program draw, but no output was lost: %q", tail(out, 200))
	}
	out := read("", "drawn 30 90.")
	const modes = "\x1b[>1u" // on the alternate screen
	if want := "\x1b[?1049h" + modes + "\x1b[?1000h\x1b[?1006h\x1b[?25l"; !strings.HasPrefix(out, want) {
		t.Errorf("the second attach starts with %q, want %q", out[:min(len(out), 100)], want)
	}
	if len(out) < ringSize {
		t.Errorf("the second attach got %d bytes, want the ring too", len(out))
	}
	if !strings.Contains(out, "drawn 29 90.") {
		t.Errorf("the program did not get another size: %q", tail(out, 200))
	}
}

func tail(s string, n int) string { return s[max(0, len(s)-n):] }
