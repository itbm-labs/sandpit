package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// clipboard@1: a clipboard for the kits.
//
// The guest agent makes the clipboard helpers (wl-copy, wl-paste, xclip,
// xsel, pbcopy, pbpaste and clip.exe) before the install hooks, and puts
// their folder first in the PATH (guest clipboard.go). Each helper sends
// one request to 127.0.0.1:guestproto.KitClipboardPort in the guest. The
// daemon serves the port itself (kitLocalService), so no clipboard
// content goes through the guest agent or the network.
//
// The clipboard of a sandbox is one of these:
//
//   - With kit_options.clipboard_isolated (the default), the clipboard of
//     the sandbox only: the folder kit-clipboard in the data folder of the
//     sandbox. The file "text" holds text/plain as UTF-8, and the file
//     "image.png" holds image/png. A write of one type replaces the file
//     of that type and removes the other file. The clipboard keeps no
//     other type. The folder goes when the sandbox goes.
//   - With clipboard_isolated false, the clipboard of the daemon host:
//     wl-copy and wl-paste with Wayland, xclip with X11, pbcopy and
//     pbpaste on macOS, and PowerShell on Windows. macOS and Windows give
//     text only. When no such program works, the daemon does not claim
//     clipboard@1 (kitClipboardClaim): the kits must not need it, and an
//     optional entry is skipped.
//
// Each request reads the clipboard again, so a read gives the content of
// now. The filters of the kits (spec.Clipboard) apply to each request,
// by the canonical media type: a read needs the read filter, and a write
// or a clear needs the write filter. A list of the types gives only the
// types that the read filter admits. The content is at most
// guestproto.MaxKitClipboardBytes bytes: a larger content is absent for
// a read, and a larger write fails. The daemon serves at most
// kitClipboardConns requests of a sandbox at the same time.
//
// The first policy step of a start (Phase) records the clipboard state of
// the sandbox. A stop ends the state, and then the daemon refuses each
// request. No log line, event or error holds clipboard content.

func init() { registerKitHandler(kitClipboardHandler{}) }

const (
	// kitClipboardDir is the folder of the clipboard of the sandbox in
	// the data folder of the sandbox.
	kitClipboardDir = "kit-clipboard"
	// The files of the clipboard of the sandbox.
	kitClipboardText = "text"
	kitClipboardPNG  = "image.png"
	// kitClipboardConns is the largest number of requests of a sandbox
	// at the same time.
	kitClipboardConns = 2
	// kitClipboardWait limits one request of a helper.
	kitClipboardWait = time.Minute
	// kitClipboardCmdWait limits one program of the host clipboard.
	kitClipboardCmdWait = 10 * time.Second
	// The media types of the clipboard of the sandbox.
	mediaText = "text/plain"
	mediaPNG  = "image/png"
)

// The reason of kitClipboardClaim. It names no path.
const kitClipboardNoHost = "no clipboard program of the daemon host works (wl-copy and wl-paste, xclip, pbcopy and pbpaste, or PowerShell); use --kit-clipboard-isolated"

// The answers to the guest. They hold no clipboard content.
const (
	msgClipEnded    = "The clipboard permission of this sandbox does not apply now."
	msgClipBusy     = "The clipboard is busy. Try again."
	msgClipBad      = "The clipboard request is not valid."
	msgClipNoRead   = "The kits of this sandbox may not read this type from the clipboard: "
	msgClipNoWrite  = "The kits of this sandbox may not write this type to the clipboard: "
	msgClipNoClear  = "The kits of this sandbox may not write to the clipboard."
	msgClipAbsent   = "The clipboard has no content of the type "
	msgClipType     = "The clipboard of the sandbox keeps only text/plain and image/png."
	msgClipHostType = "The clipboard of the host takes only text/plain here."
	msgClipFailed   = "The clipboard of the host did not answer."
	msgClipStore    = "Sandpit could not change the clipboard of the sandbox."
)

