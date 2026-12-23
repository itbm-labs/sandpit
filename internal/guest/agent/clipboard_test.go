//go:build linux

package agent

import (
	"bufio"
	"bytes"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestParseClipArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		tty  bool
		want clipCmd
		err  string
	}{
		{"wl-copy", nil, false, clipCmd{op: guestproto.KitClipboardWrite}, ""},
		{"wl-copy", []string{"hello", "world"}, false, clipCmd{op: guestproto.KitClipboardWrite, text: []byte("hello world"), hasText: true}, ""},
		{"wl-copy", []string{"--type", "image/png", "-n"}, false, clipCmd{op: guestproto.KitClipboardWrite, typ: "image/png", trim: true}, ""},
		{"wl-copy", []string{"-timage/png"}, false, clipCmd{op: guestproto.KitClipboardWrite, typ: "image/png"}, ""},
		{"wl-copy", []string{"--type=text/html", "--", "-x"}, false, clipCmd{op: guestproto.KitClipboardWrite, typ: "text/html", text: []byte("-x"), hasText: true}, ""},
		{"wl-copy", []string{"--clear", "-t", "x"}, false, clipCmd{op: guestproto.KitClipboardClear}, ""},
		{"wl-copy", []string{"--primary", "--foreground", "--paste-once", "-s", "seat0"}, false, clipCmd{op: guestproto.KitClipboardWrite}, ""},
		{"wl-copy", []string{"--bad"}, false, clipCmd{}, "unknown option"},
		{"wl-copy", []string{"--type"}, false, clipCmd{}, "needs a value"},
		{"wl-copy", []string{"-h"}, false, clipCmd{help: true}, ""},
		{"wl-paste", nil, false, clipCmd{op: guestproto.KitClipboardRead, newline: true}, ""},
		{"wl-paste", []string{"-n", "-t", "text/plain"}, false, clipCmd{op: guestproto.KitClipboardRead, typ: "text/plain"}, ""},
		{"wl-paste", []string{"--list-types", "-t", "x"}, false, clipCmd{op: guestproto.KitClipboardTypes, newline: true}, ""},
		{"wl-paste", []string{"--watch", "cat"}, false, clipCmd{}, "does not work"},
		{"wl-paste", []string{"extra"}, false, clipCmd{}, "unknown argument"},
		{"xclip", nil, false, clipCmd{op: guestproto.KitClipboardWrite}, ""},
		{"xclip", []string{"-selection", "clipboard", "-o"}, false, clipCmd{op: guestproto.KitClipboardRead}, ""},
		{"xclip", []string{"-sel", "c", "-t", "image/png", "-out"}, false, clipCmd{op: guestproto.KitClipboardRead, typ: "image/png"}, ""},
		{"xclip", []string{"-o", "-t", "TARGETS"}, false, clipCmd{op: guestproto.KitClipboardTypes}, ""},
		{"xclip", []string{"-i", "-t", "TARGETS"}, false, clipCmd{}, "only with -o"},
		{"xclip", []string{"-rmlastnl", "a.txt", "-"}, false, clipCmd{op: guestproto.KitClipboardWrite, trim: true, files: []string{"a.txt", "-"}}, ""},
		{"xclip", []string{"-o", "a.txt"}, false, clipCmd{}, "takes no file"},
		{"xclip", []string{"-selection"}, false, clipCmd{}, "needs a value"},
		{"xclip", []string{"-zzz"}, false, clipCmd{}, "unknown option"},
		{"xsel", nil, false, clipCmd{op: guestproto.KitClipboardWrite}, ""},
		{"xsel", nil, true, clipCmd{op: guestproto.KitClipboardRead}, ""},
		{"xsel", []string{"-bo"}, false, clipCmd{op: guestproto.KitClipboardRead}, ""},
		{"xsel", []string{"--clipboard", "--input"}, true, clipCmd{op: guestproto.KitClipboardWrite}, ""},
		{"xsel", []string{"-c"}, false, clipCmd{op: guestproto.KitClipboardClear}, ""},
		{"xsel", []string{"-io"}, false, clipCmd{}, "not both"},
		{"xsel", []string{"-q"}, false, clipCmd{}, "unknown option"},
		{"xsel", []string{"word"}, false, clipCmd{}, "unknown argument"},
		{"pbcopy", nil, false, clipCmd{op: guestproto.KitClipboardWrite}, ""},
		{"clip.exe", []string{"/?"}, false, clipCmd{help: true}, ""},
		{"pbpaste", []string{"-Prefer", "txt"}, false, clipCmd{op: guestproto.KitClipboardRead}, ""},
		{"pbpaste", []string{"x"}, false, clipCmd{}, "unknown argument"},
		{"cat", nil, false, clipCmd{}, "not a clipboard helper"},
	}
	for _, tt := range tests {
		got, err := parseClipArgs(tt.name, tt.args, tt.tty)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%s %q: error %v, want %q", tt.name, tt.args, err, tt.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s %q: %v", tt.name, tt.args, err)
			continue
		}
		if got.op != tt.want.op || got.typ != tt.want.typ || !bytes.Equal(got.text, tt.want.text) || got.hasText != tt.want.hasText ||
			!slices.Equal(got.files, tt.want.files) || got.newline != tt.want.newline || got.trim != tt.want.trim || got.help != tt.want.help {
			t.Errorf("%s %q = %+v, want %+v", tt.name, tt.args, got, tt.want)
		}
	}
	// A usage error has no control character of the arguments.
	if _, err := parseClipArgs("wl-copy", []string{"--\x1b[31mbad"}, false); err == nil || strings.ContainsRune(err.Error(), 0x1b) {
		t.Errorf("error %q", err)
	}
}

