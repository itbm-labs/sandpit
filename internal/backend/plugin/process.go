package plugin

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// process is one running program of a plug-in. The goroutine that
// started it owns it (Driver.watch): only that goroutine stops it and
// removes its socket folder.
type process struct {
	pc     *goplugin.Client
	cmd    *exec.Cmd
	rpc    goplugin.ClientProtocol
	conn   *grpc.ClientConn
	client *driverplugin.Client
	info   driverplugin.Info
	dir    string
	pid    int
	// started is the start time of the program.
	started time.Time

	stopOnce sync.Once
	stop     chan struct{}
	// ready is closed when the driver uses the process (Driver.proc).
	// The goroutine that owns p starts to watch the process only after
	// that, so that it never sees a stop before the driver uses p.
	readyOnce sync.Once
	ready     chan struct{}
}

// requestStop asks the goroutine that owns p to stop the process.
func (p *process) requestStop() {
	p.stopOnce.Do(func() { close(p.stop) })
}

// adopted tells the goroutine that owns p that the driver uses p. d.mu
// must be held, and Driver.proc must be p.
func (p *process) adopted() {
	p.readyOnce.Do(func() { close(p.ready) })
}

// exited tells if the process ended.
func (p *process) exited() bool {
	if p.pc == nil {
		return false
	}
	return p.pc.Exited() || processGone(p.pid)
}

// ping runs the gRPC health check of go-plugin on the connection.
func (p *process) ping(timeout time.Duration) error {
	if p.conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	r, err := healthpb.NewHealthClient(p.conn).Check(ctx, &healthpb.HealthCheckRequest{Service: goplugin.GRPCServiceName})
	if err != nil {
		return err
	}
	if r.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		return errors.New("the plug-in is not serving")
	}
	return nil
}

// terminate stops the process and waits until it ends, for at most
// about 2 x wait. A process with a connection gets the graceful stop of
// go-plugin first.
func (p *process) terminate(wait time.Duration) {
	if p.pc == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	if p.rpc != nil {
		// go-plugin waits for the pipes of the process. A helper that
		// kept them open would block Kill, so Kill gets a time limit.
		done := make(chan struct{})
		go func() {
			p.pc.Kill()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(wait):
		}
	}
	p.kill()
	deadline := time.Now().Add(wait)
	for !p.exited() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
}

// kill sends SIGKILL (on Windows: terminates) the process. It never
// connects to the plug-in.
func (p *process) kill() {
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}

// cleanup removes the socket folder of the process.
func (p *process) cleanup() {
	if p.dir != "" {
		_ = os.RemoveAll(p.dir)
	}
}

// startProcess starts the program of the plug-in, checks its handshake
// address, connects, and sends the host information.
func (d *Driver) startProcess(ctx context.Context) (_ *process, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkProgram(d.p.Path); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(d.o.SocketDir, d.p.Name+".")
	if err != nil {
		return nil, fmt.Errorf("make the socket folder of the plug-in: %w", err)
	}
	p := &process{dir: dir, stop: make(chan struct{}), ready: make(chan struct{})}
	defer func() {
		if err != nil {
			p.terminate(d.t.killWait)
			p.cleanup()
		}
	}()
	// The go-plugin server makes its socket <dir>/plugin<random>, with a
	// random part of at most 10 digits.
	if socketDirEnv && len(dir)+len(string(filepath.Separator)+"plugin")+10 > maxSocketPath {
		return nil, fmt.Errorf("the socket path of the plug-in would be longer than %d bytes; use a shorter plug-in name or a shorter data folder", maxSocketPath)
	}

	cmd := exec.Command(d.p.Path, d.p.Args...)
	cmd.Env = pluginEnv(d.o.Env, dir)
	cmd.SysProcAttr = sysProcAttr()
	if d.o.StateDir != "" {
		cmd.Dir = d.o.StateDir
	}
	p.cmd = cmd
	p.pc = goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  driverplugin.Handshake,
		Plugins:          driverplugin.HostPlugins(),
		Cmd:              cmd,
		SecureConfig:     &goplugin.SecureConfig{Checksum: d.sum, Hash: sha256.New()},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		AutoMTLS:         true,
		SkipHostEnv:      true,
		StartTimeout:     d.t.start,
		GRPCDialOptions:  driverplugin.DialOptions(),
		Stderr:           d.logf,
		Logger: hclog.New(&hclog.LoggerOptions{
			Name:       "driver-plugin",
			Level:      hclogLevel(d.log),
			Output:     newLogWriter(d.log),
			JSONFormat: true,
		}),
		PluginLogBufferSize: maxLogLine,
	})
	addr, err := p.pc.Start()
	if cmd.Process != nil {
		p.pid = cmd.Process.Pid
		p.started = time.Now()
	}
	if err != nil {
		if errors.Is(err, goplugin.ErrChecksumsDoNotMatch) {
			return nil, errors.New("the SHA-256 digest of the plug-in program is not the sha256 of the settings")
		}
		return nil, fmt.Errorf("start the plug-in: %s", cleanText(err.Error(), maxErrText))
	}
	if err := checkAddr(addr.Network(), addr.String(), dir, allowTCP); err != nil {
		return nil, err
	}
	if addr.Network() == "unix" {
		if err := checkSocketFile(addr.String()); err != nil {
			return nil, err
		}
	}
	rpc, err := p.pc.Client()
	if err != nil {
		return nil, fmt.Errorf("connect to the plug-in: %s", cleanText(err.Error(), maxErrText))
	}
	p.rpc = rpc
	if gc, ok := rpc.(*goplugin.GRPCClient); ok {
		p.conn = gc.Conn
	}
	raw, err := rpc.Dispense(driverplugin.PluginName)
	if err != nil {
		return nil, fmt.Errorf("connect to the plug-in: %s", cleanText(err.Error(), maxErrText))
	}
	c, ok := raw.(*driverplugin.Client)
	if !ok {
		return nil, errors.New("connect to the plug-in: the plug-in set gave no driver client")
	}
	p.client = c
	ictx, cancel := context.WithTimeout(ctx, d.t.info)
	defer cancel()
	info, err := c.Info(ictx, driverplugin.Host{
		Name:         d.p.Name,
		Version:      d.o.Version,
		Protocol:     driverplugin.ProtocolVersion,
		SandboxesDir: d.o.SandboxesDir,
		RuntimeDir:   d.o.RuntimeDir,
		StateDir:     d.o.StateDir,
	})
	if err != nil {
		return nil, fmt.Errorf("the plug-in did not give its information: %s", cleanText(err.Error(), maxErrText))
	}
	p.info = info
	return p, nil
}

