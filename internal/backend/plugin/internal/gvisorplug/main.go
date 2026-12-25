//go:build linux

// Command gvisorplug is a driver plug-in that serves the built-in gVisor
// driver over the plug-in protocol (package driverplugin). The end-to-end
// tests use it to run real sandboxes through a plug-in. It is a test
// program, and it is not in a release.
//
// The helper of each sandbox sends the plug-in name of the settings as the
// backend of its hello, so that the daemon accepts it. The helper runs in
// its own session, so a sandbox keeps running when the plug-in stops.
//
// Usage:
//
//	gvisorplug [-vmm PATH] [-init PATH] [-runsc PATH] [-platform NAME] [-runsc-flag FLAG]...
//
// With no -vmm or -init, the plug-in finds sandpit-vmm and sandpit-init as
// the daemon does: next to the program, then in PATH, then in
// /usr/lib/sandpit.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/gvisor"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// maxFlags is the largest number of -runsc-flag values.
const maxFlags = 64

func main() {
	o, err := parseFlags(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "gvisorplug:", err)
		os.Exit(2)
	}
	driverplugin.Serve(newPlugin(o))
}

// options are the flags of the program.
type options struct {
	vmm      string
	init     string
	runsc    string
	platform string
	flags    []string
}

// listFlag is a flag that can be given more than once.
type listFlag struct{ items *[]string }

func (l listFlag) String() string {
	if l.items == nil {
		return ""
	}
	return strings.Join(*l.items, " ")
}

func (l listFlag) Set(s string) error {
	if len(*l.items) == maxFlags {
		return fmt.Errorf("more than %d values", maxFlags)
	}
	*l.items = append(*l.items, s)
	return nil
}

// parseFlags reads the arguments of the program. Each path must be
// absolute.
func parseFlags(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("gvisorplug", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.vmm, "vmm", "", "the sandpit-vmm program")
	fs.StringVar(&o.init, "init", "", "the static sandpit-init program for the guest")
	fs.StringVar(&o.runsc, "runsc", "", "the runsc program")
	fs.StringVar(&o.platform, "platform", "", "the gVisor platform (default systrap)")
	fs.Var(listFlag{&o.flags}, "runsc-flag", "a flag for each runsc command; give it once for each flag")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 {
		return options{}, errors.New("the program takes no arguments, only flags")
	}
	for _, p := range []struct{ name, path string }{{"-vmm", o.vmm}, {"-init", o.init}, {"-runsc", o.runsc}} {
		if p.path != "" && !filepath.IsAbs(p.path) {
			return options{}, fmt.Errorf("%s must be an absolute path", p.name)
		}
	}
	return o, nil
}

// settings returns the settings of the gVisor driver: the defaults, with
// the runsc values of the flags.
func (o options) settings() config.Settings {
	s := config.Defaults()
	if o.runsc != "" {
		s.Runsc.Path = o.runsc
	}
	if o.platform != "" {
		s.Runsc.Platform = o.platform
	}
	if len(o.flags) > 0 {
		s.Runsc.ExtraFlags = append([]string(nil), o.flags...)
	}
	return s
}

// gvplug is the driver of the plug-in. It makes the gVisor driver when the
// daemon calls Info, because the folders and the backend name come from
// the daemon.
type gvplug struct {
	o   options
	log *slog.Logger

	mu   sync.Mutex
	host driverplugin.Host
	drv  backend.Driver
}

var (
	_ driverplugin.Driver         = (*gvplug)(nil)
	_ driverplugin.ChangeExporter = (*gvplug)(nil)
	_ driverplugin.ReviewReader   = (*gvplug)(nil)
	_ driverplugin.TreeRemover    = (*gvplug)(nil)
)

