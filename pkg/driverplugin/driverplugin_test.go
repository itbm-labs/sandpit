package driverplugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

const testID = "0123456789ab"

func TestPluginCalls(t *testing.T) {
	d := &fullDriver{}
	d.info = Info{Kind: KindMicroVM, Capabilities: []Capability{CapDeviceDiskLimit, CapBaseDisk, CapDeviceDiskLimit}, Version: "1.2.3\x1b[31m\nred"}
	p := startPlugin(t, d)
	c := p.client
	ctx := context.Background()

	host := Host{Name: "fakevm", Version: "0.9.0", Protocol: ProtocolVersion, SandboxesDir: "/var/lib/sandpit/sandboxes", RuntimeDir: "/run/sandpit/sb", StateDir: "/var/lib/sandpit/plugins/fakevm"}
	info, err := c.Info(ctx, host)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	wantCaps := []Capability{CapBaseDisk, CapChangeExport, CapDeviceDiskLimit, CapDiskBuild, CapDiskFile, CapReviewRead, CapTreeRemove}
	if info.Protocol != ProtocolVersion || info.Kind != KindMicroVM || !slices.Equal(info.Capabilities, wantCaps) {
		t.Fatalf("Info = %+v, want kind %s and capabilities %v", info, KindMicroVM, wantCaps)
	}
	if info.Version != "1.2.3 [31m red" {
		t.Errorf("Info.Version = %q, want the cleaned text", info.Version)
	}
	if d.host != host {
		t.Errorf("the plug-in got the host %+v, want %+v", d.host, host)
	}

	d.set(func(f *fakeDriver) {
		f.check = Check{Available: false, Reason: "no /dev/kvm\x00", Limited: []string{"disk_limit"}, Details: map[string]string{"kvm": "missing\r\n"}}
	})
	chk := c.Check(ctx)
	if chk.Available || chk.Reason != "no /dev/kvm" || !slices.Equal(chk.Limited, []string{"disk_limit"}) || chk.Details["kvm"] != "missing" {
		t.Errorf("Check = %+v", chk)
	}

	spec := testSpec()
	if err := c.Prepare(ctx, spec); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if !reflect.DeepEqual(d.spec, spec) {
		t.Errorf("Prepare: the plug-in got\n%+v\nwant\n%+v", d.spec, spec)
	}
	d.set(func(f *fakeDriver) { f.spec = nil })
	if err := c.Start(ctx, spec); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !reflect.DeepEqual(d.spec, spec) {
		t.Errorf("Start: the plug-in got\n%+v\nwant\n%+v", d.spec, spec)
	}

	if err := c.Stop(ctx, testID, 1500*time.Millisecond); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if d.stopID != testID || d.stopTimeout != 1500*time.Millisecond {
		t.Errorf("Stop: the plug-in got %q %v", d.stopID, d.stopTimeout)
	}
	if err := c.Remove(ctx, testID); err != nil || d.removed != testID {
		t.Errorf("Remove: %v, the plug-in got %q", err, d.removed)
	}

	yes := true
	started := time.Unix(1700000000, 123456789)
	d.set(func(f *fakeDriver) {
		f.status = Status{State: StateRunning, HelperPID: 42, GuestPID: 43, StartedAt: started, Message: "ok\u202e", LimitsApplied: &yes}
	})
	st, err := c.Status(ctx, testID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.State != StateRunning || st.HelperPID != 42 || st.GuestPID != 43 || !st.StartedAt.Equal(started) || st.Message != "ok" || st.LimitsApplied == nil || !*st.LimitsApplied {
		t.Errorf("Status = %+v", st)
	}
	d.set(func(f *fakeDriver) { f.status = Status{State: StateStopped} })
	if st, err := c.Status(ctx, testID); err != nil || st.State != StateStopped || !st.StartedAt.IsZero() || st.LimitsApplied != nil {
		t.Errorf("Status of a stopped sandbox = %+v, %v", st, err)
	}

	ep := Endpoints{HelperSocket: "/run/sandpit/sb/" + testID + "/helper.sock", GuestSocket: "/run/sandpit/sb/" + testID + "/agent.sock"}
	d.set(func(f *fakeDriver) { f.endpoints = ep })
	if got, err := c.Endpoints(ctx, testID); err != nil || got != ep {
		t.Errorf("Endpoints = %+v, %v", got, err)
	}
	d.set(func(f *fakeDriver) { f.usage = 12345 })
	if n, err := c.DiskUsage(ctx, testID); err != nil || n != 12345 {
		t.Errorf("DiskUsage = %d, %v", n, err)
	}
	layers := []string{"/var/lib/sandpit/blobs/sha256/aa", "/var/lib/sandpit/blobs/sha256/bb"}
	if err := c.UnpackLayers(ctx, layers, "/var/lib/sandpit/rootfs/x"); err != nil || !slices.Equal(d.layers, layers) || d.dst != "/var/lib/sandpit/rootfs/x" {
		t.Errorf("UnpackLayers: %v, the plug-in got %v %q", err, d.layers, d.dst)
	}

	// The export is larger than a chunk and comes in odd writes.
	export := bytes.Repeat([]byte("0123456789abcdef"), 40000)
	d.set(func(*fakeDriver) {
		d.export, d.exportWrite = export, 1000
		d.exportStats = ExportStats{Entries: 7, Bytes: int64(len(export)), Skipped: []string{"/dev/null", "/bad\x1bname"}}
	})
	var buf bytes.Buffer
	o := ExportOptions{Exclude: []string{"/tmp"}, MaxBytes: 1 << 30, MaxEntries: 1000}
	es, err := c.ExportChanges(ctx, testID, o, &buf)
	if err != nil {
		t.Fatalf("ExportChanges: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), export) {
		t.Errorf("ExportChanges wrote %d bytes, want %d", buf.Len(), len(export))
	}
	if es.Entries != 7 || es.Bytes != int64(len(export)) || !slices.Equal(es.Skipped, []string{"/dev/null", "/bad name"}) {
		t.Errorf("ExportChanges stats = %+v", es)
	}
	if !reflect.DeepEqual(d.exportOpts, o) {
		t.Errorf("ExportChanges: the plug-in got %+v", d.exportOpts)
	}

	review := bytes.Repeat([]byte{1, 2, 3}, 200000)
	d.set(func(*fakeDriver) { d.review = review })
	buf.Reset()
	if err := c.ReviewList(ctx, testID, &buf); err != nil || !bytes.Equal(buf.Bytes(), review) {
		t.Errorf("ReviewList: %v, %d bytes", err, buf.Len())
	}
	buf.Reset()
	paths := []string{"src/main.go", "docs/a b.md"}
	if err := c.ReviewGet(ctx, testID, paths, &buf); err != nil || !bytes.Equal(buf.Bytes(), review) || !slices.Equal(d.reviewGet, paths) {
		t.Errorf("ReviewGet: %v, %d bytes, paths %v", err, buf.Len(), d.reviewGet)
	}

	dl := []Layer{{Path: "/blobs/aa", Digest: "sha256:aa", MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Size: 10}}
	if err := c.BuildDisk(ctx, dl, "/templates/x/base.img"); err != nil || !reflect.DeepEqual(d.diskLayers, dl) || d.diskDst != "/templates/x/base.img" {
		t.Errorf("BuildDisk: %v, the plug-in got %+v %q", err, d.diskLayers, d.diskDst)
	}
	if err := c.RemoveTree(ctx, "/var/lib/sandpit/rootfs/x"); err != nil || d.treeDir != "/var/lib/sandpit/rootfs/x" {
		t.Errorf("RemoveTree: %v, the plug-in got %q", err, d.treeDir)
	}
	d.set(func(*fakeDriver) { d.diskFile = "/var/lib/sandpit/sandboxes/" + testID + "/disk.img" })
	if f, err := c.DiskFile(ctx, testID); err != nil || f != d.diskFile {
		t.Errorf("DiskFile = %q, %v", f, err)
	}
}

func TestPluginUnsupported(t *testing.T) {
	d := &fakeDriver{info: Info{Kind: KindContainer}}
	c := startPlugin(t, d).client
	ctx := context.Background()
	info, err := c.Info(ctx, Host{Name: "basic"})
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if len(info.Capabilities) != 0 {
		t.Errorf("a driver with no optional interface has the capabilities %v", info.Capabilities)
	}
	var buf bytes.Buffer
	_, err = c.ExportChanges(ctx, testID, ExportOptions{}, &buf)
	errorsIs(t, err, ErrUnsupported)
	errorsIs(t, c.ReviewList(ctx, testID, &buf), ErrUnsupported)
	errorsIs(t, c.ReviewGet(ctx, testID, []string{"a"}, &buf), ErrUnsupported)
	errorsIs(t, c.BuildDisk(ctx, []Layer{{Path: "/a"}}, "/b"), ErrUnsupported)
	errorsIs(t, c.RemoveTree(ctx, "/a"), ErrUnsupported)
	_, err = c.DiskFile(ctx, testID)
	errorsIs(t, err, ErrUnsupported)
}

func TestPluginErrors(t *testing.T) {
	d := &fullDriver{}
	d.info = Info{Kind: KindMicroVM}
	p := startPlugin(t, d)
	c := p.client
	ctx := context.Background()

	d.set(func(f *fakeDriver) { f.endErr = fmt.Errorf("sandbox %s: %w", testID, ErrNotRunning) })
	_, err := c.Endpoints(ctx, testID)
	errorsIs(t, err, ErrNotRunning)
	errorsIs(t, err, backend.ErrNotRunning)

	// The counts come with the limit error.
	d.set(func(f *fakeDriver) {
		f.err = fmt.Errorf("the changes are too large: %w", ErrLimit)
		d.export = []byte("abc")
		d.exportStats = ExportStats{Entries: 1, Bytes: 3}
	})
	var buf bytes.Buffer
	es, err := c.ExportChanges(ctx, testID, ExportOptions{}, &buf)
	errorsIs(t, err, ErrLimit)
	errorsIs(t, err, overlay.ErrLimit)
	if es.Entries != 1 || buf.String() != "abc" {
		t.Errorf("ExportChanges with an error gave %+v and %q", es, buf.String())
	}

	// The message of a driver error is clean text of at most MaxText
	// bytes.
	d.set(func(f *fakeDriver) { f.err = errors.New("bad\x1b[2J\nthing " + strings.Repeat("x", 5000)) })
	err = c.Start(ctx, testSpec())
	var re *RemoteError
	if !errors.As(err, &re) {
		t.Fatalf("Start error %v (%T) is not a *RemoteError", err, err)
	}
	if re.Code != codes.Unknown || !strings.HasPrefix(re.Message, "bad [2J thing xxx") || len(re.Message) > MaxText || !strings.HasSuffix(re.Message, "...") {
		t.Errorf("RemoteError = %v %q (%d bytes)", re.Code, re.Message[:min(40, len(re.Message))], len(re.Message))
	}

	// A context error of the driver keeps its meaning.
	d.set(func(f *fakeDriver) { f.err = context.DeadlineExceeded })
	errorsIs(t, c.Remove(ctx, testID), context.DeadlineExceeded)

	// The plug-in refuses a request that is not valid, also when the
	// daemon side did not check it.
	d.set(func(f *fakeDriver) { f.err = nil; f.spec = nil })
	raw := driverpb.NewDriverServiceClient(p.raw.Conn)
	bad := mustSpecProto(t, testSpec())
	bad.Mounts[0].Destination = "/workspace/../etc"
	_, err = raw.Start(ctx, &driverpb.StartRequest{Spec: bad})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("Start with a bad spec gave %v, want INVALID_ARGUMENT", err)
	}
	if d.spec != nil {
		t.Error("the driver got a spec that is not valid")
	}
	_, err = raw.Stop(ctx, &driverpb.StopRequest{Id: "../../etc"})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("Stop with a bad ID gave %v, want INVALID_ARGUMENT", err)
	}
	_, err = raw.Stop(ctx, &driverpb.StopRequest{Id: testID, TimeoutMs: -1})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("Stop with a negative timeout gave %v, want INVALID_ARGUMENT", err)
	}
	errorsIs(t, fromStatus(ctx, err), ErrInvalid)

	// The client refuses a bad request before it sends it.
	errorsIs(t, c.Stop(ctx, "ABC", time.Second), ErrInvalid)
	errorsIs(t, c.Stop(ctx, testID, MaxStopTimeout+time.Second), ErrInvalid)
	_, err = c.Status(ctx, "x")
	errorsIs(t, err, ErrInvalid)
	errorsIs(t, c.UnpackLayers(ctx, nil, "/x"), ErrInvalid)
	errorsIs(t, c.RemoveTree(ctx, "relative"), ErrInvalid)
	errorsIs(t, c.RemoveTree(ctx, "/"), ErrInvalid)
	errorsIs(t, c.ReviewGet(ctx, testID, []string{""}, &buf), ErrInvalid)

	// A reply that the protocol does not allow is a bug of the driver.
	d.set(func(f *fakeDriver) { f.status = Status{State: "paused"} })
	_, err = c.Status(ctx, testID)
	if re := (*RemoteError)(nil); !errors.As(err, &re) || re.Code != codes.Internal {
		t.Errorf("Status with a bad state gave %v, want INTERNAL", err)
	}
	d.set(func(f *fakeDriver) {
		f.endErr = nil
		f.endpoints = Endpoints{HelperSocket: "helper.sock", GuestSocket: "/a"}
	})
	_, err = c.Endpoints(ctx, testID)
	if re := (*RemoteError)(nil); !errors.As(err, &re) || re.Code != codes.Internal {
		t.Errorf("Endpoints with a relative path gave %v, want INTERNAL", err)
	}
	d.set(func(*fakeDriver) { d.diskFile = "/var/lib/sandpit/disk\x1b[2J.img" })
	_, err = c.DiskFile(ctx, testID)
	if re := (*RemoteError)(nil); !errors.As(err, &re) || re.Code != codes.Internal {
		t.Errorf("DiskFile with a control character gave %v, want INTERNAL", err)
	}
	d.set(func(f *fakeDriver) { f.usage = -1 })
	_, err = c.DiskUsage(ctx, testID)
	if re := (*RemoteError)(nil); !errors.As(err, &re) || re.Code != codes.Internal {
		t.Errorf("DiskUsage below zero gave %v, want INTERNAL", err)
	}
}

