package sandbox

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// clipboardCap returns a clipboard@1 request with the filters.
func clipboardCap(t *testing.T, c spec.Clipboard, optional bool) spec.Capability {
	t.Helper()
	got, err := spec.CapabilityWithConfig(kitCap(t, "clipboard@1", optional), c)
	if err != nil {
		t.Fatal(err)
	}
	return *got
}

// clipTypes returns a filter list.
func clipTypes(types ...string) *[]string { return &types }

func TestDirClipboard(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "clip")
	d := &dirClipboard{dir: dir}
	if types, err := d.Types(ctx); err != nil || len(types) != 0 {
		t.Fatalf("Types of an empty clipboard: %v %v", types, err)
	}
	if _, ok, err := d.Read(ctx, mediaText); ok || err != nil {
		t.Fatalf("Read of an empty clipboard: %v %v", ok, err)
	}
	if err := d.Write(ctx, mediaText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the folder: %v %v", fi, err)
	}
	if data, ok, err := d.Read(ctx, mediaText); !ok || err != nil || string(data) != "hello" {
		t.Fatalf("Read text: %q %v %v", data, ok, err)
	}
	if err := d.Write(ctx, mediaPNG, []byte("\x89PNG")); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := d.Read(ctx, mediaText); ok {
		t.Fatal("a write of image/png kept the text")
	}
	if types, _ := d.Types(ctx); !slices.Equal(types, []string{mediaPNG}) {
		t.Fatalf("Types %v", types)
	}
	if err := d.Write(ctx, "application/json", []byte("{}")); !errors.Is(err, errClipType) {
		t.Fatalf("Write of another type: %v", err)
	}
	if _, ok, _ := d.Read(ctx, "application/json"); ok {
		t.Fatal("Read of another type worked")
	}
	if err := d.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if types, _ := d.Types(ctx); len(types) != 0 {
		t.Fatalf("Types after Clear %v", types)
	}
	// Empty text is content.
	if err := d.Write(ctx, mediaText, nil); err != nil {
		t.Fatal(err)
	}
	if data, ok, _ := d.Read(ctx, mediaText); !ok || len(data) != 0 {
		t.Fatalf("Read of empty text: %q %v", data, ok)
	}
	// Content that is too large, or that is not a regular file, is
	// absent. No temporary file stays.
	big := make([]byte, guestproto.MaxKitClipboardBytes+1)
	if err := os.WriteFile(filepath.Join(dir, kitClipboardText), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.Read(ctx, mediaText); ok || err != nil {
		t.Fatalf("Read of a large content: %v %v", ok, err)
	}
	if types, _ := d.Types(ctx); len(types) != 0 {
		t.Fatalf("Types with a large content %v", types)
	}
	_ = os.Remove(filepath.Join(dir, kitClipboardText))
	if err := os.Mkdir(filepath.Join(dir, kitClipboardText), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.Read(ctx, mediaText); ok || err != nil {
		t.Fatalf("Read of a folder: %v %v", ok, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".clip-") {
			t.Errorf("a temporary file stayed: %s", e.Name())
		}
	}
}

// fakeClipStore is a clipboardStore whose writes fail with err.
type fakeClipStore struct {
	dirClipboard
	err error
}

func (f *fakeClipStore) Write(ctx context.Context, typ string, data []byte) error {
	if f.err != nil {
		return f.err
	}
	return f.dirClipboard.Write(ctx, typ, data)
}

func newTestClipboard(t *testing.T, filter spec.Clipboard) *kitClipboard {
	t.Helper()
	return &kitClipboard{sandbox: "box", filter: filter, store: &dirClipboard{dir: t.TempDir()}, sem: make(chan struct{}, kitClipboardConns)}
}

func TestKitClipboardHandle(t *testing.T) {
	ctx := context.Background()
	k := newTestClipboard(t, spec.Clipboard{Read: clipTypes("text/plain"), Write: clipTypes("text/plain", "image/png")})
	req := func(op, typ string) guestproto.KitClipboardRequest {
		return guestproto.KitClipboardRequest{Op: op, Type: typ}
	}
	wantErr := func(a guestproto.KitClipboardAnswer, prefix string) {
		t.Helper()
		if a.OK || !strings.HasPrefix(a.Error, prefix) {
			t.Fatalf("answer %+v, want the error %q", a, prefix)
		}
	}

	if a, _ := k.handle(ctx, req(guestproto.KitClipboardWrite, ""), []byte("hello")); !a.OK {
		t.Fatalf("write text: %+v", a)
	}
	a, data := k.handle(ctx, req(guestproto.KitClipboardRead, "TEXT/PLAIN; charset=utf-8"), nil)
	if !a.OK || a.Type != mediaText || string(data) != "hello" || a.Size != 5 {
		t.Fatalf("read text: %+v %q", a, data)
	}
	if a, _ := k.handle(ctx, req(guestproto.KitClipboardTypes, ""), nil); !a.OK || !slices.Equal(a.Types, []string{mediaText}) {
		t.Fatalf("types: %+v", a)
	}
	a, _ = k.handle(ctx, req(guestproto.KitClipboardRead, mediaPNG), nil)
	wantErr(a, msgClipNoRead)
	a, _ = k.handle(ctx, req(guestproto.KitClipboardWrite, "application/json"), []byte("{}"))
	wantErr(a, msgClipNoWrite)
	if a, _ := k.handle(ctx, req(guestproto.KitClipboardWrite, "image/x-png"), []byte("\x89PNG")); !a.OK {
		t.Fatalf("write png: %+v", a)
	}
	// The read filter hides image/png from the list.
	if a, _ := k.handle(ctx, req(guestproto.KitClipboardTypes, ""), nil); !a.OK || len(a.Types) != 0 {
		t.Fatalf("types with png only: %+v", a)
	}
	a, _ = k.handle(ctx, req(guestproto.KitClipboardRead, mediaText), nil)
	wantErr(a, msgClipAbsent)
	if a, _ := k.handle(ctx, req(guestproto.KitClipboardClear, ""), nil); !a.OK {
		t.Fatalf("clear: %+v", a)
	}
	a, _ = k.handle(ctx, req("paste", ""), nil)
	wantErr(a, msgClipBad)
	a, _ = k.handle(ctx, req(guestproto.KitClipboardRead, "not a type"), nil)
	wantErr(a, msgClipBad)

	// A filter with no write refuses a clear; one with no read lists
	// nothing.
	ro := newTestClipboard(t, spec.Clipboard{Read: clipTypes(), Write: clipTypes()})
	a, _ = ro.handle(ctx, req(guestproto.KitClipboardClear, ""), nil)
	wantErr(a, msgClipNoClear)
	if a, _ := ro.handle(ctx, req(guestproto.KitClipboardTypes, ""), nil); !a.OK || len(a.Types) != 0 {
		t.Fatalf("types with no read: %+v", a)
	}

	// A busy clipboard, an ended clipboard, and the errors of a store.
	for range kitClipboardConns {
		k.sem <- struct{}{}
	}
	a, _ = k.handle(ctx, req(guestproto.KitClipboardTypes, ""), nil)
	wantErr(a, msgClipBusy)
	for range kitClipboardConns {
		<-k.sem
	}
	k.end()
	a, _ = k.handle(ctx, req(guestproto.KitClipboardTypes, ""), nil)
	wantErr(a, msgClipEnded)

	all := spec.Clipboard{}
	for _, c := range []struct {
		host bool
		err  error
		want string
	}{
		{false, errClipType, msgClipType},
		{true, errClipType, msgClipHostType},
		{true, errors.New("exit status 1"), msgClipFailed},
		{false, errors.New("disk full"), msgClipStore},
	} {
		h := &kitClipboard{filter: all, store: &fakeClipStore{dirClipboard: dirClipboard{dir: t.TempDir()}, err: c.err}, host: c.host, sem: make(chan struct{}, 1)}
		a, _ := h.handle(ctx, req(guestproto.KitClipboardWrite, "text/html"), []byte("<b>x</b>"))
		wantErr(a, c.want)
	}
}

func TestKitClipboardServe(t *testing.T) {
	k := newTestClipboard(t, spec.Clipboard{})
	call := func(send func(c net.Conn)) (guestproto.KitClipboardAnswer, []byte) {
		t.Helper()
		guest, local := net.Pipe()
		go k.serve(context.Background(), local)
		_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
		send(guest)
		a, data, err := guestproto.ReadKitClipboardAnswer(bufio.NewReader(guest))
		if err != nil {
			t.Fatal(err)
		}
		_ = guest.Close()
		return a, data
	}
	a, _ := call(func(c net.Conn) {
		_ = guestproto.WriteKitClipboardRequest(c, guestproto.KitClipboardRequest{Op: guestproto.KitClipboardWrite, Type: mediaText, Size: 3}, []byte("abc"))
	})
	if !a.OK {
		t.Fatalf("write: %+v", a)
	}
	a, data := call(func(c net.Conn) {
		_ = guestproto.WriteKitClipboardRequest(c, guestproto.KitClipboardRequest{Op: guestproto.KitClipboardRead, Type: mediaText}, nil)
	})
	if !a.OK || string(data) != "abc" {
		t.Fatalf("read: %+v %q", a, data)
	}
	a, _ = call(func(c net.Conn) { _, _ = c.Write([]byte("\xff\xff\xff\xffgarbage")) })
	if a.OK || a.Error != msgClipBad {
		t.Fatalf("a bad request: %+v", a)
	}

	// The service of a sandbox with no state refuses each request.
	svc := kitClipboardService("no-such-sandbox")
	guest, local := net.Pipe()
	go svc.serve(context.Background(), local)
	_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
	_ = guestproto.WriteKitClipboardRequest(guest, guestproto.KitClipboardRequest{Op: guestproto.KitClipboardTypes}, nil)
	a, _, err := guestproto.ReadKitClipboardAnswer(bufio.NewReader(guest))
	if err != nil || a.OK || a.Error != msgClipEnded {
		t.Fatalf("a sandbox with no state: %+v %v", a, err)
	}
	_ = guest.Close()
}

// TestKitClipboardServiceLimit checks that the service reads at most
// kitClipboardConns requests at the same time: a connection that comes
// when the others are open waits, and gets its answer when one of them
// ends.
func TestKitClipboardServiceLimit(t *testing.T) {
	const id = "sb-clip-limit"
	setKitClipboard(id, newTestClipboard(t, spec.Clipboard{}))
	t.Cleanup(func() { endKitClipboard(id) })
	svc := kitClipboardService(id)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var held []net.Conn
	for range kitClipboardConns {
		guest, local := net.Pipe()
		go svc.serve(ctx, local)
		held = append(held, guest)
	}
	waittest.Blocked(t, kitClipboardConns, "guestproto.ReadKitClipboardRequest")

	guest, local := net.Pipe()
	defer guest.Close()
	go svc.serve(ctx, local)
	_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
	sent := make(chan error, 1)
	go func() {
		sent <- guestproto.WriteKitClipboardRequest(guest, guestproto.KitClipboardRequest{Op: guestproto.KitClipboardTypes}, nil)
	}()
	select {
	case err := <-sent:
		t.Fatalf("the service read a request over the limit (%v)", err)
	case <-time.After(200 * time.Millisecond):
	}

	// One held connection ends: the waiting request gets its answer.
	_ = held[0].Close()
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	a, _, err := guestproto.ReadKitClipboardAnswer(bufio.NewReader(guest))
	if err != nil || !a.OK {
		t.Fatalf("the waiting request: %+v %v", a, err)
	}
	for _, c := range held[1:] {
		_ = c.Close()
	}
}

func TestFindHostClipboard(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	look := func(have ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			if slices.Contains(have, n) {
				return "/usr/bin/" + n, nil
			}
			return "", exec.ErrNotFound
		}
	}
	cases := []struct {
		name   string
		getenv func(string) string
		look   func(string) (string, error)
		goos   string
		read   string
		text   bool
	}{
		{"wayland", env(map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}), look("wl-copy", "wl-paste", "xclip"), "linux", "wl-paste --no-newline --type text/plain", false},
		{"x11", env(map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}), look("wl-copy", "xclip"), "linux", "xclip -selection clipboard -t text/plain -o", false},
		{"darwin", env(nil), look("pbcopy", "pbpaste"), "darwin", "pbpaste -Prefer txt", true},
		{"windows", env(nil), look("powershell.exe"), "windows", "powershell.exe", true},
		{"no display", env(nil), look("wl-copy", "wl-paste", "xclip"), "linux", "", false},
		{"no program", env(map[string]string{"DISPLAY": ":0"}), look(), "freebsd", "", false},
	}
	for _, c := range cases {
		h := findHostClipboard(c.getenv, c.look, c.goos)
		if c.read == "" {
			if h != nil {
				t.Errorf("%s: a host clipboard", c.name)
			}
			continue
		}
		if h == nil {
			t.Errorf("%s: no host clipboard", c.name)
			continue
		}
		if got := strings.Join(h.read(mediaText), " "); !strings.HasPrefix(got, c.read) || h.textOnly != c.text {
			t.Errorf("%s: read %q, text only %v", c.name, got, h.textOnly)
		}
		// Only pbcopy and pbpaste need a locale for UTF-8 text.
		if utf8 := slices.Contains(h.env, "LC_ALL=en_US.UTF-8"); utf8 != (c.goos == "darwin") {
			t.Errorf("%s: the environment %q", c.name, h.env)
		}
		for _, argv := range [][]string{h.read(mediaPNG), h.write(mediaPNG), h.list, h.clear} {
			if strings.Contains(strings.Join(argv, " "), "hello") {
				t.Errorf("%s: an argument list has content", c.name)
			}
		}
	}
}

