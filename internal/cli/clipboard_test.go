package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/hostclip"
	"github.com/itbm-labs/sandpit/internal/osc52"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// fakeClipboard is the clipboard of the computer of the user.
type fakeClipboard struct {
	mu     sync.Mutex
	texts  []string
	image  []byte
	reads  int
	broken bool
}

func (f *fakeClipboard) WriteText(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken {
		return errors.New("no clipboard")
	}
	f.texts = append(f.texts, text)
	return nil
}

func (f *fakeClipboard) ReadImage(context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.image == nil {
		return nil, hostclip.ErrNoImage
	}
	return f.image, nil
}

func (f *fakeClipboard) has(texts ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Equal(f.texts, texts)
}

// clipSession attaches to the agent of a sandbox. The program of the session
// writes start, and then gives each input to answer, whose result it writes.
type clipSession struct {
	*harness
	clip *fakeClipboard
	keys *io.PipeWriter
	got  *lockedBuffer // the input of the program
	done chan int
}

func startClipSession(t *testing.T, settings, start string, answer func(in string) string, args ...string) *clipSession {
	t.Helper()
	h := newHarness(t)
	s := &clipSession{harness: h, clip: &fakeClipboard{}, got: &lockedBuffer{}, done: make(chan int, 1)}
	if settings != "" {
		if err := os.MkdirAll(h.paths.ConfigDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.paths.ConfigDir, "settings.yaml"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.probes = defaultProbes()
	h.probes.hostClipboard = func() hostClipboard { return s.clip }
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		_, _ = io.WriteString(x.Stdout, start+"ready")
		buf := make([]byte, 4096)
		for {
			n, err := x.Stdin.Read(buf)
			if err != nil {
				return 0
			}
			_, _ = s.got.Write(buf[:n])
			if answer != nil {
				_, _ = io.WriteString(x.Stdout, answer(string(buf[:n])))
			}
		}
	}
	h.term.isTerm, h.term.cols, h.term.rows = true, 100, 30
	var pr *io.PipeReader
	pr, s.keys = io.Pipe()
	h.stdin = pr
	if args == nil {
		args = []string{"attach", "box"}
	}
	go func() { s.done <- h.run(args...) }()
	waitUntil(t, "the session", func() bool { return strings.Contains(h.out(), "ready") })
	return s
}

func (s *clipSession) press(keys string) {
	s.t.Helper()
	if _, err := io.WriteString(s.keys, keys); err != nil {
		s.t.Fatal(err)
	}
}

func (s *clipSession) end() {
	s.t.Helper()
	s.press("\x10\x11")
	if code := <-s.done; code != 0 {
		s.t.Errorf("exit %d, stderr %q", code, s.errs())
	}
	_ = s.keys.Close()
}

// copies answers "c" with a copy, and each other input with "ok:" and the
// input.
func copies(in string) string {
	if in == "c" {
		return "<" + string(osc52.Encode("hello")) + "\x1b]52;c;?\x07>"
	}
	return "ok:" + in + ";"
}

func TestClipboardCopy(t *testing.T) {
	for _, tt := range []struct {
		name, settings string
		broken         bool
		texts          []string
	}{
		{"on", "clipboard:\n  copy: on\n", false, []string{"hello"}},
		{"off", "clipboard:\n  copy: off\n", false, nil},
		{"terminal", "clipboard:\n  copy: on\n", true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The old output of the session, before a key of the user, does
			// not change the clipboard.
			s := startClipSession(t, tt.settings, string(osc52.Encode("old")), copies)
			s.clip.broken = tt.broken
			s.press("c")
			waitUntil(t, "the output", func() bool { return strings.Contains(s.out(), "<>") || tt.broken })
			if tt.broken {
				waitUntil(t, "the copy in the terminal", func() bool { return strings.Contains(s.out(), string(osc52.Encode("hello"))) })
			}
			waitUntil(t, "the copy", func() bool { return s.clip.has(tt.texts...) })
			s.end()
			if out := s.out(); strings.Contains(out, "52;c;?") || strings.Contains(out, "press Ctrl-Y") || strings.Contains(out, "]52;") != tt.broken {
				t.Errorf("output %q", out)
			}
			if !s.clip.has(tt.texts...) {
				t.Errorf("copies %q", s.clip.texts)
			}
		})
	}
}