func TestMakeKitClipboard(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "run", "shim")
	helpers := filepath.Join(dir, filepath.Base(guestproto.KitClipboardDir))
	for i := range 2 {
		if err := makeKitClipboard(dir, exe, "/proc/self/exe"); err != nil {
			t.Fatalf("make %d: %v", i, err)
		}
		for _, h := range guestproto.KitClipboardHelpers {
			if target, err := os.Readlink(filepath.Join(helpers, h)); err != nil || target != exe {
				t.Fatalf("make %d: %s links to %q, %v", i, h, target, err)
			}
		}
	}
	fi, err := os.Lstat(helpers)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("the helper folder: %v %v", fi, err)
	}

	// With no usable path of sandpit-init, the helpers link to a copy.
	if err := makeKitClipboard(dir, "", "/proc/self/exe"); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(helpers, clipboardCopy)
	if fi, err := os.Stat(copyPath); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("the copy: %v %v", fi, err)
	}
	if target, err := os.Readlink(filepath.Join(helpers, "wl-copy")); err != nil || target != clipboardCopy {
		t.Fatalf("wl-copy links to %q, %v", target, err)
	}

	// An old regular file is replaced; a folder is refused.
	h := filepath.Join(helpers, "xclip")
	if err := os.Remove(h); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, h, "old", 0o755)
	if err := makeKitClipboard(dir, exe, "/proc/self/exe"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(h); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the old file stays: %v", err)
	}
	if err := os.Remove(h); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(h, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := makeKitClipboard(dir, exe, "/proc/self/exe"); err == nil {
		t.Error("replaced a folder")
	}

	// A symbolic link in the place of the folder of the helpers is refused.
	other := filepath.Join(t.TempDir(), "shim")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(other, filepath.Base(guestproto.KitClipboardDir))); err != nil {
		t.Fatal(err)
	}
	if err := makeKitClipboard(other, exe, "/proc/self/exe"); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("a linked folder: %v", err)
	}
}

func TestKitClipboardPath(t *testing.T) {
	on := &guestproto.KitConfig{Clipboard: true}
	dir := guestproto.KitClipboardDir
	tests := []struct {
		kc   *guestproto.KitConfig
		path string
		want string
	}{
		{nil, "/usr/bin", "/usr/bin"},
		{&guestproto.KitConfig{}, "/usr/bin", "/usr/bin"},
		{on, "/usr/bin:/bin", dir + ":/usr/bin:/bin"},
		{on, "", dir + ":" + defaultPath},
		{on, "/a:" + dir + ":/b", dir + ":/a:/b"},
	}
	for _, tt := range tests {
		env := map[string]string{"PATH": tt.path}
		if tt.path == "" {
			delete(env, "PATH")
		}
		kitClipboardPath(tt.kc, env)
		if got := env["PATH"]; got != tt.want {
			t.Errorf("PATH %q with %+v: got %q, want %q", tt.path, tt.kc, got, tt.want)
		}
	}
	// With open-url@1 too, the clipboard folder comes first.
	got := kitExecEnv(&guestproto.KitConfig{Clipboard: true, OpenURL: &guestproto.KitOpenURL{}}, []string{"PATH=/usr/bin"})
	if want := []string{"PATH=" + dir + ":" + guestproto.KitOpenURLDir + ":/usr/bin"}; !slices.Equal(got, want) {
		t.Errorf("kitExecEnv = %q, want %q", got, want)
	}
}

// fakeClipboard is a clipboard server for the helpers. It keeps one
// content and records the requests.
type fakeClipboard struct {
	mu    sync.Mutex
	typ   string
	data  []byte
	reqs  []guestproto.KitClipboardRequest
	fail  string
	addr  string
	close func()
}