func TestHostClipboardPrograms(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	ctx := context.Background()
	dir := t.TempDir()
	file := func(typ string) string { return filepath.Join(dir, strings.ReplaceAll(typ, "/", "_")) }
	h := &hostClipboard{
		read:  func(typ string) []string { return []string{"sh", "-c", `cat "$0"`, file(typ)} },
		write: func(typ string) []string { return []string{"sh", "-c", `rm -f "$1"/*; cat > "$0"`, file(typ), dir} },
		list:  []string{"sh", "-c", `ls "$0" | tr _ / ; echo TARGETS; echo "not a type"`, dir},
		clear: []string{"sh", "-c", `rm -f "$0"/*`, dir},
	}
	if err := h.Write(ctx, mediaText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if data, ok, err := h.Read(ctx, mediaText); !ok || err != nil || string(data) != "hello" {
		t.Fatalf("Read %q %v %v", data, ok, err)
	}
	if types, err := h.Types(ctx); err != nil || !slices.Equal(types, []string{mediaText}) {
		t.Fatalf("Types %v %v", types, err)
	}
	if _, ok, _ := h.Read(ctx, mediaPNG); ok {
		t.Fatal("a failed program gave content")
	}
	if err := h.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if types, _ := h.Types(ctx); len(types) != 0 {
		t.Fatalf("Types after Clear %v", types)
	}
	// A program that gives too much is absent.
	big := &hostClipboard{read: func(string) []string {
		return []string{"sh", "-c", "head -c " + strconv.Itoa(guestproto.MaxKitClipboardBytes+10) + " /dev/zero"}
	}}
	if _, ok, _ := big.Read(ctx, mediaText); ok {
		t.Fatal("a large content was read")
	}
	// A text-only clipboard refuses other types, and lists text only.
	txt := &hostClipboard{read: h.read, write: h.write, textOnly: true}
	if err := txt.Write(ctx, mediaPNG, []byte("x")); !errors.Is(err, errClipType) {
		t.Fatalf("Write png: %v", err)
	}
	if err := txt.Write(ctx, mediaText, []byte("t")); err != nil {
		t.Fatal(err)
	}
	if types, _ := txt.Types(ctx); !slices.Equal(types, []string{mediaText}) {
		t.Fatalf("Types of a text clipboard %v", types)
	}
	if err := txt.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := txt.Read(ctx, mediaText); ok {
		t.Fatal("empty text of a text clipboard is content")
	}
	// The programs get env after the environment of the daemon.
	t.Setenv("LC_ALL", "C")
	loc := &hostClipboard{read: func(string) []string { return []string{"sh", "-c", `printf %s "$LC_ALL"`} }, env: []string{"LC_ALL=en_US.UTF-8"}}
	if data, _, err := loc.Read(ctx, mediaText); err != nil || string(data) != "en_US.UTF-8" {
		t.Fatalf("the locale of a program: %q %v", data, err)
	}
}

// withHostClipboard replaces kitHostClipboard for the test.
func withHostClipboard(t *testing.T, store clipboardStore) {
	t.Helper()
	old := kitHostClipboard
	kitHostClipboard = func() clipboardStore { return store }
	t.Cleanup(func() { kitHostClipboard = old })
}

// clipboardKit writes a kit with clipboard@1 and grants it.
func clipboardKit(te *testEnv, c spec.Clipboard, optional bool) string {
	te.t.Helper()
	ref := writeRuntimeKitLayout(te.t, nil, kitCap(te.t, "long-running@1", false), clipboardCap(te.t, c, optional))
	grantKit(te, ref)
	return ref
}

// startClipboardBox makes and starts a sandbox whose guest can make the
// clipboard helpers and serves OpPortReverse.
func startClipboardBox(te *testEnv, name, ref string, opts *KitOptions) (*Sandbox, <-chan *reverseCall) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts})
	calls := te.setReverseGuest(sb.ID, nil)
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.features = append(g.features, guestproto.FeatureKitClipboard)
	g.mu.Unlock()
	te.mustOp(te.m.Start(bg, name))
	return te.get(name), calls
}