// clipboardStore is a clipboard. The types are canonical media types.
type clipboardStore interface {
	// Read returns the content of the type. ok is false when the
	// clipboard has no content of the type, or the content is larger
	// than guestproto.MaxKitClipboardBytes.
	Read(ctx context.Context, typ string) (data []byte, ok bool, err error)
	// Write replaces the whole clipboard with data of the type.
	Write(ctx context.Context, typ string, data []byte) error
	// Types returns the types of the content.
	Types(ctx context.Context) ([]string, error)
	// Clear empties the clipboard.
	Clear(ctx context.Context) error
}

// errClipType is the error of a type that the clipboard cannot keep.
var errClipType = errors.New("the clipboard cannot keep the type")

// dirClipboard is the clipboard of a sandbox in a folder.
type dirClipboard struct {
	dir string
	mu  sync.Mutex
}

// clipFile returns the file of the type, or "".
func clipFile(typ string) string {
	switch typ {
	case mediaText:
		return kitClipboardText
	case mediaPNG:
		return kitClipboardPNG
	}
	return ""
}

func (d *dirClipboard) Read(_ context.Context, typ string) ([]byte, bool, error) {
	name := clipFile(typ)
	if name == "" {
		return nil, false, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := readClipFile(filepath.Join(d.dir, name))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errClipLarge) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// errClipLarge tells that a file is larger than the limit.
var errClipLarge = errors.New("the clipboard content is too large")

// readClipFile reads a regular file of at most
// guestproto.MaxKitClipboardBytes bytes.
func readClipFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	data, err := io.ReadAll(io.LimitReader(f, guestproto.MaxKitClipboardBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > guestproto.MaxKitClipboardBytes {
		return nil, errClipLarge
	}
	return data, nil
}

func (d *dirClipboard) Write(_ context.Context, typ string, data []byte) error {
	name := clipFile(typ)
	if name == "" {
		return errClipType
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(d.dir, ".clip-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(d.dir, name))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	other := kitClipboardPNG
	if name == kitClipboardPNG {
		other = kitClipboardText
	}
	if err := os.Remove(filepath.Join(d.dir, other)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *dirClipboard) Types(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, t := range []string{mediaText, mediaPNG} {
		if fi, err := os.Stat(filepath.Join(d.dir, clipFile(t))); err == nil && fi.Mode().IsRegular() && fi.Size() <= guestproto.MaxKitClipboardBytes {
			out = append(out, t)
		}
	}
	return out, nil
}

func (d *dirClipboard) Clear(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, name := range []string{kitClipboardText, kitClipboardPNG} {
		if err := os.Remove(filepath.Join(d.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// hostClipboard is the clipboard of the daemon host, through its
// programs. The argument lists never hold content: the content goes
// through the standard input and output.
type hostClipboard struct {
	// read returns the command that writes the content of the type to
	// its standard output.
	read func(typ string) []string
	// write returns the command that takes the content of the type from
	// its standard input.
	write func(typ string) []string
	// list is the command that lists the types, one on each line. Nil
	// means text/plain only.
	list []string
	// clear is the command that empties the clipboard. Nil writes empty
	// text.
	clear []string
	// textOnly tells that the programs take text/plain only.
	textOnly bool
	// env has variables that the programs get after the environment of the
	// daemon.
	env []string
}

// kitHostClipboard returns the clipboard of the daemon host, or nil when
// no program works. Tests replace it.
var kitHostClipboard = func() clipboardStore {
	if c := findHostClipboard(os.Getenv, exec.LookPath, goruntime.GOOS); c != nil {
		return c
	}
	return nil
}

// findHostClipboard returns the clipboard programs of the host, or nil.
func findHostClipboard(getenv func(string) string, look func(string) (string, error), goos string) *hostClipboard {
	has := func(names ...string) bool {
		for _, n := range names {
			if _, err := look(n); err != nil {
				return false
			}
		}
		return true
	}
	switch goos {
	case "darwin":
		if has("pbcopy", "pbpaste") {
			return &hostClipboard{
				read:     func(string) []string { return []string{"pbpaste", "-Prefer", "txt"} },
				write:    func(string) []string { return []string{"pbcopy"} },
				textOnly: true,
				// pbcopy and pbpaste take the encoding of the text from the
				// locale. A daemon that launchd starts has no locale, and
				// letters outside ASCII would then change.
				env: []string{"LC_ALL=en_US.UTF-8"},
			}
		}
	case "windows":
		if has("powershell.exe") {
			const ps = "powershell.exe"
			return &hostClipboard{
				read: func(string) []string {
					return []string{ps, "-NoProfile", "-NonInteractive", "-Command",
						"[Console]::OutputEncoding=[Text.Encoding]::UTF8; $t=Get-Clipboard -Raw; if ($null -ne $t) { [Console]::Out.Write($t) }"}
				},
				write: func(string) []string {
					return []string{ps, "-NoProfile", "-NonInteractive", "-Command",
						"[Console]::InputEncoding=[Text.Encoding]::UTF8; Set-Clipboard -Value ([Console]::In.ReadToEnd())"}
				},
				clear:    []string{ps, "-NoProfile", "-NonInteractive", "-Command", "Set-Clipboard -Value $null"},
				textOnly: true,
			}
		}
	default:
		if getenv("WAYLAND_DISPLAY") != "" && has("wl-copy", "wl-paste") {
			return &hostClipboard{
				read:  func(t string) []string { return []string{"wl-paste", "--no-newline", "--type", t} },
				write: func(t string) []string { return []string{"wl-copy", "--type", t} },
				list:  []string{"wl-paste", "--list-types"},
				clear: []string{"wl-copy", "--clear"},
			}
		}
		if getenv("DISPLAY") != "" && has("xclip") {
			return &hostClipboard{
				read:  func(t string) []string { return []string{"xclip", "-selection", "clipboard", "-t", t, "-o"} },
				write: func(t string) []string { return []string{"xclip", "-selection", "clipboard", "-t", t, "-i"} },
				list:  []string{"xclip", "-selection", "clipboard", "-t", "TARGETS", "-o"},
			}
		}
	}
	return nil
}

// clipBuffer keeps at most max bytes, and tells when more came.
type clipBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (b *clipBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		b.over = true
		p = p[:max(0, b.max-b.buf.Len())]
	}
	b.buf.Write(p)
	return len(p), nil
}

// run runs argv with stdin as its input. With out, it returns at most
// guestproto.MaxKitClipboardBytes bytes of its output, and over tells
// that more came. The output goes nowhere else: a program that keeps
// running to serve the clipboard (wl-copy, xclip) must not hold the pipe
// of the daemon.
func (h *hostClipboard) run(ctx context.Context, argv []string, stdin []byte, out bool) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, kitClipboardCmdWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if h.env != nil {
		cmd.Env = append(os.Environ(), h.env...)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var buf *clipBuffer
	if out {
		buf = &clipBuffer{max: guestproto.MaxKitClipboardBytes}
		cmd.Stdout = buf
	}
	if err := cmd.Run(); err != nil {
		return nil, false, err
	}
	if buf == nil {
		return nil, false, nil
	}
	return buf.buf.Bytes(), buf.over, nil
}

func (h *hostClipboard) Read(ctx context.Context, typ string) ([]byte, bool, error) {
	if h.textOnly && typ != mediaText {
		return nil, false, nil
	}
	data, over, err := h.run(ctx, h.read(typ), nil, true)
	if err != nil || over {
		// The programs fail when the clipboard has no such content.
		return nil, false, nil
	}
	if h.textOnly && len(data) == 0 {
		return nil, false, nil
	}
	return data, true, nil
}

func (h *hostClipboard) Write(ctx context.Context, typ string, data []byte) error {
	if h.textOnly && typ != mediaText {
		return errClipType
	}
	if data == nil {
		data = []byte{}
	}
	_, _, err := h.run(ctx, h.write(typ), data, false)
	return err
}

func (h *hostClipboard) Types(ctx context.Context) ([]string, error) {
	if h.list == nil {
		if _, ok, _ := h.Read(ctx, mediaText); ok {
			return []string{mediaText}, nil
		}
		return nil, nil
	}
	data, _, err := h.run(ctx, h.list, nil, true)
	if err != nil {
		// No content gives an error.
		return nil, nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		t := spec.CanonicalMediaType(line)
		if t == "" || guestproto.CheckKitClipboardType(t) != nil || slices.Contains(out, t) {
			continue
		}
		// The X11 targets that are not types of content.
		if t == "targets" || t == "timestamp" || t == "multiple" || t == "save_targets" || t == "delete" {
			continue
		}
		out = append(out, t)
		if len(out) == guestproto.MaxKitClipboardTypes {
			break
		}
	}
	return out, nil
}

func (h *hostClipboard) Clear(ctx context.Context) error {
	if h.clear == nil {
		return h.Write(ctx, mediaText, []byte{})
	}
	_, _, err := h.run(ctx, h.clear, nil, false)
	return err
}

// kitClipboard is the clipboard@1 state of a sandbox that starts or runs.
type kitClipboard struct {
	sandbox string
	filter  spec.Clipboard
	store   clipboardStore
	// host tells that store is the clipboard of the host.
	host bool
	sem  chan struct{}
	log  interface {
		Debug(msg string, args ...any)
	}

	mu    sync.Mutex
	ended bool
}

func (k *kitClipboard) end() {
	k.mu.Lock()
	k.ended = true
	k.mu.Unlock()
}

func (k *kitClipboard) active() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return !k.ended
}

// kitClipboards holds the clipboard state of each sandbox that starts or
// runs, by sandbox ID.
var kitClipboards = struct {
	mu sync.Mutex
	m  map[string]*kitClipboard
}{m: map[string]*kitClipboard{}}

// setKitClipboard records the state of a new run, and ends the state
// before.
func setKitClipboard(id string, k *kitClipboard) {
	kitClipboards.mu.Lock()
	old := kitClipboards.m[id]
	kitClipboards.m[id] = k
	kitClipboards.mu.Unlock()
	if old != nil && old != k {
		old.end()
	}
}

// kitClipboardFor returns the clipboard state of the sandbox, or nil.
func kitClipboardFor(id string) *kitClipboard {
	kitClipboards.mu.Lock()
	defer kitClipboards.mu.Unlock()
	return kitClipboards.m[id]
}

// endKitClipboard ends and forgets the state of the sandbox.
func endKitClipboard(id string) {
	kitClipboards.mu.Lock()
	k := kitClipboards.m[id]
	delete(kitClipboards.m, id)
	kitClipboards.mu.Unlock()
	if k != nil {
		k.end()
	}
}

// kitClipboardIsolated tells if the kit options give the sandbox its own
// clipboard. Nil means yes.
func kitClipboardIsolated(opts *KitOptions) bool {
	return opts == nil || opts.ClipboardIsolated == nil || *opts.ClipboardIsolated
}

// kitClipboardClaim removes the claim of clipboard@1 from sel when the
// sandbox would use the clipboard of the host and no program of the host
// works. It adds the reason to withheld, by short type.
func (m *manager) kitClipboardClaim(opts *KitOptions, sel *kits.Selector, withheld map[string]string) {
	if !sel.Claimed[spec.CapabilityClipboard] || kitClipboardIsolated(opts) {
		return
	}
	if kitHostClipboard() == nil {
		delete(sel.Claimed, spec.CapabilityClipboard)
		withheld[kits.ShortType(spec.CapabilityClipboard)] = kitClipboardNoHost
	}
}

// newKitClipboard returns the clipboard state of the kit run kr.
func (m *manager) newKitClipboard(kr *kitRun) (*kitClipboard, error) {
	k := &kitClipboard{sandbox: kr.sb.Name, filter: *kr.tr.Clipboard, sem: make(chan struct{}, kitClipboardConns), log: m.log}
	opts := kr.opts
	if kitClipboardIsolated(&opts) {
		k.store = &dirClipboard{dir: filepath.Join(m.paths.SandboxDataDir(kr.sb.ID), kitClipboardDir)}
		return k, nil
	}
	store := kitHostClipboard()
	if store == nil {
		return nil, &Error{Code: CodeConflict, Reason: ReasonKitCapabilityUnsupported,
			Message: fmt.Sprintf("sandbox %s cannot have clipboard@1: %s", kr.sb.Name, kitClipboardNoHost),
			Hint:    "Make the sandbox again with an isolated clipboard: sandpit recreate " + kr.sb.Name + " --kit-clipboard-isolated"}
	}
	k.store, k.host = store, true
	return k, nil
}

// kitClipboardHandler is the handler of clipboard@1.
type kitClipboardHandler struct{}

func (kitClipboardHandler) Types() []string { return []string{spec.CapabilityClipboard} }

// Prepare and Recreate change nothing: kitClipboardClaim judged the host
// when the kits composed.
func (kitClipboardHandler) Prepare(context.Context, *kitCreate) error { return nil }

func (kitClipboardHandler) Recreate(context.Context, *kitCreate, *kits.KitState) error { return nil }

// Phase records the clipboard state of the sandbox at the first policy
// step of a start, and turns the helpers on in the guest config before
// buildSpec copies it.
func (kitClipboardHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	if kr.tr.Clipboard == nil || phase != kitStartPhase(kr) {
		return nil
	}
	k, err := kr.m.newKitClipboard(kr)
	if err != nil {
		return err
	}
	setKitClipboard(kr.sb.ID, k)
	kr.tr.Config.Clipboard = true
	return nil
}

// GuestReady refuses a guest agent that cannot make the helpers, and makes
// the guest listen on the port of the clipboard.
func (kitClipboardHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	if kr.tr.Clipboard == nil {
		return nil
	}
	if err := kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureKitClipboard, kits.ShortType(spec.CapabilityClipboard)); err != nil {
		return err
	}
	return kr.m.openKitLocal(ctx, kr, rt, kitClipboardService(kr.sb.ID))
}

func (kitClipboardHandler) Started(context.Context, *entry) error { return nil }

func (kitClipboardHandler) Stopped(e *entry) {
	endKitClipboard(kitEntryID(e))
	closeKitLocal(e, guestproto.KitClipboardPort, nil)
}

func (kitClipboardHandler) Removed(e *entry) {
	endKitClipboard(kitEntryID(e))
	closeKitLocal(e, guestproto.KitClipboardPort, nil)
}

// Recovered serves the clipboard of a running sandbox again when a new
// daemon loads it. The guest kept its helpers.
func (kitClipboardHandler) Recovered(_ context.Context, e *entry) error {
	kr := e.kitRun
	if kr == nil || kr.tr.Clipboard == nil {
		return nil
	}
	k, err := kr.m.newKitClipboard(kr)
	if err != nil {
		return err
	}
	setKitClipboard(kr.sb.ID, k)
	m := kr.m
	id := kr.sb.ID
	m.goBackground(func() { m.recoverKitLocal(e, kr, func() kitLocalService { return kitClipboardService(id) }) })
	return nil
}

// kitClipboardService is the clipboard service of the sandbox with the
// ID id. Each connection uses the state of the sandbox at that time. The
// service reads at most kitClipboardConns requests at the same time, so
// that the guest cannot make the daemon keep the content of many
// requests in memory. A connection waits for its turn at most
// kitClipboardWait.
func kitClipboardService(id string) kitLocalService {
	conns := make(chan struct{}, kitClipboardConns)
	return kitLocalService{
		name: spec.CapabilityClipboard,
		port: guestproto.KitClipboardPort,
		serve: func(ctx context.Context, c net.Conn) {
			wait := time.NewTimer(kitClipboardWait)
			defer wait.Stop()
			select {
			case conns <- struct{}{}:
				defer func() { <-conns }()
			case <-wait.C:
				_ = c.SetDeadline(time.Now().Add(time.Second))
				_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardError(msgClipBusy), nil)
				_ = c.Close()
				return
			case <-ctx.Done():
				_ = c.Close()
				return
			}
			k := kitClipboardFor(id)
			if k == nil {
				k = &kitClipboard{ended: true}
			}
			k.serve(ctx, c)
		},
	}
}

// serve answers one request of a helper on c, and closes c. The request
// comes from the guest and is untrusted.
func (k *kitClipboard) serve(ctx context.Context, c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(kitClipboardWait))
	ctx, cancel := context.WithTimeout(ctx, kitClipboardWait)
	defer cancel()
	req, data, err := guestproto.ReadKitClipboardRequest(bufio.NewReader(c))
	if err != nil {
		_ = guestproto.WriteKitClipboardAnswer(c, guestproto.KitClipboardError(msgClipBad), nil)
		return
	}
	ans, out := k.handle(ctx, req, data)
	_ = guestproto.WriteKitClipboardAnswer(c, ans, out)
}

// handle runs one checked request, and returns the answer and its data.
func (k *kitClipboard) handle(ctx context.Context, req guestproto.KitClipboardRequest, data []byte) (guestproto.KitClipboardAnswer, []byte) {
	if !k.active() {
		return guestproto.KitClipboardError(msgClipEnded), nil
	}
	select {
	case k.sem <- struct{}{}:
		defer func() { <-k.sem }()
	default:
		return guestproto.KitClipboardError(msgClipBusy), nil
	}
	typ := mediaText
	if req.Type != "" {
		typ = spec.CanonicalMediaType(req.Type)
	}
	if guestproto.CheckKitClipboardType(typ) != nil {
		return guestproto.KitClipboardError(msgClipBad), nil
	}
	if k.log != nil {
		k.log.Debug("clipboard@1: request", "sandbox", k.sandbox, "op", req.Op, "type", typ, "bytes", len(data))
	}
	read, write := k.filter.Filter(spec.ClipboardRead), k.filter.Filter(spec.ClipboardWrite)
	switch req.Op {
	case guestproto.KitClipboardRead:
		if !read.Admits(typ) {
			return guestproto.KitClipboardError(msgClipNoRead + typ), nil
		}
		out, ok, err := k.store.Read(ctx, typ)
		if err != nil {
			return guestproto.KitClipboardError(msgClipFailed), nil
		}
		if !ok {
			return guestproto.KitClipboardError(msgClipAbsent + typ + "."), nil
		}
		return guestproto.KitClipboardAnswer{OK: true, Type: typ, Size: int64(len(out))}, out
	case guestproto.KitClipboardWrite:
		if !write.Admits(typ) {
			return guestproto.KitClipboardError(msgClipNoWrite + typ), nil
		}
		if err := k.store.Write(ctx, typ, data); err != nil {
			switch {
			case errors.Is(err, errClipType) && k.host:
				return guestproto.KitClipboardError(msgClipHostType), nil
			case errors.Is(err, errClipType):
				return guestproto.KitClipboardError(msgClipType), nil
			case k.host:
				return guestproto.KitClipboardError(msgClipFailed), nil
			}
			return guestproto.KitClipboardError(msgClipStore), nil
		}
		return guestproto.KitClipboardAnswer{OK: true}, nil
	case guestproto.KitClipboardTypes:
		if !read.Enabled() {
			return guestproto.KitClipboardAnswer{OK: true}, nil
		}
		types, err := k.store.Types(ctx)
		if err != nil {
			return guestproto.KitClipboardError(msgClipFailed), nil
		}
		var out []string
		for _, t := range types {
			if read.Admits(t) && len(out) < guestproto.MaxKitClipboardTypes {
				out = append(out, t)
			}
		}
		return guestproto.KitClipboardAnswer{OK: true, Types: out}, nil
	case guestproto.KitClipboardClear:
		if !write.Enabled() {
			return guestproto.KitClipboardError(msgClipNoClear), nil
		}
		if err := k.store.Clear(ctx); err != nil {
			return guestproto.KitClipboardError(msgClipStore), nil
		}
		return guestproto.KitClipboardAnswer{OK: true}, nil
	}
	return guestproto.KitClipboardError(msgClipBad), nil
}