func TestPluginInfoError(t *testing.T) {
	d := &fakeDriver{info: Info{Kind: KindMicroVM, Capabilities: []Capability{CapReviewRead}}}
	c := startPlugin(t, d).client
	_, err := c.Info(context.Background(), Host{Name: "x"})
	if re := (*RemoteError)(nil); !errors.As(err, &re) || re.Code != codes.Internal {
		t.Errorf("Info with a capability of a missing interface gave %v, want INTERNAL", err)
	}
	errorsIs(t, func() error { _, err := c.Info(context.Background(), Host{Name: "Bad Name"}); return err }(), ErrInvalid)
}

func TestServerPanic(t *testing.T) {
	d := &fakeDriver{panicIn: "Start"}
	s := newServer(d)
	var out bytes.Buffer
	s.panicOut = &out
	_, err := s.Start(context.Background(), &driverpb.StartRequest{Spec: mustSpecProto(t, testSpec())})
	if status.Code(err) != codes.Internal {
		t.Fatalf("a panic gave %v, want INTERNAL", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("the reply has the panic value: %v", err)
	}
	if !strings.Contains(out.String(), "panic in Start") || !strings.Contains(out.String(), "goroutine") {
		t.Errorf("the panic output has no stack: %q", out.String())
	}
	// The server still works after the panic.
	d.set(func(f *fakeDriver) { f.panicIn = "" })
	if _, err := s.Start(context.Background(), &driverpb.StartRequest{Spec: mustSpecProto(t, testSpec())}); err != nil {
		t.Errorf("Start after a panic: %v", err)
	}
}

func TestToStatus(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code codes.Code
		is   error
	}{
		{fmt.Errorf("x: %w", ErrNotRunning), codes.FailedPrecondition, ErrNotRunning},
		{fmt.Errorf("x: %w", ErrUnsupported), codes.Unimplemented, ErrUnsupported},
		{fmt.Errorf("x: %w", overlay.ErrLimit), codes.ResourceExhausted, ErrLimit},
		{invalidf("bad"), codes.InvalidArgument, ErrInvalid},
		{fmt.Errorf("x: %w", ErrInvalid), codes.InvalidArgument, ErrInvalid},
		{fmt.Errorf("x: %w", ErrUnavailable), codes.Unavailable, ErrUnavailable},
		{fmt.Errorf("x: %w", ErrLimit), codes.ResourceExhausted, overlay.ErrLimit},
		{context.Canceled, codes.Canceled, context.Canceled},
		{context.DeadlineExceeded, codes.DeadlineExceeded, context.DeadlineExceeded},
		{errors.New("other"), codes.Unknown, nil},
	} {
		st := toStatus(tc.err)
		if status.Code(st) != tc.code {
			t.Errorf("toStatus(%v) = %v, want %v", tc.err, status.Code(st), tc.code)
		}
		back := fromStatus(context.Background(), st)
		if tc.is != nil && !errors.Is(back, tc.is) {
			t.Errorf("fromStatus(toStatus(%v)) = %v, does not wrap %v", tc.err, back, tc.is)
		}
	}
	if toStatus(nil) != nil || fromStatus(context.Background(), nil) != nil {
		t.Error("a nil error does not stay nil")
	}
	unavail := fromStatus(context.Background(), status.Error(codes.Unavailable, "gone"))
	errorsIs(t, unavail, ErrUnavailable)
	// The status message is valid UTF-8 and limited.
	st := toStatus(errors.New(strings.Repeat("é", maxStatusText)))
	if s, _ := status.FromError(st); len(s.Message()) > maxStatusText || !utf8Valid(s.Message()) {
		t.Errorf("the status message has %d bytes", len(s.Message()))
	}
	// The error of a call whose context ended is the context error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fromStatus(ctx, status.Error(codes.Internal, "x")); !errors.Is(err, context.Canceled) {
		t.Errorf("fromStatus with an ended context = %v", err)
	}
}

