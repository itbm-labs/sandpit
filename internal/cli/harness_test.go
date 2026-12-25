package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/ownership"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// fakeTerm is a terminal for tests.
type fakeTerm struct {
	mu     sync.Mutex
	isTerm bool
	// outFile tells that the output is not a terminal.
	outFile  bool
	password string
	raw      int
	restored int
	cols     int
	rows     int
}

func (f *fakeTerm) StdinIsTerminal() bool  { return f.isTerm }
func (f *fakeTerm) StdoutIsTerminal() bool { return f.isTerm && !f.outFile }

func (f *fakeTerm) MakeRaw() (func() error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.raw++
	return func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.restored++
		return nil
	}, nil
}

func (f *fakeTerm) Size() (int, int, error) {
	if f.cols == 0 {
		return 0, 0, errNoTerminal
	}
	return f.cols, f.rows, nil
}

func (f *fakeTerm) ReadPassword() ([]byte, error) { return []byte(f.password), nil }

// lockedBuffer is a bytes.Buffer that is safe for concurrent use.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

type harness struct {
	t      *testing.T
	srv    *clienttest.Server
	stdin  io.Reader
	stdout *lockedBuffer
	stderr *lockedBuffer
	env    map[string]string
	term   *fakeTerm
	wd     string
	paths  paths.Paths
	probes *probes
	// diskFree is Deps.DiskFree.
	diskFree func(string) (int64, error)
	// homeFolders are the home folders for the check of sensitive
	// folders. Nil: no check in the CLI.
	homeFolders func(string) []string

	// renewEvery is app.renewEvery, when it is not 0.
	renewEvery time.Duration

	// ignored are the signals that the process ignores.
	ignored []os.Signal

	// transport is the transport of the downloads, or nil.
	transport http.RoundTripper

	mu    sync.Mutex
	notif map[chan<- os.Signal][]os.Signal
	// giveBack is Deps.GiveBack.
	giveBack func(ctx context.Context, paths []string, o ownership.Options) (ownership.Report, error)
}

// setVersion changes the version of the program for one test.
func setVersion(t *testing.T, v string) {
	t.Helper()
	old := version.Version
	version.Version = v
	t.Cleanup(func() { version.Version = old })
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	srv := clienttest.New(t)
	base := t.TempDir()
	h := &harness{
		t:      t,
		srv:    srv,
		stdin:  strings.NewReader(""),
		stdout: &lockedBuffer{},
		stderr: &lockedBuffer{},
		env:    map[string]string{"SANDPIT_HOST": srv.Host(), "HOME": base, envAutostart: "off"},
		term:   &fakeTerm{},
		wd:     base,
		paths: paths.Paths{
			ConfigDir:  filepath.Join(base, "config"),
			DataDir:    filepath.Join(base, "data"),
			StateDir:   filepath.Join(base, "state"),
			RuntimeDir: filepath.Join(base, "run"),
		},
		notif: map[chan<- os.Signal][]os.Signal{},
	}
	return h
}

func (h *harness) deps() Deps {
	return Deps{
		Stdin:  h.stdin,
		Stdout: h.stdout,
		Stderr: h.stderr,
		Getenv: func(k string) string { return h.env[k] },
		Getwd:  func() (string, error) { return h.wd, nil },
		NewClient: func(host string) (*client.Client, error) {
			if host == "" { // The local daemon.
				host = "unix://" + h.paths.Socket()
			}
			return client.New(host, client.WithPollInterval(2*time.Millisecond, 10*time.Millisecond))
		},
		Terminal: h.term,
		Notify: func(c chan<- os.Signal, sig ...os.Signal) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.notif[c] = append(h.notif[c], sig...)
		},
		StopNotify: func(c chan<- os.Signal) {
			h.mu.Lock()
			defer h.mu.Unlock()
			delete(h.notif, c)
		},
		Ignored:  func(sig os.Signal) bool { return slices.Contains(h.ignored, sig) },
		Paths:    func() (paths.Paths, error) { return h.paths, nil },
		GiveBack: h.giveBack,
		DiskFree: h.diskFree,
		// The tests never run the gh program of the computer.
		HTTPTransport: h.transport,
	}
}

// run runs the CLI and returns the exit code.
func (h *harness) run(args ...string) int {
	h.t.Helper()
	h.stdout.mu.Lock()
	h.stdout.buf.Reset()
	h.stdout.mu.Unlock()
	h.stderr.mu.Lock()
	h.stderr.buf.Reset()
	h.stderr.mu.Unlock()
	a := newApp(h.deps())
	a.args = args
	if h.probes != nil {
		a.probes = h.probes
	}
	if h.renewEvery != 0 {
		a.renewEvery = h.renewEvery
	}
	// The home folder of most tests is also the current folder.
	a.probes.homeFolders = h.homeFolders
	return a.run(args)
}

// signal sends a signal to each channel that subscribed to it. It returns
// false when no channel did.
func (h *harness) signal(sig os.Signal) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	sent := false
	for c, sigs := range h.notif {
		for _, s := range sigs {
			if s == sig {
				select {
				case c <- sig:
				default:
				}
				sent = true
			}
		}
	}
	return sent
}

// shellQuoted returns s in the quotes of the shell of this system, as a message
// has it in a command.
func shellQuoted(s string) string {
	if runtime.GOOS == "windows" {
		return `"` + s + `"`
	}
	return "'" + s + "'"
}

func (h *harness) out() string  { return h.stdout.String() }
func (h *harness) errs() string { return h.stderr.String() }

// mustRun runs the CLI and fails the test for an exit code that is not
// want.
func (h *harness) mustRun(want int, args ...string) {
	h.t.Helper()
	if got := h.run(args...); got != want {
		h.t.Fatalf("sandpit %s: exit %d, want %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), got, want, h.out(), h.errs())
	}
}

// body decodes the JSON body of the last request to method and path.
func (h *harness) body(method, path string, v any) {
	h.t.Helper()
	reqs := h.srv.RequestsTo(method, path)
	if len(reqs) == 0 {
		h.t.Fatalf("no request %s %s", method, path)
	}
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, v); err != nil {
		h.t.Fatalf("decode body of %s %s: %v (%s)", method, path, err, reqs[len(reqs)-1].Body)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// workspace makes a folder for a sandbox and returns its real path.
func (h *harness) workspace(name string) string {
	h.t.Helper()
	d := filepath.Join(h.wd, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		h.t.Fatal(err)
	}
	r, err := filepath.EvalSymlinks(d)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

// jsonSandboxes returns the sandboxes of the last output, a JSON list.
func (h *harness) jsonSandboxes() []api.Sandbox {
	h.t.Helper()
	var list []api.Sandbox
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil {
		h.t.Fatalf("no JSON list of sandboxes: %v: %q", err, h.out())
	}
	return list
}
