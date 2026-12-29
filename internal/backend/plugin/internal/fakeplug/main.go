//go:build unix

// Command fakeplug is a driver plug-in for the tests of package plugin.
// It records its calls in a state folder, and starts a fake helper process
// for each sandbox that runs. Flags select a fault for a test.
//
// Usage:
//
//	fakeplug -state DIR [-mode MODE] [flags]
//	fakeplug helper -run DIR -id ID -backend NAME [-hello big]
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// daemonStderr is the pipe to the daemon. go-plugin changes os.Stderr.
var daemonStderr = os.Stderr

func main() {
	if len(os.Args) > 1 && os.Args[1] == "helper" {
		helperMain(os.Args[2:])
		return
	}
	pluginMain(os.Args[1:])
}

// options are the flags of the plug-in.
type options struct {
	state     string
	mode      string
	optional  bool
	caps      string
	helperBE  string
	hello     string
	endpoints string
	diskFile  string
	dirtyText bool
}

func pluginMain(args []string) {
	var o options
	fs := flag.NewFlagSet("fakeplug", flag.ExitOnError)
	fs.StringVar(&o.state, "state", "", "the folder of the records")
	fs.StringVar(&o.mode, "mode", "normal", "normal, tcp, unix-outside, oversize, exit or slow")
	fs.BoolVar(&o.optional, "optional", true, "implement the optional interfaces")
	fs.StringVar(&o.caps, "caps", "", "more capabilities, separated by commas")
	fs.StringVar(&o.helperBE, "helper-backend", "", "the backend of the helper hello (default: the host name)")
	fs.StringVar(&o.hello, "hello", "normal", "normal or big: the hello of the helper")
	fs.StringVar(&o.endpoints, "endpoints", "normal", "normal, outside, symlink, dirlink or file")
	fs.StringVar(&o.diskFile, "diskfile", "normal", "normal or outside")
	fs.BoolVar(&o.dirtyText, "dirty", false, "give text with control characters")
	// The tests check that the daemon logs never show this value.
	fs.String("token", "", "a value that the plug-in ignores")
	_ = fs.Parse(args)
	if o.state == "" {
		fmt.Fprintln(os.Stderr, "fakeplug: -state is required")
		os.Exit(2)
	}
	writeFile(filepath.Join(o.state, "plugin.pid"), strconv.Itoa(os.Getpid()))
	env, _ := json.Marshal(os.Environ())
	writeFile(filepath.Join(o.state, "env.json"), string(env))
	argv, _ := json.Marshal(args)
	writeFile(filepath.Join(o.state, "args.json"), string(argv))

	switch o.mode {
	case "exit":
		fmt.Fprintln(os.Stderr, "fakeplug: the exit mode stops the plug-in \x1b[31mnow")
		os.Exit(1)
	case "slow":
		time.Sleep(time.Hour)
		os.Exit(1)
	case "tcp":
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(1)
		}
		serveRecord(ln, o.state)
		fmt.Printf("%d|%d|tcp|%s|grpc\n", goplugin.CoreProtocolVersion, driverplugin.ProtocolVersion, ln.Addr())
		time.Sleep(time.Hour)
		os.Exit(1)
	case "unix-outside":
		p := filepath.Join(o.state, "outside.sock")
		_ = os.Remove(p)
		ln, err := net.Listen("unix", p)
		if err != nil {
			os.Exit(1)
		}
		serveRecord(ln, o.state)
		fmt.Printf("%d|%d|unix|%s|grpc\n", goplugin.CoreProtocolVersion, driverplugin.ProtocolVersion, p)
		time.Sleep(time.Hour)
		os.Exit(1)
	}

	f := &fake{o: o}
	var d driverplugin.Driver = f
	if o.optional {
		d = full{f}
	}
	cfg := driverplugin.NewServeConfig(d)
	if o.mode == "oversize" {
		// No size limits, and replies that are too large for the daemon.
		cfg.GRPCServer = func(opts []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(opts,
				grpc.UnaryInterceptor(oversizeUnary),
				grpc.StreamInterceptor(oversizeStream))...)
		}
	}
	goplugin.Serve(cfg)
}

// serveRecord accepts connections on ln and records each one in the file
// connected of the state folder.
func serveRecord(ln net.Listener, state string) {
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			writeFile(filepath.Join(state, "connected"), "yes")
			c.Close()
		}
	}()
}