func TestCleanText(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain", "plain"},
		{"a\x00b\tc\nd\re\x7f", "a b c d e"},
		{" x ", "x"},
		{"left\u202eright\u2066", "left right"},
		{"bad\xffutf8", "bad utf8"},
		{"  trim  ", "trim"},
	} {
		if got := cleanText(tc.in, 100); got != tc.want {
			t.Errorf("cleanText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, max := range []int{3, 4, 10, 100} {
		got := cleanText(strings.Repeat("é", 200), max)
		if len(got) > max || !strings.HasSuffix(got, "...") || !utf8Valid(got) {
			t.Errorf("cleanText with max %d = %q (%d bytes)", max, got, len(got))
		}
	}
	if got := limitUTF8("abc", 0); got != "" {
		t.Errorf("limitUTF8 with max 0 = %q", got)
	}
}

func TestInfoRules(t *testing.T) {
	basic := &fakeDriver{}
	full := &fullDriver{}
	for _, tc := range []struct {
		name string
		info Info
		d    Driver
		ok   bool
	}{
		{"kind only", Info{Kind: "remote"}, basic, true},
		{"no kind", Info{}, basic, false},
		{"bad kind", Info{Kind: "Micro VM"}, basic, false},
		{"bad capability", Info{Kind: "x", Capabilities: []Capability{"Bad"}}, basic, false},
		{"interface missing", Info{Kind: "x", Capabilities: []Capability{CapDiskFile}}, basic, false},
		{"base disk without builder", Info{Kind: "x", Capabilities: []Capability{CapBaseDisk}}, basic, false},
		{"base disk with builder", Info{Kind: "x", Capabilities: []Capability{CapBaseDisk}}, full, true},
		{"too many", Info{Kind: "x", Capabilities: manyCaps(MaxCapabilities + 1)}, basic, false},
		{"most", Info{Kind: "x", Capabilities: manyCaps(MaxCapabilities)}, basic, true},
	} {
		p, err := infoToProto(tc.info, tc.d)
		if (err == nil) != tc.ok {
			t.Errorf("%s: infoToProto error %v, want ok %v", tc.name, err, tc.ok)
			continue
		}
		if err == nil {
			if _, err := infoFromProto(p); err != nil {
				t.Errorf("%s: infoFromProto of a good reply: %v", tc.name, err)
			}
		}
	}
	for _, r := range []*driverpb.InfoResponse{
		nil,
		{Protocol: 2, Kind: "x"},
		{Protocol: ProtocolVersion, Kind: ""},
		{Protocol: ProtocolVersion, Kind: "x", Capabilities: []string{"a b"}},
		{Protocol: ProtocolVersion, Kind: "x", Capabilities: wordList(MaxCapabilities + 1)},
		{Protocol: ProtocolVersion, Kind: "x", Capabilities: []string{string(CapBaseDisk)}},
	} {
		if _, err := infoFromProto(r); !errors.Is(err, ErrInvalid) {
			t.Errorf("infoFromProto(%v) = %v, want ErrInvalid", r, err)
		}
	}
	info, err := infoFromProto(&driverpb.InfoResponse{Protocol: ProtocolVersion, Kind: "x", Capabilities: []string{"b", "a", "b"}})
	if err != nil || !slices.Equal(info.Capabilities, []Capability{"a", "b"}) || !info.Has("a") || info.Has("c") {
		t.Errorf("infoFromProto = %+v, %v", info, err)
	}
}

func manyCaps(n int) []Capability {
	var out []Capability
	for _, w := range wordList(n) {
		out = append(out, Capability(w))
	}
	return out
}

func wordList(n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("cap%d", i))
	}
	return out
}

