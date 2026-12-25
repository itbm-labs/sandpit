package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The forms of Ctrl-P and Ctrl-Q in a terminal.
const (
	kittyP, kittyQ = "\x1b[112;5u", "\x1b[113;5u"
	xtermP, xtermQ = "\x1b[27;5;112~", "\x1b[27;5;113~"
)

// TestDetacherEncoded checks the detach keys in the forms that a program in
// the session can turn on. want is what the session gets.
func TestDetacherEncoded(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		detach         bool
	}{
		{"bytes", "a\x10\x11b", "a", true},
		{"kitty", "a" + kittyP + kittyQ + "b", "a", true},
		{"modifyOtherKeys", "a" + xtermP + xtermQ + "b", "a", true},
		{"the program changes the form", "\x10" + kittyQ, "", true},
		{"event types", "\x1b[112;5:1u\x1b[112;5:3u\x1b[113;5:1u", "", true},
		{"key repeat", "\x1b[112;5:1u\x1b[112;5:2u" + kittyQ, "\x1b[112;5:1u", true},
		{"Ctrl as a key", "\x1b[57442;5u" + kittyP + "\x1b[112;5:3u\x1b[57442;1:3u\x1b[57442;5u" + kittyQ, "\x1b[57442;5u", true},
		{"alternate keys", "\x1b[112:80;5u\x1b[113:81:113;5u", "", true},
		{"another layout", "\x1b[1079::112;5u\x1b[1081::113;5u", "", true},
		{"associated text", "\x1b[112;5;112u\x1b[113;5;113u", "", true},
		{"Num Lock and Caps Lock", "\x1b[112;133u\x1b[113;197u", "", true},
		{"Caps Lock in xterm", "\x1b[27;5;80~\x1b[27;5;81~", "", true},
		{"after the Escape key", "\x1b" + kittyP + kittyQ, "\x1b", true},
		{"twice", kittyP + kittyP + kittyQ, kittyP, true},

		{"another key", kittyP + "\x1b[99;5u", kittyP + "\x1b[99;5u", false},
		{"no Ctrl", "\x1b[112u\x1b[113u", "\x1b[112u\x1b[113u", false},
		{"Ctrl and Shift", "\x1b[112;6u\x1b[113;6u", "\x1b[112;6u\x1b[113;6u", false},
		{"Alt", "\x1b[112;3u\x1b[113;3u", "\x1b[112;3u\x1b[113;3u", false},
		{"only releases", "\x1b[112;5:3u\x1b[113;5:3u", "\x1b[112;5:3u\x1b[113;5:3u", false},
		{"arrow between", kittyP + "\x1b[A" + kittyQ, kittyP + "\x1b[A" + kittyQ, false},
		{"paste", "\x1b[200~text\x1b[201~", "\x1b[200~text\x1b[201~", false},
		{"answers of the terminal", "\x1b[?1u\x1b[?62;4c\x1b[I", "\x1b[?1u\x1b[?62;4c\x1b[I", false},
		{"mouse", "\x1b[<35;10;20M", "\x1b[<35;10;20M", false},
		{"large number", "\x1b[99999999999999999999;5u", "\x1b[99999999999999999999;5u", false},
		{"no key", "\x1b[u\x1b[~\x1b[;;;u", "\x1b[u\x1b[~\x1b[;;;u", false},
		{"too long", "\x1b[" + string(bytes.Repeat([]byte("1"), 100)) + "u", "\x1b[" + string(bytes.Repeat([]byte("1"), 100)) + "u", false},
		{"letters", "\x1b[P\x1bOP\x1bp", "\x1b[P\x1bOP\x1bp", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The same result for each split of the input.
			for size := 1; size <= len(tc.in); size++ {
				d := detacher{keys: DefaultDetachKeys}
				got, detach := feedParts(&d, []byte(tc.in), size)
				if string(got) != tc.want || detach != tc.detach {
					t.Fatalf("parts of %d bytes: %q %v, want %q %v", size, got, detach, tc.want, tc.detach)
				}
			}
		})
	}

	// Events that never end do not fill the memory.
	d := detacher{keys: DefaultDetachKeys}
	in := append([]byte(kittyP), bytes.Repeat([]byte("\x1b[57442;5u"), 1000)...)
	if out, detach := d.feed(in); detach || !bytes.Equal(append(out, d.flush()...), in) || len(d.held) != 0 {
		t.Error("the detacher changed the events")
	}
	// Other detach keys.
	d = detacher{keys: []byte{0x1d, 'q'}}
	if out, detach := d.feed([]byte("\x1b[93;5u\x1b[113u")); !detach || len(out) != 0 {
		t.Errorf("Ctrl-] q: %q %v", out, detach)
	}
}

// feedParts gives in to d in parts of size bytes, and then the end.
func feedParts(d *detacher, in []byte, size int) (got []byte, detach bool) {
	for len(in) > 0 {
		n := min(size, len(in))
		out, detach := d.feed(in[:n])
		got = append(got, out...)
		if detach {
			return got, true
		}
		in = in[n:]
	}
	return append(got, d.flush()...), false
}

// FuzzDetacher checks that the detacher never changes or loses input before
// the detach keys, and that the split of the input does not matter.
func FuzzDetacher(f *testing.F) {
	for _, s := range []string{"a\x10\x11", kittyP + kittyQ, xtermP + xtermQ, "\x1b[112;5:3u" + kittyP + "\x1b[57442;5u", "\x1b\x1b[1\x1b[200~", "\x1b[;:;u"} {
		f.Add([]byte(s), 3)
	}
	f.Fuzz(func(t *testing.T, in []byte, size int) {
		if size < 1 || len(in) > 4096 {
			return
		}
		all := detacher{keys: DefaultDetachKeys}
		want, detach := feedParts(&all, in, len(in)+1)
		if !detach && !bytes.Equal(want, in) || detach && !bytes.HasPrefix(in, want) {
			t.Fatalf("%q gave %q, detach %v", in, want, detach)
		}
		parts := detacher{keys: DefaultDetachKeys}
		if got, d := feedParts(&parts, in, size); !bytes.Equal(got, want) || d != detach {
			t.Fatalf("%q in parts of %d gave %q %v, want %q %v", in, size, got, d, want, detach)
		}
	})
}

// TestAttachEscapeKey checks that the Escape key gets to the session with no
// other key after it, and that encoded detach keys end the attach.
func TestAttachEscapeKey(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	x, err := c.CreateExec(ctx, "box", api.ExecCreate{Agent: ptr(true), Tty: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	defer pw.Close()
	var echo syncBuffer
	s, err := c.Attach(ctx, x.Id, AttachOptions{Stdin: pr, Stdout: &echo, DetachKeys: DefaultDetachKeys})
	if err != nil {
		t.Fatal(err)
	}
	write := func(p string) {
		t.Helper()
		if _, err := pw.Write([]byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	write("\x1b")
	waitFor(t, func() bool { return echo.String() == "\x1b" })
	write("\x1b[")
	waitFor(t, func() bool { return echo.String() == "\x1b\x1b[" })
	write(kittyP)
	write("x")
	waitFor(t, func() bool { return echo.String() == "\x1b\x1b["+kittyP+"x" })
	write(kittyP)
	write(kittyQ)
	if _, err := s.Wait(); !errors.Is(err, ErrDetached) {
		t.Fatalf("err = %v, want ErrDetached", err)
	}
}
