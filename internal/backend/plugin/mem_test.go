package plugin

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// The folders of a driver from newTestDriver.
const (
	memRun  = "/run/sandpit/sb"
	memData = "/var/lib/sandpit/sandboxes"
)

// newTestDriver returns a running driver over the client c, with no
// process. Use it for the tests of the conversions.
func newTestDriver(c *driverplugin.Client, info driverplugin.Info) *Driver {
	d := &Driver{
		p:       config.DriverPlugin{Name: "mem"},
		t:       defaultTiming(),
		log:     slog.New(slog.DiscardHandler),
		close:   make(chan struct{}),
		changed: make(chan struct{}),
		state:   StateRunning,
		run:     memRun,
		data:    memData,
		info:    info,
		hasInfo: true,
	}
	d.proc = &process{client: c, info: info, stop: make(chan struct{})}
	d.be = variant(d, info)
	return d
}

// memClient serves the driver drv on an in-process gRPC server and returns
// a client of it.
func memClient(t testing.TB, drv driverplugin.Driver, opts ...grpc.ServerOption) *driverplugin.Client {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(append(driverplugin.ServerOptions(), opts...)...)
	if err := (&driverplugin.Plugin{Driver: drv}).GRPCServer(nil, srv); err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	dial := append([]grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}, driverplugin.DialOptions()...)
	conn, err := grpc.NewClient("passthrough:///mem", dial...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		srv.Stop()
	})
	return driverplugin.NewClient(conn)
}

// memDriver is an in-process plug-in driver. It records the specs.
type memDriver struct {
	mu     sync.Mutex
	status driverplugin.Status
	check  driverplugin.Check
	specs  []*driverplugin.Spec
}

func (m *memDriver) Info(context.Context, driverplugin.Host) (driverplugin.Info, error) {
	return driverplugin.Info{Kind: driverplugin.KindContainer}, nil
}

func (m *memDriver) Check(context.Context) driverplugin.Check {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.check
}

func (m *memDriver) Prepare(_ context.Context, s *driverplugin.Spec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.specs = append(m.specs, s)
	return nil
}

func (m *memDriver) Start(ctx context.Context, s *driverplugin.Spec) error { return m.Prepare(ctx, s) }

func (m *memDriver) Stop(context.Context, string, time.Duration) error { return nil }

func (m *memDriver) Remove(context.Context, string) error { return nil }

func (m *memDriver) Status(context.Context, string) (driverplugin.Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status, nil
}

func (m *memDriver) Endpoints(context.Context, string) (driverplugin.Endpoints, error) {
	return driverplugin.Endpoints{HelperSocket: memRun + "/0123456789ab/helper.sock", GuestSocket: memRun + "/0123456789ab/agent.sock"}, nil
}

func (m *memDriver) DiskUsage(context.Context, string) (int64, error) { return 1, nil }

func (m *memDriver) UnpackLayers(context.Context, []string, string) error { return nil }

// memFull adds the optional interfaces to memDriver.
type memFull struct{ *memDriver }

func (memFull) ExportChanges(context.Context, string, driverplugin.ExportOptions, io.Writer) (driverplugin.ExportStats, error) {
	return driverplugin.ExportStats{}, nil
}

func (memFull) ReviewList(context.Context, string, io.Writer) error { return nil }

func (memFull) ReviewGet(context.Context, string, []string, io.Writer) error { return nil }

func (memFull) BuildDisk(context.Context, []driverplugin.Layer, string) error { return nil }

func (memFull) RemoveTree(context.Context, string) error { return nil }

// DiskFile gives a file in the folder of another sandbox.
func (memFull) DiskFile(context.Context, string) (string, error) {
	return memData + "/0123456789ac/disk.img", nil
}
