package plugin

import (
	"context"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// statusReply is the Status reply that statusInterceptor sends.
type statusReply struct {
	state           int32
	helper, guest   int64
	started         int64
	message         string
	limits, limitOn bool
}

// statusInterceptor replaces each Status reply of the plug-in with the
// reply that next returns, so that the reply bytes come from the fuzzer
// and pass the gRPC and the client code of the daemon.
func statusInterceptor(next func() statusReply) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		resp, err := h(ctx, req)
		if err != nil || !strings.HasSuffix(info.FullMethod, "/Status") {
			return resp, err
		}
		r := next()
		m := resp.(proto.Message).ProtoReflect()
		f := m.Descriptor().Fields()
		m.Set(f.ByName("state"), protoreflect.ValueOfEnum(protoreflect.EnumNumber(r.state)))
		m.Set(f.ByName("helper_pid"), protoreflect.ValueOfInt64(r.helper))
		m.Set(f.ByName("guest_pid"), protoreflect.ValueOfInt64(r.guest))
		m.Set(f.ByName("started_at_unix_nano"), protoreflect.ValueOfInt64(r.started))
		m.Set(f.ByName("message"), protoreflect.ValueOfString(r.message))
		if r.limits {
			m.Set(f.ByName("limits_applied"), protoreflect.ValueOfBool(r.limitOn))
		} else {
			m.Clear(f.ByName("limits_applied"))
		}
		return resp, nil
	}
}

// FuzzStatusFromProto sends Status replies from the fuzzer through the
// gRPC code, the client and the driver, and checks the backend.Status
// that the daemon gets.
func FuzzStatusFromProto(f *testing.F) {
	var (
		mu  sync.Mutex
		cur statusReply
	)
	next := func() statusReply {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	m := &memDriver{status: driverplugin.Status{State: driverplugin.StateRunning}}
	d := newTestDriver(memClient(f, m, grpc.UnaryInterceptor(statusInterceptor(next))), driverplugin.Info{Kind: driverplugin.KindContainer})

	f.Add(int32(1), int64(10), int64(11), int64(1700000000000000000), "running", true, true)
	f.Add(int32(2), int64(0), int64(0), int64(0), "", false, false)
	f.Add(int32(0), int64(-1), int64(5), int64(-5), "x\x1b[31m\u202e\xff", true, false)
	f.Add(int32(99), int64(1)<<40, int64(1)<<62, int64(1)<<62, strings.Repeat("m", driverplugin.MaxText+10), false, true)
	f.Fuzz(func(t *testing.T, state int32, helper, guest, started int64, message string, limits, limitOn bool) {
		mu.Lock()
		cur = statusReply{state: state, helper: helper, guest: guest, started: started, message: message, limits: limits, limitOn: limitOn}
		mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, err := d.Status(ctx, "0123456789ab")
		if err != nil {
			if msg := err.Error(); !utf8.ValidString(msg) || strings.IndexFunc(msg, unsafeRune) >= 0 || len(msg) > maxErrText {
				t.Fatalf("the error is not clean text: %q", msg)
			}
			return
		}
		if st.State != backend.StateRunning && st.State != backend.StateStopped {
			t.Fatalf("State = %q", st.State)
		}
		if st.HelperPID < 0 || st.GuestPID < 0 {
			t.Fatalf("negative PID: %+v", st)
		}
		if int64(st.HelperPID) != helper || int64(st.GuestPID) != guest {
			t.Fatalf("PIDs %d, %d; the plug-in sent %d, %d", st.HelperPID, st.GuestPID, helper, guest)
		}
		if !utf8.ValidString(st.Message) || strings.IndexFunc(st.Message, unsafeRune) >= 0 || len(st.Message) > driverplugin.MaxText {
			t.Fatalf("Message is not clean text: %q", st.Message)
		}
		if !st.StartedAt.IsZero() && st.StartedAt.Unix() <= 0 {
			t.Fatalf("StartedAt = %v", st.StartedAt)
		}
		if (st.LimitsApplied != nil) != limits || (limits && *st.LimitsApplied != limitOn) {
			t.Fatalf("LimitsApplied = %v; the plug-in sent %v, %v", st.LimitsApplied, limits, limitOn)
		}
	})
}

// FuzzEndpointCheck checks checkEndpoint, for the endpoints of a sandbox,
// and checkAddr, for the address of the go-plugin handshake.
func FuzzEndpointCheck(f *testing.F) {
	f.Add("/run/sb/0123456789ab/helper.sock", "/run/sb/0123456789ab", "unix", "/data/plugins/fake.1/plugin2")
	f.Add("/run/sb/0123456789ab/../x", "/run/sb/0123456789ab", "tcp", "127.0.0.1:1234")
	f.Add("/run/sb/0123456789abc", "/run/sb/0123456789ab", "tcp", "[::1]:80")
	f.Add("/a/b\n", "/a", "unix", "/data/plugins/fake.1/../plugin")
	f.Add("/", "/", "tcp", "[fe80::1%lo]:1")
	f.Fuzz(func(t *testing.T, p, dir, network, address string) {
		if err := checkEndpoint(p, dir); err == nil {
			if !filepath.IsAbs(p) || filepath.Clean(p) != p || filepath.Clean(dir) != dir {
				t.Fatalf("checkEndpoint accepted %q in %q: not an absolute, clean path", p, dir)
			}
			if !utf8.ValidString(p) || strings.IndexFunc(p, unsafeRune) >= 0 || len(p) > driverplugin.MaxPath {
				t.Fatalf("checkEndpoint accepted %q: not clean text", p)
			}
			prefix := dir + string(filepath.Separator)
			if dir == string(filepath.Separator) {
				prefix = dir
			}
			if p == dir || !strings.HasPrefix(p, prefix) {
				t.Fatalf("checkEndpoint accepted %q, which is not below %q", p, dir)
			}
			parts, err := relParts(dir, p)
			if err != nil || len(parts) == 0 {
				t.Fatalf("relParts(%q, %q) = %v, %v", dir, p, parts, err)
			}
			for _, s := range parts {
				if s == "" || s == "." || s == ".." || strings.ContainsRune(s, filepath.Separator) {
					t.Fatalf("relParts(%q, %q) gave the part %q", dir, p, s)
				}
			}
		}

		for _, tcp := range []bool{false, true} {
			err := checkAddr(network, address, dir, tcp)
			if err != nil {
				if !utf8.ValidString(err.Error()) || strings.Contains(err.Error(), address) && len(address) > 8 {
					t.Fatalf("the error holds the address: %q", err)
				}
				continue
			}
			switch network {
			case "unix":
				if !filepath.IsAbs(address) || filepath.Clean(address) != address || filepath.Dir(address) != filepath.Clean(dir) {
					t.Fatalf("checkAddr accepted the socket %q for the folder %q", address, dir)
				}
				if strings.IndexFunc(address, unsafeRune) >= 0 {
					t.Fatalf("checkAddr accepted the socket %q with a control character", address)
				}
			case "tcp":
				if !tcp {
					t.Fatalf("checkAddr accepted the TCP address %q with no TCP", address)
				}
				ap, perr := netip.ParseAddrPort(address)
				if perr != nil || !ap.Addr().Unmap().IsLoopback() || ap.Port() == 0 || ap.Addr().Zone() != "" {
					t.Fatalf("checkAddr accepted the TCP address %q", address)
				}
			default:
				t.Fatalf("checkAddr accepted the network %q", network)
			}
		}
	})
}