// oversizeUnary makes the reply of Check too large.
func oversizeUnary(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
	resp, err := h(ctx, req)
	if err != nil || !strings.HasSuffix(info.FullMethod, "/Check") {
		return resp, err
	}
	m := resp.(proto.Message).ProtoReflect()
	m.Set(m.Descriptor().Fields().ByName("reason"), protoreflect.ValueOfString(strings.Repeat("r", 2<<20)))
	return resp, nil
}

// oversizeStream makes the parts of ReviewList (2 MiB) and ReviewGet
// (512 KiB) too large.
func oversizeStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
	n := 0
	switch {
	case strings.HasSuffix(info.FullMethod, "/ReviewList"):
		n = 2 << 20
	case strings.HasSuffix(info.FullMethod, "/ReviewGet"):
		n = 512 << 10
	}
	return h(srv, &bigStream{ServerStream: ss, n: n})
}

type bigStream struct {
	grpc.ServerStream
	n int
}

func (s *bigStream) SendMsg(m any) error {
	if s.n > 0 {
		r := m.(proto.Message).ProtoReflect()
		if fd := r.Descriptor().Fields().ByName("data"); fd != nil {
			r.Set(fd, protoreflect.ValueOfBytes(make([]byte, s.n)))
		}
	}
	return s.ServerStream.SendMsg(m)
}

// fake is the driver of the plug-in. full adds the optional interfaces.
type fake struct {
	o options

	mu   sync.Mutex
	host driverplugin.Host
}

type full struct{ *fake }

var (
	_ driverplugin.ChangeExporter = full{}
	_ driverplugin.ReviewReader   = full{}
	_ driverplugin.DiskBuilder    = full{}
	_ driverplugin.TreeRemover    = full{}
	_ driverplugin.DiskMover      = full{}
)

func writeFile(p, s string) {
	_ = os.WriteFile(p, []byte(s), 0o600)
}