func TestHostDirs(t *testing.T) {
	h := Host{SandboxesDir: "/data/sandboxes", RuntimeDir: "/run/sb"}
	if d, ok := h.SandboxDataDir(testID); !ok || d != "/data/sandboxes/"+testID {
		t.Errorf("SandboxDataDir = %q, %v", d, ok)
	}
	if d, ok := h.SandboxRuntimeDir(testID); !ok || d != "/run/sb/"+testID {
		t.Errorf("SandboxRuntimeDir = %q, %v", d, ok)
	}
	if _, ok := h.SandboxDataDir("../x"); ok {
		t.Error("SandboxDataDir takes a bad ID")
	}
	if _, ok := (Host{}).SandboxRuntimeDir(testID); ok {
		t.Error("SandboxRuntimeDir works with no runtime folder")
	}
	for _, h := range []Host{
		{Name: ""},
		{Name: "a", Version: "\x00"},
		{Name: "a", SandboxesDir: "relative"},
		{Name: "a", Protocol: -1},
		{Name: "a", StateDir: "/"},
	} {
		if _, err := hostToProto(h); !errors.Is(err, ErrInvalid) {
			t.Errorf("hostToProto(%+v) = %v, want ErrInvalid", h, err)
		}
	}
	if _, err := hostFromProto(&driverpb.InfoRequest{Name: "ok", Protocol: math.MaxUint32}); err != nil {
		t.Errorf("hostFromProto with a large protocol: %v", err)
	}
}

