package driverplugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
)

// fakeDriver is a Driver for the tests. It records the calls and returns
// the values of its fields.
type fakeDriver struct {
	mu sync.Mutex

	info    Info
	infoErr error
	host    Host

	check Check

	// err is the error of Prepare, Start, Stop, Remove, UnpackLayers and
	// of the optional methods.
	err error
	// panicIn makes the method with this name panic.
	panicIn string

	spec        *Spec
	stopID      string
	stopTimeout time.Duration
	removed     string

	status    Status
	statusErr error
	endpoints Endpoints
	endErr    error
	usage     int64

	layers []string
	dst    string
}

func (f *fakeDriver) maybePanic(method string) {
	f.mu.Lock()
	p := f.panicIn
	f.mu.Unlock()
	if p == method {
		panic("secret panic value")
	}
}

func (f *fakeDriver) Info(_ context.Context, h Host) (Info, error) {
	f.maybePanic("Info")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.host = h
	return f.info, f.infoErr
}

func (f *fakeDriver) Check(context.Context) Check {
	f.maybePanic("Check")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.check
}

func (f *fakeDriver) Prepare(_ context.Context, s *Spec) error {
	f.maybePanic("Prepare")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spec = s
	return f.err
}

func (f *fakeDriver) Start(_ context.Context, s *Spec) error {
	f.maybePanic("Start")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spec = s
	return f.err
}

func (f *fakeDriver) Stop(_ context.Context, id string, timeout time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopID, f.stopTimeout = id, timeout
	return f.err
}

func (f *fakeDriver) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = id
	return f.err
}

func (f *fakeDriver) Status(context.Context, string) (Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, f.statusErr
}

func (f *fakeDriver) Endpoints(context.Context, string) (Endpoints, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.endpoints, f.endErr
}

func (f *fakeDriver) DiskUsage(context.Context, string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.usage, nil
}

func (f *fakeDriver) UnpackLayers(_ context.Context, layers []string, dst string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.layers, f.dst = layers, dst
	return f.err
}

func (f *fakeDriver) set(fn func(f *fakeDriver)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// fullDriver is a fakeDriver with all optional interfaces.
type fullDriver struct {
	fakeDriver

	// export is the layer that ExportChanges writes, in writes of
	// exportWrite bytes, and exportStats its counts.
	export      []byte
	exportWrite int
	exportStats ExportStats
	exportOpts  ExportOptions

	review     []byte
	reviewGet  []string
	diskLayers []Layer
	diskDst    string
	treeDir    string
	diskFile   string
}

func (f *fullDriver) ExportChanges(_ context.Context, _ string, o ExportOptions, w io.Writer) (ExportStats, error) {
	f.maybePanic("ExportChanges")
	f.mu.Lock()
	f.exportOpts = o
	data, step, st, err := f.export, f.exportWrite, f.exportStats, f.err
	f.mu.Unlock()
	if step <= 0 {
		step = len(data)
	}
	for len(data) > 0 {
		n := min(step, len(data))
		if _, werr := w.Write(data[:n]); werr != nil {
			return st, werr
		}
		data = data[n:]
	}
	return st, err
}

func (f *fullDriver) ReviewList(_ context.Context, _ string, w io.Writer) error {
	f.mu.Lock()
	data, err := f.review, f.err
	f.mu.Unlock()
	if _, werr := w.Write(data); werr != nil {
		return werr
	}
	return err
}

func (f *fullDriver) ReviewGet(_ context.Context, _ string, paths []string, w io.Writer) error {
	f.mu.Lock()
	f.reviewGet = paths
	data, err := f.review, f.err
	f.mu.Unlock()
	if _, werr := w.Write(data); werr != nil {
		return werr
	}
	return err
}

func (f *fullDriver) BuildDisk(_ context.Context, layers []Layer, dst string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diskLayers, f.diskDst = layers, dst
	return f.err
}

func (f *fullDriver) RemoveTree(_ context.Context, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.treeDir = dir
	return f.err
}

func (f *fullDriver) DiskFile(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.diskFile, f.err
}

// pair is a plug-in that serves a driver in this process over go-plugin,
// and the daemon side of the connection.
type pair struct {
	client *Client
	raw    *plugin.GRPCClient
}

// startPlugin serves d with the go-plugin test mode, and connects to it
// as a daemon does: with the handshake, the plug-in set and the dial
// options of this package.
func startPlugin(t *testing.T, d Driver) *pair {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	reattach := make(chan *plugin.ReattachConfig, 1)
	closed := make(chan struct{})
	cfg := NewServeConfig(d)
	cfg.Logger = hclog.NewNullLogger()
	cfg.Test = &plugin.ServeTestConfig{Context: ctx, ReattachConfigCh: reattach, CloseCh: closed}
	go plugin.Serve(cfg)

	var rc *plugin.ReattachConfig
	select {
	case rc = <-reattach:
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("the plug-in did not start")
	}
	pc := plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig:  Handshake,
		Plugins:          HostPlugins(),
		Reattach:         rc,
		AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
		GRPCDialOptions:  DialOptions(),
		Logger:           hclog.NewNullLogger(),
	})
	t.Cleanup(func() {
		pc.Kill()
		cancel()
		select {
		case <-closed:
		case <-time.After(30 * time.Second):
			t.Error("the plug-in did not stop")
		}
	})
	rpc, err := pc.Client()
	if err != nil {
		t.Fatalf("connect to the plug-in: %v", err)
	}
	v, err := rpc.Dispense(PluginName)
	if err != nil {
		t.Fatalf("dispense: %v", err)
	}
	c, ok := v.(*Client)
	if !ok {
		t.Fatalf("dispense gave %T, not *Client", v)
	}
	raw, ok := rpc.(*plugin.GRPCClient)
	if !ok {
		t.Fatalf("the plug-in client is %T, not *plugin.GRPCClient", rpc)
	}
	return &pair{client: c, raw: raw}
}

// testSpec returns a valid spec with a review overlay and a prune list.
func testSpec() *Spec {
	return &Spec{
		ID:   "0123456789ab",
		Name: "demo.box-1",
		Image: Image{
			Ref:       "docker.io/library/debian:13",
			Digest:    "sha256:" + string(bytes.Repeat([]byte("a"), 64)),
			RootfsDir: "/var/lib/sandpit/templates/rootfs/abc",
			Env:       []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "EMPTY="},
		},
		Mounts: []Mount{
			{Source: "/home/user/work", Destination: "/workspace", ReadOnly: true, Review: true},
			{Source: "/home/user/data", Destination: "/data"},
		},
		Shadows:         []Shadow{{GuestPath: "/workspace/node_modules", HostDir: "/var/lib/sandpit/sandboxes/0123456789ab/shadow/0"}},
		Resources:       Resources{CPUs: 2, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
		GuestConfigJSON: []byte(`{"name":"demo.box-1","env":{"A":"B"}}`),
		CACertPEM:       []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"),
		DataDir:         "/var/lib/sandpit/sandboxes/0123456789ab",
		RuntimeDir:      "/run/user/1000/sandpit/sb/0123456789ab",
		Docker:          true,
		ReviewPrune: []ReviewPrune{
			{Path: "src/main.go", Type: "file", SHA256: string(bytes.Repeat([]byte("b"), 64))},
			{Path: "link", Type: "symlink", Link: "src/main.go"},
		},
	}
}

// errorsIs fails the test unless err wraps target.
func errorsIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error %v (%T) does not wrap %v", err, err, target)
	}
}