// record appends a call to calls.log. When the file crash-next exists, it
// removes the file and ends the process, as a crash in the call.
func (f *fake) record(method, arg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cf, err := os.OpenFile(filepath.Join(f.o.state, "calls.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err == nil {
		fmt.Fprintf(cf, "%s %s\n", method, arg)
		cf.Close()
	}
	crash := filepath.Join(f.o.state, "crash-next")
	if _, err := os.Stat(crash); err == nil {
		_ = os.Remove(crash)
		os.Exit(3)
	}
}

func (f *fake) recordJSON(name string, v any) {
	b, _ := json.Marshal(v)
	writeFile(filepath.Join(f.o.state, name), string(b))
}

func (f *fake) runDir(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return filepath.Join(f.host.RuntimeDir, id)
}

func (f *fake) dataDir(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return filepath.Join(f.host.SandboxesDir, id)
}

func (f *fake) text(s string) string {
	if f.o.dirtyText {
		return s + " \x1b[31mred\x1b[0m\nline\u202e"
	}
	return s
}

func (f *fake) Info(_ context.Context, h driverplugin.Host) (driverplugin.Info, error) {
	f.mu.Lock()
	f.host = h
	f.mu.Unlock()
	f.recordJSON("info.json", h)
	// The file info-hang makes this call wait until the process ends.
	hang := filepath.Join(f.o.state, "info-hang")
	if _, err := os.Stat(hang); err == nil {
		_ = os.Remove(hang)
		time.Sleep(time.Hour)
	}
	kind := driverplugin.KindContainer
	if b, err := os.ReadFile(filepath.Join(f.o.state, "kind")); err == nil {
		kind = driverplugin.Kind(strings.TrimSpace(string(b)))
	}
	info := driverplugin.Info{Kind: kind, Version: "fake-1"}
	for _, c := range strings.Split(f.o.caps, ",") {
		if c != "" {
			info.Capabilities = append(info.Capabilities, driverplugin.Capability(c))
		}
	}
	return info, nil
}

func (f *fake) Check(context.Context) driverplugin.Check {
	f.record("Check", "")
	c := driverplugin.Check{Available: true, Details: map[string]string{"fake": "1"}}
	if f.o.dirtyText {
		c.Available = false
		c.Reason = f.text("not here")
		c.Limited = []string{f.text("limits")}
		c.Details = map[string]string{"k\x1b": f.text("v")}
	}
	return c
}

func (f *fake) Prepare(_ context.Context, s *driverplugin.Spec) error {
	f.record("Prepare", s.ID)
	f.recordJSON("spec-Prepare-"+s.ID+".json", s)
	if s.Name == "fail" {
		return fmt.Errorf("%s: %w", f.text("prepare failed"), driverplugin.ErrInvalid)
	}
	return os.MkdirAll(s.DataDir, 0o700)
}

func (f *fake) Start(_ context.Context, s *driverplugin.Spec) error {
	f.record("Start", s.ID)
	f.recordJSON("spec-Start-"+s.ID+".json", s)
	run := s.RuntimeDir
	if err := os.MkdirAll(filepath.Join(run, "guest"), 0o700); err != nil {
		return err
	}
	f.mu.Lock()
	be := f.host.Name
	f.mu.Unlock()
	if f.o.helperBE != "" {
		be = f.o.helperBE
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	sock := filepath.Join(run, "helper.sock")
	_ = os.Remove(sock)
	cmd := exec.Command(exe, "helper", "-run", run, "-id", s.ID, "-backend", be, "-hello", f.o.hello)
	// The helper runs in its own session and does not get the pipes of
	// the plug-in, so it keeps running when the plug-in stops. A plug-in
	// with a mistake keeps a pipe open in the helper (file keep-stderr).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if _, err := os.Stat(filepath.Join(f.o.state, "keep-stderr")); err == nil {
		cmd.Stderr = daemonStderr
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	for range 500 {
		if _, err := os.Stat(filepath.Join(run, "helper.ready")); err == nil {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("the helper did not start")
}

// helperPID returns the PID of the running helper of id, or 0.
func (f *fake) helperPID(id string) int {
	b, err := os.ReadFile(filepath.Join(f.runDir(id), "helper.pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 || !alive(pid) {
		return 0
	}
	return pid
}

// alive tells if the process pid runs and is not a zombie.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	i := strings.LastIndexByte(string(b), ')')
	return i < 0 || i+2 >= len(b) || b[i+2] != 'Z'
}

func (f *fake) Stop(_ context.Context, id string, timeout time.Duration) error {
	f.record("Stop", id+" "+timeout.String())
	pid := f.helperPID(id)
	if pid == 0 {
		return nil
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for range 200 {
		if !alive(pid) {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	return nil
}

func (f *fake) Remove(_ context.Context, id string) error {
	f.record("Remove", id)
	return os.RemoveAll(f.dataDir(id))
}

func (f *fake) Status(_ context.Context, id string) (driverplugin.Status, error) {
	f.record("Status", id)
	pid := f.helperPID(id)
	if pid == 0 {
		return driverplugin.Status{State: driverplugin.StateStopped, Message: f.text("stopped")}, nil
	}
	yes := true
	return driverplugin.Status{
		State:         driverplugin.StateRunning,
		HelperPID:     pid,
		GuestPID:      pid,
		StartedAt:     time.Unix(1700000000, 0),
		Message:       f.text("running"),
		LimitsApplied: &yes,
	}, nil
}

func (f *fake) Endpoints(_ context.Context, id string) (driverplugin.Endpoints, error) {
	f.record("Endpoints", id)
	if f.helperPID(id) == 0 {
		return driverplugin.Endpoints{}, driverplugin.ErrNotRunning
	}
	run := f.runDir(id)
	ep := driverplugin.Endpoints{
		HelperSocket: filepath.Join(run, "helper.sock"),
		GuestSocket:  filepath.Join(run, "guest", "agent.sock"),
	}
	switch f.o.endpoints {
	case "outside":
		ep.HelperSocket = filepath.Join(f.o.state, "outside.sock")
		ep.GuestSocket = filepath.Join(f.o.state, "outside.sock")
	case "symlink":
		_ = os.Symlink(ep.HelperSocket, filepath.Join(run, "link.sock"))
		_ = os.Symlink(ep.GuestSocket, filepath.Join(run, "glink.sock"))
		ep.HelperSocket = filepath.Join(run, "link.sock")
		ep.GuestSocket = filepath.Join(run, "glink.sock")
	case "dirlink":
		_ = os.Symlink(run, filepath.Join(run, "d"))
		_ = os.Symlink(filepath.Join(run, "guest"), filepath.Join(run, "g"))
		ep.HelperSocket = filepath.Join(run, "d", "helper.sock")
		ep.GuestSocket = filepath.Join(run, "g", "agent.sock")
	case "file":
		writeFile(filepath.Join(run, "plain"), "x")
		ep.HelperSocket = filepath.Join(run, "plain")
		ep.GuestSocket = filepath.Join(run, "plain")
	}
	return ep, nil
}

func (f *fake) DiskUsage(_ context.Context, id string) (int64, error) {
	f.record("DiskUsage", id)
	return 4242, nil
}

func (f *fake) UnpackLayers(_ context.Context, layers []string, dst string) error {
	f.record("UnpackLayers", strings.Join(layers, ",")+" "+dst)
	return nil
}

func (f full) ExportChanges(_ context.Context, id string, o driverplugin.ExportOptions, w io.Writer) (driverplugin.ExportStats, error) {
	f.record("ExportChanges", id+" "+strings.Join(o.Exclude, ","))
	n, err := io.WriteString(w, "export-"+id)
	return driverplugin.ExportStats{Entries: 1, Bytes: int64(n), Skipped: []string{"/skip\x1bped"}}, err
}

func (f full) ReviewList(_ context.Context, id string, w io.Writer) error {
	f.record("ReviewList", id)
	_, err := io.WriteString(w, "list-"+id)
	return err
}

func (f full) ReviewGet(_ context.Context, id string, paths []string, w io.Writer) error {
	f.record("ReviewGet", id+" "+strings.Join(paths, ","))
	_, err := io.WriteString(w, "get-"+strings.Join(paths, ","))
	return err
}

func (f full) BuildDisk(_ context.Context, layers []driverplugin.Layer, dst string) error {
	parts := make([]string, 0, len(layers))
	for _, l := range layers {
		parts = append(parts, l.Digest)
	}
	f.record("BuildDisk", strings.Join(parts, ",")+" "+dst)
	return nil
}

func (f full) RemoveTree(_ context.Context, dir string) error {
	f.record("RemoveTree", dir)
	return os.RemoveAll(dir)
}

func (f full) DiskFile(_ context.Context, id string) (string, error) {
	f.record("DiskFile", id)
	if f.o.diskFile == "outside" {
		return filepath.Join(f.o.state, "disk.img"), nil
	}
	return filepath.Join(f.dataDir(id), "disk.img"), nil
}

// helperMain is the fake helper of a sandbox. It serves the helper
// protocol on helper.sock and a line on guest/agent.sock in its runtime
// folder, until SIGTERM.
func helperMain(args []string) {
	fs := flag.NewFlagSet("helper", flag.ExitOnError)
	run := fs.String("run", "", "the runtime folder")
	id := fs.String("id", "", "the sandbox ID")
	be := fs.String("backend", "", "the backend of the hello")
	hello := fs.String("hello", "normal", "normal or big")
	_ = fs.Parse(args)

	hs := filepath.Join(*run, "helper.sock")
	gs := filepath.Join(*run, "guest", "agent.sock")
	_ = os.Remove(hs)
	_ = os.Remove(gs)
	hl, err := net.Listen("unix", hs)
	if err != nil {
		os.Exit(1)
	}
	gl, err := net.Listen("unix", gs)
	if err != nil {
		os.Exit(1)
	}
	writeFile(filepath.Join(*run, "helper.pid"), strconv.Itoa(os.Getpid()))
	writeFile(filepath.Join(*run, "helper.ready"), "yes")

	go func() {
		for {
			c, err := gl.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				fmt.Fprintf(c, "fake-guest %s\n", *id)
				// Wait for the end of the client, as a guest agent does. On
				// macOS, a client cannot read the address of a peer that
				// closed the connection already.
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	go func() {
		for {
			c, err := hl.Accept()
			if err != nil {
				return
			}
			go serveHelper(c, *id, *be, *hello)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	hl.Close()
	gl.Close()
	_ = os.Remove(filepath.Join(*run, "helper.pid"))
	_ = os.Remove(filepath.Join(*run, "helper.ready"))
}

func serveHelper(c net.Conn, id, be, hello string) {
	defer c.Close()
	if hello == "big" {
		// A frame header of 1 MiB: more than helperproto.MaxFrame.
		var h [4]byte
		binary.BigEndian.PutUint32(h[:], 1<<20)
		_, _ = c.Write(h[:])
		_, _ = c.Write(make([]byte, 1024))
		time.Sleep(time.Second)
		return
	}
	s, err := helperproto.Server(c, helperproto.Hello{SandboxID: id, HelperPID: os.Getpid(), Backend: be})
	if err != nil {
		return
	}
	<-s.Done()
}