func newFakeClipboard(t *testing.T) *fakeClipboard {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeClipboard{addr: ln.Addr().String(), close: func() { ln.Close() }}
	t.Cleanup(f.close)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeClipboard) serve(c net.Conn) {
	defer c.Close()
	req, data, err := guestproto.ReadKitClipboardRequest(bufio.NewReader(c))
	if err != nil {
		_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardError("bad request"), nil)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	if f.fail != "" {
		_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardError(f.fail), nil)
		return
	}
	typ := req.Type
	if typ == "" {
		typ = "text/plain"
	}
	switch req.Op {
	case guestproto.KitClipboardWrite:
		f.typ, f.data = typ, data
		_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardAnswer{OK: true}, nil)
	case guestproto.KitClipboardRead:
		if typ != f.typ {
			_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardError("The clipboard has no content of the type "+typ+"."), nil)
			return
		}
		_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardAnswer{OK: true, Type: typ, Size: int64(len(f.data))}, f.data)
	case guestproto.KitClipboardTypes:
		_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardAnswer{OK: true, Types: []string{f.typ}}, nil)
	case guestproto.KitClipboardClear:
		f.typ, f.data = "", nil
		_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardAnswer{OK: true}, nil)
	}
}

func (f *fakeClipboard) last() guestproto.KitClipboardRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		return guestproto.KitClipboardRequest{}
	}
	return f.reqs[len(f.reqs)-1]
}

func (f *fakeClipboard) content() (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.typ, string(f.data)
}

func TestRunClipboardHelper(t *testing.T) {
	f := newFakeClipboard(t)
	run := func(name, stdin string, tty bool, args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := runClipboardHelper(clipOptions{name: name, stdin: strings.NewReader(stdin), stdout: &out, stderr: &errOut, tty: tty, addr: f.addr}, args)
		return code, out.String(), errOut.String()
	}

	if code, _, e := run("wl-copy", "", false, "hello", "world"); code != 0 || e != "" {
		t.Fatalf("wl-copy: %d %q", code, e)
	}
	if typ, data := f.content(); typ != "text/plain" || data != "hello world" {
		t.Fatalf("content %q %q", typ, data)
	}
	if code, out, _ := run("wl-paste", "", false); code != 0 || out != "hello world\n" {
		t.Fatalf("wl-paste: %d %q", code, out)
	}
	if code, out, _ := run("wl-paste", "", false, "-n"); code != 0 || out != "hello world" {
		t.Fatalf("wl-paste -n: %d %q", code, out)
	}
	if code, _, _ := run("wl-copy", "trim me\n", false, "-n"); code != 0 {
		t.Fatal("wl-copy -n")
	}
	if _, data := f.content(); data != "trim me" {
		t.Fatalf("trimmed content %q", data)
	}
	if code, _, _ := run("xsel", "from xsel", false); code != 0 {
		t.Fatal("xsel")
	}
	if code, out, _ := run("xsel", "", true); code != 0 || out != "from xsel" {
		t.Fatalf("xsel on a terminal: %d %q", code, out)
	}
	if code, out, _ := run("pbpaste", "", false); code != 0 || out != "from xsel" {
		t.Fatalf("pbpaste: %d %q", code, out)
	}

	// xclip with files and an image.
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "a"), "A", 0o644)
	writeTestFile(t, filepath.Join(dir, "b"), "B", 0o644)
	if code, _, e := run("xclip", "-", false, "-selection", "clipboard", filepath.Join(dir, "a"), "-", filepath.Join(dir, "b")); code != 0 {
		t.Fatalf("xclip files: %d %q", code, e)
	}
	if _, data := f.content(); data != "A-B" {
		t.Fatalf("xclip content %q", data)
	}
	if code, _, e := run("xclip", "", false, filepath.Join(dir, "missing")); code != 1 || !strings.Contains(e, "Cannot open the file") {
		t.Fatalf("xclip with a missing file: %d %q", code, e)
	}
	if code, _, _ := run("xclip", "\x89PNG", false, "-t", "image/png"); code != 0 {
		t.Fatal("xclip image")
	}
	if code, out, _ := run("xclip", "", false, "-o", "-t", "image/png"); code != 0 || out != "\x89PNG" {
		t.Fatalf("xclip -o image: %d %q", code, out)
	}
	if code, out, _ := run("wl-paste", "", false, "--type", "image/png"); code != 0 || out != "\x89PNG" {
		t.Fatalf("wl-paste of an image adds a newline: %d %q", code, out)
	}
	if code, out, _ := run("xclip", "", false, "-o", "-t", "TARGETS"); code != 0 || out != "image/png\n" {
		t.Fatalf("xclip TARGETS: %d %q", code, out)
	}
	if code, _, e := run("wl-paste", "", false); code != 1 || !strings.Contains(e, "no content of the type text/plain") {
		t.Fatalf("wl-paste of absent text: %d %q", code, e)
	}
	if code, _, _ := run("xsel", "", false, "--clear"); code != 0 || f.last().Op != guestproto.KitClipboardClear {
		t.Fatal("xsel --clear")
	}

	// Usage, type, answer and connection errors.
	if code, _, e := run("wl-copy", "", false, "--bad"); code != 2 || !strings.HasPrefix(e, "wl-copy: ") {
		t.Fatalf("usage error: %d %q", code, e)
	}
	if code, _, e := run("wl-copy", "x", false, "-t", "not a type"); code != 2 || e == "" {
		t.Fatalf("type error: %d %q", code, e)
	}
	if code, out, _ := run("pbcopy", "", false, "--help"); code != 0 || !strings.Contains(out, "clipboard of the sandbox") {
		t.Fatalf("help: %d %q", code, out)
	}
	f.mu.Lock()
	f.fail = "The kits of this sandbox may not write this type to the clipboard: text/plain"
	f.mu.Unlock()
	if code, _, e := run("pbcopy", "x", false); code != 1 || !strings.Contains(e, "may not write") {
		t.Fatalf("refused: %d %q", code, e)
	}
	f.close()
	if code, _, e := run("pbpaste", "", false); code != 1 || !strings.Contains(e, "Cannot connect to the clipboard") {
		t.Fatalf("no clipboard: %d %q", code, e)
	}
}