// guestClipboard sends one helper request through the guest connection
// of a reverse call.
func guestClipboard(t *testing.T, c *reverseCall, req guestproto.KitClipboardRequest, data []byte) (guestproto.KitClipboardAnswer, []byte) {
	t.Helper()
	if err := guestproto.WriteJSON(c.st, guestproto.Response{OK: true}); err != nil {
		t.Fatal(err)
	}
	_ = c.st.SetDeadline(time.Now().Add(10 * time.Second))
	fc := guestproto.NewForwardConn(c.st)
	if err := guestproto.WriteKitClipboardRequest(fc, req, data); err != nil {
		t.Fatal(err)
	}
	a, out, err := guestproto.ReadKitClipboardAnswer(bufio.NewReader(fc))
	if err != nil {
		t.Fatal(err)
	}
	_ = fc.CloseWrite()
	_ = fc.Close()
	close(c.done)
	return a, out
}

// TestKitClipboardStart checks a start with clipboard@1: the guest config
// turns the helpers on, the guest listens on the clipboard port before the
// install hooks, a helper request reaches the clipboard of the sandbox,
// and a stop ends it.
func TestKitClipboardStart(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := clipboardKit(te, spec.Clipboard{Read: clipTypes("text/plain"), Write: clipTypes("text/*")}, false)
	sb, calls := startClipboardBox(te, "clip", ref, nil)

	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil || !kc.Clipboard {
		t.Fatalf("guest kit config %+v", kc)
	}
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	var ops []string
	for _, r := range g.reqs {
		if r.Op == guestproto.OpPortReverse || r.Op == guestproto.OpKitInstall {
			ops = append(ops, r.Op)
		}
	}
	g.mu.Unlock()
	if len(ops) < 2 || ops[0] != guestproto.OpPortReverse {
		t.Fatalf("guest calls %q, want port.reverse before kit.install", ops)
	}
	c := nextReverse(t, calls)
	if c.req.GuestPort != guestproto.KitClipboardPort {
		t.Fatalf("reverse call %+v", c.req)
	}
	a, _ := guestClipboard(t, c, guestproto.KitClipboardRequest{Op: guestproto.KitClipboardWrite, Type: mediaText, Size: 5}, []byte("hello"))
	if !a.OK {
		t.Fatalf("write: %+v", a)
	}
	got, err := os.ReadFile(filepath.Join(te.mi.paths.SandboxDataDir(sb.ID), kitClipboardDir, kitClipboardText))
	if err != nil || string(got) != "hello" {
		t.Fatalf("the clipboard file: %q %v", got, err)
	}
	c = nextReverse(t, calls)
	a, data := guestClipboard(t, c, guestproto.KitClipboardRequest{Op: guestproto.KitClipboardRead}, nil)
	if !a.OK || string(data) != "hello" {
		t.Fatalf("read: %+v %q", a, data)
	}

	if kitClipboardFor(sb.ID) == nil {
		t.Fatal("no clipboard state")
	}
	te.mustOp(te.m.Stop(bg, "clip", time.Second))
	if kitClipboardFor(sb.ID) != nil {
		t.Fatal("a clipboard state after the stop")
	}
	// The clipboard of the sandbox stays until the sandbox goes.
	te.mustOp(te.m.Remove(bg, "clip", true))
	if _, err := os.Stat(filepath.Join(te.mi.paths.SandboxDataDir(sb.ID), kitClipboardDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the clipboard folder stays after the removal: %v", err)
	}
}

// TestKitClipboardHost checks the clipboard of the host: a sandbox with
// clipboard_isolated false uses it, and a host with no clipboard program
// withholds clipboard@1.
func TestKitClipboardHost(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	host := &dirClipboard{dir: t.TempDir()}
	withHostClipboard(t, host)
	ref := clipboardKit(te, spec.Clipboard{}, false)
	off := false
	sb, calls := startClipboardBox(te, "hostclip", ref, &KitOptions{ClipboardIsolated: &off})
	c := nextReverse(t, calls)
	if a, _ := guestClipboard(t, c, guestproto.KitClipboardRequest{Op: guestproto.KitClipboardWrite, Size: 4}, []byte("host")); !a.OK {
		t.Fatalf("write: %+v", a)
	}
	if data, ok, _ := host.Read(context.Background(), mediaText); !ok || string(data) != "host" {
		t.Fatalf("the host clipboard has %q", data)
	}
	if _, err := os.Stat(filepath.Join(te.mi.paths.SandboxDataDir(sb.ID), kitClipboardDir)); !errors.Is(err, os.ErrNotExist) {
		t.Error("a sandbox with the host clipboard has its own clipboard")
	}
	te.mustOp(te.m.Stop(bg, "hostclip", time.Second))

	// No clipboard program on the host: a required entry fails at the
	// create, and an optional entry is skipped.
	withHostClipboard(t, nil)
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "noclip", Kits: []kits.RefArgs{{Ref: ref}},
		KitOptions: &KitOptions{ClipboardIsolated: &off}})), CodeInvalid, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "clipboard@1") || !strings.Contains(e.Hint, "--reject-capability clipboard@1") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	optional := clipboardKit(te, spec.Clipboard{}, true)
	sb = te.create(CreateRequest{Agent: "shell", Name: "optclip", Kits: []kits.RefArgs{{Ref: optional}}, KitOptions: &KitOptions{ClipboardIsolated: &off}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "optclip"))
	if kc := te.drv.spec(sb.ID).Guest.Kit; kc == nil || kc.Clipboard {
		t.Errorf("a skipped clipboard: %+v", kc)
	}
	if !kitSkipped(te, "optclip", "clipboard@1") {
		t.Error("the kit state does not record the skip")
	}
	// The isolated clipboard needs no program of the host.
	isolated := te.create(CreateRequest{Agent: "shell", Name: "isoclip", Kits: []kits.RefArgs{{Ref: ref}}})
	if isolated == nil {
		t.Fatal("no sandbox")
	}
}

// TestKitClipboardNeedsGuest checks that a start fails when the guest
// agent cannot make the clipboard helpers.
func TestKitClipboardNeedsGuest(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := clipboardKit(te, spec.Clipboard{}, false)
	sb := te.create(CreateRequest{Agent: "shell", Name: "oldguest", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setReverseGuest(sb.ID, nil)
	op, err := te.m.Start(bg, "oldguest")
	xe := te.wantOpFailed(op, err, CodeUnavailable, "")
	if !strings.Contains(xe.Message, "clipboard@1") {
		t.Errorf("message %q", xe.Message)
	}
}