func newPlugin(o options) *gvplug {
	// The standard error of the plug-in goes to its log file in the
	// plug-in folder of the daemon.
	return &gvplug{o: o, log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
}

// hostPaths returns the folders of the daemon that the gVisor driver
// needs. The driver finds the folders of a sandbox in <data>/sandboxes and
// <runtime>/sb, so the folders of the host must have these names.
func hostPaths(h driverplugin.Host) (paths.Paths, error) {
	if h.SandboxesDir == "" || h.RuntimeDir == "" {
		return paths.Paths{}, errors.New("the daemon did not give the sandboxes folder and the runtime folder")
	}
	p := paths.Paths{DataDir: filepath.Dir(h.SandboxesDir), RuntimeDir: filepath.Dir(h.RuntimeDir)}
	if p.SandboxesDir() != h.SandboxesDir || filepath.Dir(p.SandboxRuntimeDir("x")) != h.RuntimeDir {
		return paths.Paths{}, errors.New("the sandboxes folder must be <data>/sandboxes and the runtime folder must be <runtime>/sb")
	}
	return p, nil
}

func (g *gvplug) Info(_ context.Context, h driverplugin.Host) (driverplugin.Info, error) {
	p, err := hostPaths(h)
	if err != nil {
		return driverplugin.Info{}, fmt.Errorf("%w: %v", driverplugin.ErrInvalid, err)
	}
	settings := g.o.settings()
	drv, err := gvisor.New(gvisor.Options{
		Paths:    p,
		Settings: func() config.Settings { return settings },
		VMMPath:  g.o.vmm,
		InitPath: g.o.init,
		Logger:   g.log,
		Backend:  h.Name,
	})
	if err != nil {
		return driverplugin.Info{}, err
	}
	g.mu.Lock()
	g.host, g.drv = h, drv
	g.mu.Unlock()
	return driverplugin.Info{
		Kind: driverplugin.KindContainer, Version: version.String(),
		Capabilities: []driverplugin.Capability{driverplugin.CapShadowFile},
	}, nil
}

// driver returns the gVisor driver and the host. It fails before Info.
func (g *gvplug) driver() (backend.Driver, driverplugin.Host, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.drv == nil {
		return nil, driverplugin.Host{}, errors.New("the daemon did not call Info first")
	}
	return g.drv, g.host, nil
}

func (g *gvplug) Check(ctx context.Context) driverplugin.Check {
	drv, _, err := g.driver()
	if err != nil {
		return driverplugin.Check{Reason: err.Error()}
	}
	c := drv.Check(ctx)
	return driverplugin.Check{Available: c.Available, Reason: c.Reason, Limited: c.Limited, Details: c.Details}
}

func (g *gvplug) Prepare(ctx context.Context, spec *driverplugin.Spec) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	s, err := toBackendSpec(spec)
	if err != nil {
		return err
	}
	return drv.Prepare(ctx, s)
}

func (g *gvplug) Start(ctx context.Context, spec *driverplugin.Spec) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	s, err := toBackendSpec(spec)
	if err != nil {
		return err
	}
	return drv.Start(ctx, s)
}

func (g *gvplug) Stop(ctx context.Context, id string, timeout time.Duration) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	return drv.Stop(ctx, id, timeout)
}

func (g *gvplug) Remove(ctx context.Context, id string) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	return drv.Remove(ctx, id)
}

func (g *gvplug) Status(ctx context.Context, id string) (driverplugin.Status, error) {
	drv, _, err := g.driver()
	if err != nil {
		return driverplugin.Status{}, err
	}
	st, err := drv.Status(ctx, id)
	if err != nil {
		return driverplugin.Status{}, err
	}
	return fromBackendStatus(st), nil
}

// Endpoints returns the sockets of the gVisor helper: the helper socket
// and the guest agent socket in the runtime folder of the sandbox.
func (g *gvplug) Endpoints(ctx context.Context, id string) (driverplugin.Endpoints, error) {
	drv, h, err := g.driver()
	if err != nil {
		return driverplugin.Endpoints{}, err
	}
	run, ok := h.SandboxRuntimeDir(id)
	if !ok {
		return driverplugin.Endpoints{}, fmt.Errorf("%w: bad sandbox ID", driverplugin.ErrInvalid)
	}
	st, err := drv.Status(ctx, id)
	if err != nil {
		return driverplugin.Endpoints{}, err
	}
	if st.State != backend.StateRunning {
		return driverplugin.Endpoints{}, fmt.Errorf("%w: sandbox %s", driverplugin.ErrNotRunning, id)
	}
	return driverplugin.Endpoints{
		HelperSocket: filepath.Join(run, vmmconf.SocketFile),
		GuestSocket:  filepath.Join(run, vmmconf.GuestDir, vmmconf.AgentSocket),
	}, nil
}

func (g *gvplug) DiskUsage(ctx context.Context, id string) (int64, error) {
	drv, _, err := g.driver()
	if err != nil {
		return 0, err
	}
	return drv.DiskUsage(ctx, id)
}