// checkProgram checks that path is a regular file that can run. The
// SHA-256 check of go-plugin reads the same file.
func checkProgram(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return fmt.Errorf("the plug-in program %s: %v", cleanText(path, 256), err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("the plug-in program %s is not a regular file", cleanText(path, 256))
	}
	if !executable(fi) {
		return fmt.Errorf("the plug-in program %s cannot run (it has no execute permission)", cleanText(path, 256))
	}
	return nil
}

// pluginEnv returns the clean environment of a plug-in: the base
// environment of the system, the items of extra, and the socket folder of
// go-plugin. An item of extra replaces a base item with the same name.
func pluginEnv(extra []string, dir string) []string {
	base := baseEnv()
	names := make(map[string]bool, len(extra))
	for _, e := range extra {
		k, _, _ := strings.Cut(e, "=")
		names[envKey(k)] = true
	}
	env := make([]string, 0, len(base)+len(extra)+1)
	for _, e := range base {
		k, _, _ := strings.Cut(e, "=")
		if !names[envKey(k)] {
			env = append(env, e)
		}
	}
	env = append(env, extra...)
	if socketDirEnv {
		env = append(env, goplugin.EnvUnixSocketDir+"="+dir)
	}
	return env
}

// prepareSocketDir makes the socket folder with mode 0700, and removes
// the folders of earlier starts of the plug-in name.
func prepareSocketDir(dir, name string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the plug-in socket folder: %w", err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("check the plug-in socket folder: %w", err)
	}
	if !fi.IsDir() {
		return errors.New("the plug-in socket folder is not a folder")
	}
	if err := checkOwner(fi); err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("set the mode of the plug-in socket folder: %w", err)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read the plug-in socket folder: %w", err)
	}
	for _, e := range ents {
		// The names of the start folders are <name>.<random>. A plug-in
		// name has no ".", so the prefix matches only this plug-in.
		if e.IsDir() && strings.HasPrefix(e.Name(), name+".") {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// watch watches the process p until it ends or until a stop request.
func (d *Driver) watch(p *process) {
	tick := time.NewTicker(d.t.poll)
	defer tick.Stop()
	nextHealth := time.Now().Add(d.t.health)
	fails := 0
	for {
		select {
		case <-p.stop:
			p.terminate(d.t.killWait)
			p.cleanup()
			return
		case <-tick.C:
		}
		if p.exited() {
			d.stopping(p, "the plug-in process ended")
			p.terminate(d.t.killWait)
			p.cleanup()
			d.crashed(p, "exited", "the plug-in process ended")
			return
		}
		if time.Now().Before(nextHealth) {
			continue
		}
		if err := p.ping(d.t.healthTimeout); err != nil {
			fails++
			d.log.Warn("the driver plug-in did not answer the health check", "failures", fails)
		} else {
			fails = 0
		}
		nextHealth = time.Now().Add(d.t.health)
		if fails >= d.t.healthFailures {
			d.stopping(p, "the plug-in did not answer the health check")
			p.kill()
			p.terminate(d.t.killWait)
			p.cleanup()
			d.crashed(p, "health", "the plug-in did not answer the health check")
			return
		}
	}
}