func TestStatusConversion(t *testing.T) {
	for _, s := range []Status{
		{State: "starting"},
		{State: StateRunning, HelperPID: -1},
		{State: StateRunning, GuestPID: math.MaxInt32 + 1},
	} {
		if _, err := statusToProto(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("statusToProto(%+v) = %v, want ErrInvalid", s, err)
		}
	}
	for _, r := range []*driverpb.StatusResponse{
		nil,
		{State: driverpb.State_STATE_UNSPECIFIED},
		{State: 99},
		{State: driverpb.State_STATE_RUNNING, HelperPid: -1},
		{State: driverpb.State_STATE_RUNNING, GuestPid: math.MaxInt64},
		{State: driverpb.State_STATE_RUNNING, StartedAtUnixNano: -1},
	} {
		if _, err := statusFromProto(r); !errors.Is(err, ErrInvalid) {
			t.Errorf("statusFromProto(%v) = %v, want ErrInvalid", r, err)
		}
	}
	if n := unixNano(time.Time{}); n != 0 {
		t.Errorf("unixNano of the zero time = %d", n)
	}
	if n := unixNano(time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC)); n != 0 {
		t.Errorf("unixNano before 1970 = %d", n)
	}
	if n := unixNano(time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)); n != 0 {
		t.Errorf("unixNano after 2262 = %d", n)
	}
}