// TestKitClipboardBoot checks that the boot makes the helpers before the
// install hooks, that the hooks get their folder first in the PATH, and
// that kit.start makes a removed helper again.
func TestKitClipboardBoot(t *testing.T) {
	kc := &guestproto.KitConfig{
		Clipboard: true,
		Install: []guestproto.KitHook{{
			Kit:  "example.com/kit:1",
			Name: "install hook 0: path",
			Argv: []string{"/bin/sh", "-c", `printf '%s\n' "$PATH"`},
			User: kitHookUserForTest(),
		}},
	}
	g, s := startOpenURLGuest(t, guestproto.Config{Kit: kc})
	helper := s.path(filepath.Join(guestproto.KitClipboardDir, "wl-paste"))
	if _, err := os.Lstat(helper); err != nil {
		t.Fatalf("no helper after the boot: %v", err)
	}
	resp := g.kitCall(guestproto.OpKitInstall)
	if !resp.OK || len(resp.Kit) != 1 {
		t.Fatalf("kit.install = %+v", resp)
	}
	if out := string(resp.Kit[0].Output); !strings.HasPrefix(out, guestproto.KitClipboardDir+":") {
		t.Errorf("the PATH of the hook does not start with the helper folder: %q", out)
	}
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	if _, err := os.Lstat(helper); err != nil {
		t.Errorf("kit.start did not make the helper again: %v", err)
	}

	_, s = startOpenURLGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{}})
	if _, err := os.Lstat(s.path(guestproto.KitClipboardDir)); !os.IsNotExist(err) {
		t.Errorf("a sandbox with no clipboard has helpers (%v)", err)
	}
}

// TestKitDockerAuthGuest checks that the guest writes the Docker
// configuration before the install hooks, and writes it again at
// kit.start.
func TestKitDockerAuthGuest(t *testing.T) {
	_, uid, _ := agentUserForTest()
	const config = `{"auths":{"ghcr.io":{"auth":"cGg6cGg="}}}`
	kc := &guestproto.KitConfig{
		DockerAuth: []byte(config),
		Install: []guestproto.KitHook{{
			Kit:  "example.com/kit:1",
			Name: "install hook 0: true",
			Argv: []string{"/bin/true"},
			User: kitHookUserForTest(),
		}},
	}
	g, s := startOpenURLGuest(t, guestproto.Config{Kit: kc})
	file := s.path(guestproto.KitDockerConfig)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the file exists before kit.install: %v", err)
	}
	if resp := g.kitCall(guestproto.OpKitInstall); !resp.OK {
		t.Fatalf("kit.install = %+v", resp)
	}
	checkTestFile(t, file, config, 0o644, uid)
	if fi, err := os.Stat(filepath.Dir(file)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the folder: %v %v", fi, err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	checkTestFile(t, file, config, 0o644, uid)
	if strings.Contains(g.log.String(), "cGg6cGg=") {
		t.Error("the guest log has the Docker configuration")
	}
}