func (g *gvplug) UnpackLayers(ctx context.Context, layers []string, dst string) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	return drv.UnpackLayers(ctx, layers, dst)
}

func (g *gvplug) ExportChanges(ctx context.Context, id string, o driverplugin.ExportOptions, w io.Writer) (driverplugin.ExportStats, error) {
	drv, _, err := g.driver()
	if err != nil {
		return driverplugin.ExportStats{}, err
	}
	ce, ok := drv.(backend.ChangeExporter)
	if !ok {
		return driverplugin.ExportStats{}, driverplugin.ErrUnsupported
	}
	st, err := ce.ExportChanges(ctx, id, backend.ExportOptions{Exclude: o.Exclude, MaxBytes: o.MaxBytes, MaxEntries: o.MaxEntries}, w)
	return driverplugin.ExportStats{Entries: st.Entries, Bytes: st.Bytes, Skipped: st.Skipped}, err
}

func (g *gvplug) ReviewList(ctx context.Context, id string, w io.Writer) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	rr, ok := drv.(backend.ReviewReader)
	if !ok {
		return driverplugin.ErrUnsupported
	}
	return rr.ReviewList(ctx, id, w)
}

func (g *gvplug) ReviewGet(ctx context.Context, id string, paths []string, w io.Writer) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	rr, ok := drv.(backend.ReviewReader)
	if !ok {
		return driverplugin.ErrUnsupported
	}
	return rr.ReviewGet(ctx, id, paths, w)
}

func (g *gvplug) RemoveTree(ctx context.Context, dir string) error {
	drv, _, err := g.driver()
	if err != nil {
		return err
	}
	tr, ok := drv.(interface {
		RemoveTree(ctx context.Context, dir string) error
	})
	if !ok {
		return driverplugin.ErrUnsupported
	}
	return tr.RemoveTree(ctx, dir)
}

// toBackendSpec converts the spec of the daemon for the gVisor driver.
// The guest configuration is a JSON object; the SDK limits its size.
func toBackendSpec(s *driverplugin.Spec) (*backend.Spec, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: no sandbox spec", driverplugin.ErrInvalid)
	}
	var g guestproto.Config
	if len(s.GuestConfigJSON) > 0 {
		if err := json.Unmarshal(s.GuestConfigJSON, &g); err != nil {
			return nil, fmt.Errorf("%w: the guest configuration is not valid JSON", driverplugin.ErrInvalid)
		}
	}
	out := &backend.Spec{
		ID:   s.ID,
		Name: s.Name,
		Image: backend.Image{
			Ref:       s.Image.Ref,
			Digest:    s.Image.Digest,
			RootfsDir: s.Image.RootfsDir,
			Env:       s.Image.Env,
		},
		Resources:  backend.Resources{CPUs: s.Resources.CPUs, MemoryBytes: s.Resources.MemoryBytes, DiskBytes: s.Resources.DiskBytes},
		Guest:      g,
		CACertPEM:  s.CACertPEM,
		DataDir:    s.DataDir,
		RuntimeDir: s.RuntimeDir,
		Docker:     s.Docker,
	}
	for _, m := range s.Mounts {
		out.Mounts = append(out.Mounts, backend.Mount{Source: m.Source, Destination: m.Destination, ReadOnly: m.ReadOnly, Review: m.Review})
	}
	for _, sh := range s.Shadows {
		out.Shadows = append(out.Shadows, backend.Shadow{GuestPath: sh.GuestPath, HostDir: sh.HostDir, File: sh.File})
	}
	for _, r := range s.ReviewPrune {
		out.ReviewPrune = append(out.ReviewPrune, guestproto.ReviewPrune{Path: r.Path, Type: r.Type, SHA256: r.SHA256, Link: r.Link})
	}
	return out, nil
}

// fromBackendStatus converts a status of the gVisor driver.
func fromBackendStatus(st backend.Status) driverplugin.Status {
	out := driverplugin.Status{
		State:     driverplugin.StateStopped,
		HelperPID: st.HelperPID,
		GuestPID:  st.GuestPID,
		StartedAt: st.StartedAt,
		Message:   st.Message,
	}
	if st.State == backend.StateRunning {
		out.State = driverplugin.StateRunning
	}
	if st.LimitsApplied != nil {
		v := *st.LimitsApplied
		out.LimitsApplied = &v
	}
	return out
}