func TestStatsLimits(t *testing.T) {
	long := strings.Repeat("p", MaxPath+100)
	var skipped []string
	for range MaxSkipped + 10 {
		skipped = append(skipped, long)
	}
	p := statsToProto(ExportStats{Entries: -1, Bytes: -5, Skipped: skipped})
	total := 0
	for _, s := range p.Skipped {
		if len(s) > MaxPath {
			t.Fatalf("a skipped path has %d bytes", len(s))
		}
		total += len(s)
	}
	if p.Entries != 0 || p.Bytes != 0 || len(p.Skipped) > MaxSkipped || total > maxSkippedBytes {
		t.Errorf("statsToProto: entries %d, bytes %d, %d paths of %d bytes", p.Entries, p.Bytes, len(p.Skipped), total)
	}
	if _, err := statsFromProto(&driverpb.ExportStats{Entries: -1}); !errors.Is(err, ErrInvalid) {
		t.Errorf("statsFromProto with negative counts = %v", err)
	}
	if _, err := statsFromProto(&driverpb.ExportStats{Skipped: make([]string, MaxSkipped+1)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("statsFromProto with too many paths = %v", err)
	}
}

func TestChunkWriter(t *testing.T) {
	var parts [][]byte
	w := newChunkWriter(func(b []byte) error {
		parts = append(parts, b)
		return nil
	})
	data := bytes.Repeat([]byte("x"), 2*ChunkSize+10)
	if n, err := w.Write(data[:100]); n != 100 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if n, err := w.Write(data[100:]); n != len(data)-100 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 || len(parts[0]) != ChunkSize || len(parts[1]) != ChunkSize || len(parts[2]) != 10 {
		t.Errorf("parts of %v bytes", partLens(parts))
	}
	// After a failed send, each write fails.
	boom := errors.New("send failed")
	w = newChunkWriter(func([]byte) error { return boom })
	if _, err := w.Write(make([]byte, ChunkSize)); !errors.Is(err, boom) {
		t.Errorf("Write after a failed send = %v", err)
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, boom) {
		t.Errorf("second Write = %v", err)
	}
	if err := w.Flush(); !errors.Is(err, boom) {
		t.Errorf("Flush = %v", err)
	}
}

func partLens(parts [][]byte) []int {
	var out []int
	for _, p := range parts {
		out = append(out, len(p))
	}
	return out
}

func TestServeConfig(t *testing.T) {
	cfg := NewServeConfig(&fakeDriver{})
	if cfg.HandshakeConfig != Handshake || cfg.MagicCookieKey != "SANDPIT_DRIVER_PLUGIN" || cfg.ProtocolVersion != 1 {
		t.Errorf("handshake = %+v", cfg.HandshakeConfig)
	}
	if _, ok := cfg.Plugins[PluginName]; !ok || PluginName != "driver" {
		t.Errorf("the plug-in set has no %q", PluginName)
	}
	if cfg.GRPCServer == nil {
		t.Fatal("no gRPC server function")
	}
	s := cfg.GRPCServer(nil)
	s.Stop()
	p := &Plugin{}
	if err := p.GRPCServer(nil, grpc.NewServer()); err == nil {
		t.Error("a plug-in with no driver registers")
	}
	defer func() {
		if recover() == nil {
			t.Error("Serve(nil) does not panic")
		}
	}()
	Serve(nil)
}

func mustSpecProto(t *testing.T, s *Spec) *driverpb.Spec {
	t.Helper()
	p, err := specToProto(s)
	if err != nil {
		t.Fatalf("specToProto: %v", err)
	}
	return p
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "") == s }