// Without a setting, the CLI offers the text, and only Ctrl-Y copies it.
func TestClipboardCopyAsk(t *testing.T) {
	for _, key := range []string{"\x19", "\x1b[121;5u", "\x1b[27;5;121~"} {
		s := startClipSession(t, "", "", copies)
		s.press("c")
		const offer = `Sandpit: press Ctrl-Y to copy 5 characters to your clipboard: "hello"`
		waitUntil(t, "the offer", func() bool { return strings.Contains(s.out(), "\x1b[30;1H\x1b[0;7m"+offer) })
		s.press("y")
		waitUntil(t, "the next key", func() bool { return strings.Contains(s.out(), "ok:y;") })
		if !s.clip.has() {
			t.Fatalf("copies %q before Ctrl-Y", s.clip.texts)
		}
		s.press(key)
		waitUntil(t, "the copy", func() bool { return s.clip.has("hello") })
		// The offer is gone, so the next Ctrl-Y goes to the program.
		s.press("\x19")
		waitUntil(t, "the key", func() bool { return strings.Contains(s.got.String(), "\x19") })
		s.end()
		if got := s.got.String(); got != "cy\x19" {
			t.Errorf("the program got %q", got)
		}
	}
}

func TestClipboardPasteImage(t *testing.T) {
	const paste = "\x1b[?2004h"
	png := []byte("\x89PNG\r\n\x1a\nimage")
	for _, key := range []string{"\x16", "\x1b[118;5u", "\x1b[118::118;69:1u", emptyPaste} {
		s := startClipSession(t, "", paste, nil)
		s.press(key)
		waitUntil(t, "the key", func() bool { return s.got.String() == key })
		s.clip.mu.Lock()
		s.clip.image = png
		s.clip.mu.Unlock()
		s.press(key)
		waitUntil(t, "the paste", func() bool { return strings.HasSuffix(s.got.String(), ".png"+pasteEnd) })
		s.end()
		file := strings.TrimSuffix(strings.TrimPrefix(s.got.String(), key+pasteStart), pasteEnd)
		s.srv.Lock()
		puts := s.srv.Puts
		s.srv.Unlock()
		if len(puts) != 1 || puts[0].Path != "/tmp" {
			t.Fatalf("puts %+v", puts)
		}
		tr := tar.NewReader(bytes.NewReader(puts[0].Tar))
		hdr, err := tr.Next()
		if err != nil || "/tmp/"+hdr.Name != file {
			t.Fatalf("header %+v, %v, want the file %s", hdr, err, file)
		}
		if data, err := io.ReadAll(tr); err != nil || !bytes.Equal(data, png) {
			t.Errorf("the file has %q, %v", data, err)
		}
	}
}

// The CLI reads the clipboard only for a key press in an agent session whose
// program takes pastes, and only when the setting is on.
func TestClipboardNoRead(t *testing.T) {
	const paste = "\x1b[?2004h"
	for name, tt := range map[string]struct {
		settings, start, key string
		args                 []string
	}{
		"off":           {"clipboard:\n  paste_images: false\n", paste, "\x16", nil},
		"no pastes":     {"", "", "\x16", nil},
		"in a paste":    {"", paste, pasteStart + "a\x16b" + pasteEnd, nil},
		"other keys":    {"", paste, "\x1b[118;6u", nil},
		"no agent":      {"", paste, "\x16", []string{"exec", "-it", "box", "--", "vim"}},
		"answer of tty": {"", paste, "\x1b[?62;22c", nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := startClipSession(t, tt.settings, tt.start, nil, tt.args...)
			s.clip.image = []byte("\x89PNG\r\n\x1a\nimage")
			s.press(tt.key)
			waitUntil(t, "the key", func() bool { return s.got.String() == tt.key })
			s.end()
			if s.clip.reads != 0 || len(s.srv.Puts) != 0 {
				t.Errorf("%d reads, %d files", s.clip.reads, len(s.srv.Puts))
			}
		})
	}
}

func TestFitCells(t *testing.T) {
	for _, tt := range []struct {
		in   string
		n    int
		want string
	}{{"abc", 3, "abc"}, {"abc", 2, "ab"}, {"a世b", 2, "a"}, {"a世b", 3, "a世"}, {"é", 1, "é"}} {
		if got := fitCells(tt.in, tt.n); got != tt.want {
			t.Errorf("fitCells(%q, %d) = %q, want %q", tt.in, tt.n, got, tt.want)
		}
	}
}
