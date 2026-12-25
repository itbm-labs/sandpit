package gvisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Timeouts of the driver. Variables, so that tests can change them.
var (
	startTimeout      = 60 * time.Second
	readyPollInterval = 100 * time.Millisecond
	// guestStopExtra is the shortest wait for the answer and the exit of
	// the guest agent, also when the stop timeout is 0.
	guestStopExtra  = 2 * time.Second
	helperStopExtra = 2 * time.Second
	killTimeout     = 10 * time.Second
	unlockTimeout   = 10 * time.Second
	logTailBytes    = 4 << 10
	// maxLogLine is the longest line of the helper log in an error, in
	// bytes.
	maxLogLine = 1024
)

// helperCommand is the subcommand of sandpit-vmm that runs the helper of a
// gVisor sandbox.
const helperCommand = "gvisor"

type driver struct {
	opts     Options
	settings func() config.Settings
	log      *slog.Logger
	scopes   *userScopes

	mu       sync.Mutex
	locks    map[string]*sync.Mutex
	children map[string]*child
}

// child is a helper that this driver started. The driver reaps it.
type child struct {
	pid  int
	done chan struct{}
	// limitsApplied tells if the CPU, memory and process limits apply.
	// d.mu guards it.
	limitsApplied *bool
}

func newDriver(opts Options) (backend.Driver, error) {
	if opts.Paths.DataDir == "" || opts.Paths.RuntimeDir == "" {
		return nil, errors.New("gvisor: the data and runtime folders are not set")
	}
	d := &driver{opts: opts, locks: map[string]*sync.Mutex{}, children: map[string]*child{}, scopes: newUserScopes()}
	d.settings = opts.Settings
	if d.settings == nil {
		d.settings = config.Defaults
	}
	d.log = opts.Logger
	if d.log == nil {
		d.log = slog.New(slog.DiscardHandler)
	}
	return d, nil
}

// limitsPlacer returns the beforeRelease function of a rootless helper: it
// moves the helper into a systemd user scope with the limits of spec. The
// limits are best effort: if the user manager cannot make the scope, the
// sandbox starts with no limits and the daemon log tells why. *applied
// tells the result; Status reports it, and the manager then marks the
// resource limits of the sandbox as limited. Check marks them as limited
// when they are not available on the host.
func (d *driver) limitsPlacer(ctx context.Context, spec *backend.Spec, applied *bool) func(pid int) error {
	*applied = false
	if ok, reason := d.scopes.available(); !ok {
		d.log.Warn("the sandbox has no CPU, memory or process limits", "sandbox", spec.ID, "reason", reason)
		return nil
	}
	return func(pid int) error {
		cg, err := d.scopes.place(ctx, spec.ID, pid, spec.Resources)
		if err != nil {
			d.log.Warn("the sandbox has no CPU, memory or process limits", "sandbox", spec.ID, "err", err)
			return nil
		}
		if err := d.scopes.verify(cg, spec.Resources); err != nil {
			d.log.Warn("some limits of the sandbox are not applied", "sandbox", spec.ID, "err", err)
			return nil
		}
		*applied = true
		d.log.Debug("the sandbox limits are applied", "sandbox", spec.ID, "cgroup", cg)
		return nil
	}
}

func (d *driver) Name() string { return Name }

// lock serializes Start, Stop and Remove of one sandbox.
func (d *driver) lock(id string) func() {
	d.mu.Lock()
	l, ok := d.locks[id]
	if !ok {
		l = &sync.Mutex{}
		d.locks[id] = l
	}
	d.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (d *driver) dirs(id string) (data, run string, err error) {
	if !vmmconf.ValidID(id) {
		return "", "", fmt.Errorf("bad sandbox ID %q", id)
	}
	return d.opts.Paths.SandboxDataDir(id), d.opts.Paths.SandboxRuntimeDir(id), nil
}

// checkSpec checks the parts of spec that the driver uses, and returns the
// data and runtime folders.
func (d *driver) checkSpec(spec *backend.Spec) (data, run string, err error) {
	if spec == nil {
		return "", "", errors.New("no sandbox spec")
	}
	data, run, err = d.dirs(spec.ID)
	if err != nil {
		return "", "", err
	}
	if spec.DataDir != "" && filepath.Clean(spec.DataDir) != data {
		return "", "", fmt.Errorf("the data folder must be %s, not %s", data, spec.DataDir)
	}
	if spec.RuntimeDir != "" && filepath.Clean(spec.RuntimeDir) != run {
		return "", "", fmt.Errorf("the runtime folder must be %s, not %s", run, spec.RuntimeDir)
	}
	if !validName(spec.Name) {
		return "", "", fmt.Errorf("bad sandbox name %q", spec.Name)
	}
	for i, m := range spec.Mounts {
		if !filepath.IsAbs(m.Source) || !filepath.IsAbs(m.Destination) || filepath.Clean(m.Destination) != m.Destination || m.Destination == "/" {
			return "", "", fmt.Errorf("mount %d (%s to %s) needs absolute paths, and the destination cannot be /", i, m.Source, m.Destination)
		}
		if err := checkReviewMount(i, m); err != nil {
			return "", "", err
		}
	}
	if _, ok := reviewMount(spec); !ok && len(spec.ReviewPrune) > 0 {
		return "", "", errors.New("the sandbox has a prune list but no review overlay")
	}
	for i, s := range spec.Shadows {
		if !filepath.IsAbs(s.GuestPath) || filepath.Clean(s.GuestPath) != s.GuestPath || s.GuestPath == "/" {
			return "", "", fmt.Errorf("shadow folder %d: bad guest path %q", i, s.GuestPath)
		}
		if !strings.HasPrefix(filepath.Clean(s.HostDir), data+"/") {
			return "", "", fmt.Errorf("shadow folder %d: %s is not in the sandbox folder %s", i, s.HostDir, data)
		}
	}
	return data, run, nil
}

// validName accepts the sandbox names of the manager: 1 to 63 letters,
// digits, hyphens and periods. The name becomes the guest host name.
func validName(n string) bool {
	if n == "" || len(n) > 63 {
		return false
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func (d *driver) Prepare(ctx context.Context, spec *backend.Spec) error {
	data, _, err := d.checkSpec(spec)
	if err != nil {
		return err
	}
	return prepareData(data, spec)
}

// prepareData makes the data folders of a sandbox. The helper sets the
// owners when it starts.
func prepareData(data string, spec *backend.Spec) error {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(data, 0o700); err != nil {
		return err
	}
	dirs := []string{vmmconf.UpperDir, vmmconf.WorkDir, vmmconf.GuestFilesDir}
	if spec.Docker {
		dirs = append(dirs, vmmconf.DockerDir)
	}
	if _, ok := reviewMount(spec); ok {
		dirs = append(dirs, vmmconf.ReviewDir,
			filepath.Join(vmmconf.ReviewDir, vmmconf.UpperDir),
			filepath.Join(vmmconf.ReviewDir, vmmconf.WorkDir))
	}
	for _, d := range dirs {
		if err := os.Mkdir(filepath.Join(data, d), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	for _, s := range spec.Shadows {
		if err := os.MkdirAll(s.HostDir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// dockerArgs returns the dockerd arguments of this backend. The netstack of
// gVisor has no full netfilter, so dockerd must not change the iptables
// rules. The guest agent adds one source NAT rule for the Docker networks
// instead (Config.DockerSNAT). The MTU of the Docker networks is the MTU of
// the guest link.
func dockerArgs() []string {
	return []string{"--iptables=false", "--ip6tables=false", "--mtu=" + strconv.Itoa(netconf.MTU)}
}

// guestFile is one file of the guest-files folder.
type guestFile struct {
	name string
	data []byte
}

// writeGuestFiles writes the guest-files folder: the guest config, the CA
// certificate, resolv.conf, hosts and the mount point of sandpit-init.
// With Docker, the config also has the dockerd arguments of this backend,
// the source NAT rule and the legacy iptables programs. The guest agent
// adds only the flags of the registry mirror (Config.RegistryMirror). In
// review mode, the config has Config.Review with the "user.overlay."
// attributes, and the folder has the prune list
// (guestproto.ReviewPruneName), an empty JSON array when the spec has no
// items. The helper reads the prune list before it mounts the overlay.
func writeGuestFiles(dir string, spec *backend.Spec) error {
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		return err
	}
	g := spec.Guest
	if g.SandboxID == "" {
		g.SandboxID = spec.ID
	}
	if g.Name == "" {
		g.Name = spec.Name
	}
	if g.Hostname == "" {
		g.Hostname = spec.Name
	}
	if g.Docker != spec.Docker {
		g.Docker = spec.Docker
	}
	if g.Docker {
		g.DockerArgs = append(dockerArgs(), g.DockerArgs...)
		g.DockerSNAT = true
		g.DockerLegacyIPTables = true
	}
	g.Review = nil
	m, review := reviewMount(spec)
	if review {
		g.Review = &guestproto.ReviewConfig{Path: m.Destination, Upper: guestproto.ReviewUpperDir, UserXattr: true}
	}
	cfg, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	files := []guestFile{
		{vmmconf.GuestConfigFile, append(cfg, '\n')},
		{vmmconf.CACertFile, spec.CACertPEM},
		{vmmconf.ResolvConfFile, []byte("nameserver " + netconf.GatewayIP.String() + "\n")},
		{vmmconf.HostsFile, []byte(hostsFile(spec.Name, g.Hostname))},
	}
	prunePath := filepath.Join(dir, guestproto.ReviewPruneName)
	if review {
		prune, err := guestproto.MarshalReviewPrune(spec.ReviewPrune)
		if err != nil {
			return fmt.Errorf("the prune list of the review overlay: %w", err)
		}
		files = append(files, guestFile{guestproto.ReviewPruneName, prune})
	} else if err := os.Remove(prunePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, f := range files {
		if err := vmmconf.WriteFileAtomic(filepath.Join(dir, f.name), f.data, 0o644); err != nil {
			return err
		}
	}
	// runsc needs a mount point for the sandpit-init file bind mount,
	// because /.sandpit is read-only in the guest.
	mp := filepath.Join(dir, vmmconf.InitMountPoint)
	f, err := os.OpenFile(mp, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o755)
	if err != nil {
		return err
	}
	return f.Close()
}

// hostsFile returns /etc/hosts of the guest. The registry mirror name
// (netconf.MirrorName) is a name of the gateway.
func hostsFile(name, hostname string) string {
	var b strings.Builder
	b.WriteString("127.0.0.1\tlocalhost\n")
	b.WriteString("::1\tlocalhost ip6-localhost ip6-loopback\n")
	b.WriteString(netconf.GatewayIP.String() + "\t" + netconf.GatewayName + " " + netconf.MirrorName + "\n")
	b.WriteString(netconf.HostServicesIP.String() + "\t" + netconf.HostName + " " + strings.Join(netconf.HostAliases[:], " ") + "\n")
	names := name
	if hostname != "" && hostname != name {
		names = hostname + " " + name
	}
	b.WriteString(netconf.GuestIP.String() + "\t" + names + "\n")
	return b.String()
}

// makeShadowMountPoints makes the folder of each shadow folder in the host
// workspace when it does not exist. Otherwise runsc would make it through
// the gofer, with a guest owner. The workspace content is untrusted, so
// os.Root refuses links that lead out of the workspace. The driver never
// writes to the host folder of a review mount: runsc makes those mount
// points in the merged view of the overlay, so in the upper layer.
func makeShadowMountPoints(spec *backend.Spec) error {
	for _, s := range spec.Shadows {
		var best *backend.Mount
		for i := range spec.Mounts {
			m := &spec.Mounts[i]
			if strings.HasPrefix(s.GuestPath, m.Destination+"/") && (best == nil || len(m.Destination) > len(best.Destination)) {
				best = m
			}
		}
		if best == nil {
			continue // In the root file system: runsc makes it in the overlay.
		}
		if best.Review {
			continue // In the review overlay: runsc makes it in the upper layer.
		}
		rel := strings.TrimPrefix(s.GuestPath, best.Destination+"/")
		if err := mkdirInRoot(best.Source, rel); err != nil {
			return fmt.Errorf("make the mount point of the shadow folder %s: %w", s.GuestPath, err)
		}
	}
	return nil
}

func mkdirInRoot(base, rel string) error {
	fi, err := os.Stat(base)
	if err != nil {
		return err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		cur = path.Join(cur, part)
		err := root.Mkdir(cur, 0o755)
		switch {
		case err == nil:
			if os.Geteuid() == 0 && st != nil {
				// A root daemon gives the folder the owner of the workspace.
				if err := root.Lchown(cur, int(st.Uid), int(st.Gid)); err != nil {
					return err
				}
			}
		case errors.Is(err, fs.ErrExist):
			fi, err := root.Lstat(cur)
			if err != nil {
				return err
			}
			if !fi.IsDir() {
				return fmt.Errorf("%s exists and is not a folder", filepath.Join(base, cur))
			}
		default:
			return err
		}
	}
	return nil
}

func (d *driver) Start(ctx context.Context, spec *backend.Spec) error {
	data, run, err := d.checkSpec(spec)
	if err != nil {
		return err
	}
	unlock := d.lock(spec.ID)
	defer unlock()
	if st, _ := d.status(spec.ID); st.State == backend.StateRunning {
		return fmt.Errorf("sandbox %s already runs", spec.ID)
	}
	if err := d.waitUnlocked(ctx, data); err != nil {
		return err
	}
	lowers := spec.Image.Rootfs()
	if len(lowers) == 0 {
		return errors.New("the template has no root file system")
	}
	for i, dir := range lowers {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() || !filepath.IsAbs(dir) {
			return fmt.Errorf("the template root file system %q is not a folder", dir)
		}
		lowers[i] = filepath.Clean(dir)
	}
	for _, m := range spec.Mounts {
		fi, err := os.Stat(m.Source)
		if err != nil {
			return fmt.Errorf("mount source %s: %w", m.Source, err)
		}
		if m.Review && !fi.IsDir() {
			return fmt.Errorf("the workspace %s of the review overlay is not a folder", m.Source)
		}
	}
	runsc, err := d.findRunsc()
	if err != nil {
		return err
	}
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return err
	}
	initPath, err := findBinary("sandpit-init", d.opts.InitPath)
	if err != nil {
		return err
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return err
	}
	settings := d.settings()

	if err := prepareData(data, spec); err != nil {
		return fmt.Errorf("prepare the sandbox disk: %w", err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(run, 0o700); err != nil {
		return err
	}
	// The helper can write to the runtime folder, so the driver works in
	// it only through an os.Root: an entry there can be a link that a
	// helper which was taken over made.
	root, err := os.OpenRoot(run)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := vmmconf.MakeDir(root, vmmconf.GuestDir, 0o700); err != nil {
		return err
	}
	removeRuntimeFiles(root)
	// A killed runsc leaves its cgroups, and runsc does not take over a
	// cgroup that exists.
	cleanupCgroups(spec.ID)
	if err := writeGuestFiles(filepath.Join(data, vmmconf.GuestFilesDir), spec); err != nil {
		return fmt.Errorf("write the guest files: %w", err)
	}
	if err := makeShadowMountPoints(spec); err != nil {
		return err
	}
	hostname := spec.Guest.Hostname
	if hostname == "" {
		hostname = spec.Name
	}
	// The helper mounts the review overlay, so the review mount goes from
	// the mounts to the review section.
	mounts, review := splitReviewMount(spec)
	cfg := &vmmconf.Config{
		Version:    vmmconf.Version,
		SandboxID:  spec.ID,
		Hostname:   hostname,
		RuntimeDir: run,
		DataDir:    data,
		LowerDirs:  lowers,
		InitPath:   initPath,
		Runsc:      vmmconf.Runsc{Path: runsc, Platform: platform(settings), ExtraFlags: settings.Runsc.ExtraFlags},
		Plan:       plan,
		Mounts:     mounts,
		Review:     review,
		Shadows:    spec.Shadows,
		Docker:     spec.Docker,
		Resources:  spec.Resources,
		NoCgroups:  !plan.Rootless && cgroupMode() == "",
		Env:        spec.Image.Env,
		AgentUID:   spec.Guest.AgentUID,
		AgentGID:   spec.Guest.AgentGID,
		Backend:    d.opts.Backend,
	}
	cfgPath := filepath.Join(run, vmmconf.ConfigFile)
	if err := cfg.Write(cfgPath); err != nil {
		return fmt.Errorf("write %s: %w", cfgPath, err)
	}
	logPath := filepath.Join(run, vmmconf.LogFile)
	logf, err := vmmconf.CreateLog(root, vmmconf.LogFile)
	if err != nil {
		return fmt.Errorf("make %s: %w", logPath, err)
	}
	// With root, runsc applies the limits in its cgroup, unless it cannot
	// write to the cgroup file system.
	applied := !cfg.NoCgroups
	var place func(pid int) error
	if plan.Rootless {
		place = d.limitsPlacer(ctx, spec, &applied)
	}
	c, err := d.startHelper(vmmPath, cfgPath, plan, logf, place)
	logf.Close()
	if err != nil {
		return fmt.Errorf("start the helper: %w%s", err, helperproc.CleanLogTail(logPath, logTailBytes, maxLogLine))
	}
	d.mu.Lock()
	c.limitsApplied = &applied
	d.mu.Unlock()
	if err := d.waitReady(ctx, spec.ID, c); err != nil {
		if readStopReason(run) == backend.StopReasonMemoryLimit {
			err = fmt.Errorf("%w: the sandbox needs more than its memory limit of %d MiB to start", err, spec.Resources.MemoryBytes>>20)
		}
		d.kill(c.pid)
		select {
		case <-c.done:
		case <-time.After(killTimeout):
		}
		d.cleanupStopped(spec.ID, run)
		return fmt.Errorf("start sandbox %s: %w%s", spec.ID, err, helperproc.CleanLogTail(logPath, logTailBytes, maxLogLine))
	}
	return nil
}

func platform(s config.Settings) string {
	if s.Runsc.Platform != "" {
		return s.Runsc.Platform
	}
	return "systrap"
}

// startHelper starts sandpit-vmm gvisor in new namespaces and keeps it as a
// child, so that the driver reaps it.
func (d *driver) startHelper(vmmPath, cfgPath string, plan userns.Plan, logf *os.File, place func(pid int) error) (*child, error) {
	cmd, err := launch(vmmPath, launchOptions{
		args:          []string{helperCommand, "--config", cfgPath},
		newNet:        true,
		plan:          plan,
		stdout:        logf,
		stderr:        logf,
		setsid:        true,
		beforeRelease: place,
	})
	if err != nil {
		return nil, err
	}
	c := &child{pid: cmd.Process.Pid, done: make(chan struct{})}
	id := filepath.Base(filepath.Dir(cfgPath))
	d.mu.Lock()
	d.children[id] = c
	d.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		close(c.done)
		d.mu.Lock()
		if d.children[id] == c {
			delete(d.children, id)
		}
		d.mu.Unlock()
	}()
	return c, nil
}

// waitReady waits until the helper socket answers Hello and the guest
// agent answers OpHello.
func (d *driver) waitReady(ctx context.Context, id string, c *child) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	helperOK := false
	var lastErr error
	tick := time.NewTicker(readyPollInterval)
	defer tick.Stop()
	for {
		if !helperOK {
			if lastErr = d.pingHelper(ctx, id); lastErr == nil {
				helperOK = true
			}
		}
		if helperOK {
			if lastErr = d.pingGuest(ctx, id); lastErr == nil {
				return nil
			}
		}
		select {
		case <-c.done:
			return errors.New("the helper stopped")
		case <-ctx.Done():
			what := "the helper"
			if helperOK {
				what = "the guest agent"
			}
			if lastErr != nil {
				return fmt.Errorf("%s did not answer in time (%v)", what, lastErr)
			}
			return fmt.Errorf("%s did not answer in time", what)
		case <-tick.C:
		}
	}
}

func (d *driver) pingHelper(ctx context.Context, id string) error {
	conn, err := d.DialHelper(ctx, id)
	if err != nil {
		return err
	}
	sess, hello, err := helperproto.Client(conn)
	if err != nil {
		conn.Close()
		return err
	}
	sess.Close()
	if hello.SandboxID != id {
		return fmt.Errorf("the helper is for sandbox %q", hello.SandboxID)
	}
	return nil
}

func (d *driver) pingGuest(ctx context.Context, id string) error {
	conn, err := d.DialGuest(ctx, id)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	c, _, err := guestproto.NewClient(conn)
	if err != nil {
		return err
	}
	return c.Close()
}

func (d *driver) Stop(ctx context.Context, id string, timeout time.Duration) error {
	_, run, err := d.dirs(id)
	if err != nil {
		return err
	}
	unlock := d.lock(id)
	defer unlock()
	h, _ := d.find(id)
	if h.PID == 0 {
		d.cleanupStopped(id, run)
		return nil
	}
	timeout = max(timeout, 0)
	pid := h.PID
	if h.RuntimeDir != "" {
		run = h.RuntimeDir
	}

	// 1. Ask the guest agent to stop. With a timeout of 0, the agent still
	// gets a short time to kill the processes and to write the file system
	// caches to disk.
	if err := d.shutdownGuest(ctx, id, timeout); err == nil {
		if d.waitExit(ctx, id, pid, max(timeout, guestStopExtra)) {
			d.cleanupStopped(id, run)
			return nil
		}
	}
	// 2. Ask the helper: SIGTERM to the guest init, then a kill of runsc.
	// The helper goes on with the stop when the session breaks, so the
	// wait for the exit decides, not the answer.
	// When the helper socket does not answer, the kill comes at once.
	extra := helperStopExtra
	if err := d.shutdownHelper(ctx, id, extra); !errors.Is(err, backend.ErrNotRunning) {
		if d.waitExit(ctx, id, pid, extra+5*time.Second) {
			d.cleanupStopped(id, run)
			return nil
		}
	}
	// 3. Kill the helper and all processes of its session.
	d.kill(pid)
	if !d.waitExit(context.WithoutCancel(ctx), id, pid, killTimeout) {
		return fmt.Errorf("the helper of sandbox %s (process %d) did not stop", id, pid)
	}
	d.cleanupStopped(id, run)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

// shutdownGuest sends OpShutdown to the guest agent of sandbox id, and
// waits for the answer. The wait is timeout, but at least guestStopExtra.
func (d *driver) shutdownGuest(ctx context.Context, id string, timeout time.Duration) error {
	dial := min(timeout+guestStopExtra, 5*time.Second)
	cctx, cancel := context.WithTimeout(ctx, dial)
	defer cancel()
	conn, err := d.DialGuest(cctx, id)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(dial))
	c, _, err := guestproto.NewClient(conn)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = conn.SetDeadline(time.Time{})
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: guestproto.ShutdownTimeoutMS(timeout)})
		done <- err
	}()
	select {
	case err := <-done:
		// The guest may stop before it answers; that is a success too.
		if err != nil && !errors.Is(err, net.ErrClosed) && !strings.Contains(err.Error(), "closed") && !strings.Contains(err.Error(), "EOF") {
			return err
		}
		return nil
	case <-time.After(max(timeout, guestStopExtra)):
		return nil // The wait for the exit decides.
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *driver) shutdownHelper(ctx context.Context, id string, timeout time.Duration) error {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := d.DialHelper(cctx, id)
	if err != nil {
		return err
	}
	sess, _, err := helperproto.Client(conn)
	if err != nil {
		conn.Close()
		return err
	}
	defer sess.Close()
	_, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpShutdown, TimeoutMS: int(timeout / time.Millisecond)})
	return err
}

// waitExit waits until the helper process pid has stopped, up to d.
func (d *driver) waitExit(ctx context.Context, id string, pid int, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if !d.alive(id, pid) {
			return true
		}
		select {
		case <-deadline.C:
			return !d.alive(id, pid)
		case <-ctx.Done():
			return !d.alive(id, pid)
		case <-tick.C:
		}
	}
}

// alive tells if the helper pid of sandbox id still runs.
func (d *driver) alive(id string, pid int) bool { return d.runOf(id, pid) != "" }

// runOf returns the runtime folder of the running helper pid of sandbox
// id, or "" when pid is not a helper of it (see helperproc.Search).
func (d *driver) runOf(id string, pid int) string {
	_, run, err := d.dirs(id)
	if err != nil {
		return ""
	}
	d.mu.Lock()
	c := d.children[id]
	d.mu.Unlock()
	if c != nil && c.pid == pid {
		select {
		case <-c.done:
			return ""
		default:
			return run
		}
	}
	return helperproc.RuntimeDirOf(pid, helperCommand, id)
}

// find finds the running helper of sandbox id. An earlier daemon with
// another runtime folder can have started it.
func (d *driver) find(id string) (helperproc.Helper, error) {
	data, run, err := d.dirs(id)
	if err != nil {
		return helperproc.Helper{}, err
	}
	return helperproc.Search{
		RuntimeDir: run,
		DataDir:    data,
		Earlier:    d.opts.Paths.EarlierSandboxRuntimeDirs(id),
		RunOf:      func(pid int) string { return d.runOf(id, pid) },
	}.Find()
}

// waitUnlocked waits a short time until no process has the lock of the
// data folder data. A helper that ended a moment ago can still have it.
func (d *driver) waitUnlocked(ctx context.Context, data string) error {
	return vmmconf.WaitUnlocked(ctx, data, unlockTimeout)
}

// cleanupRuntime removes the files that a stopped or killed helper leaves.
// The runsc state folder can keep mount points that the helper could not
// remove while its mounts existed (runsc makes "null-netns" there). The
// helper could write to the runtime folder, so cleanupRuntime works below
// an os.Root and never follows a link out of the folder; a link in place
// of the runsc folder goes, not its target.
func (d *driver) cleanupRuntime(run string) {
	root, err := os.OpenRoot(run)
	if err != nil {
		return
	}
	defer root.Close()
	removeRuntimeFiles(root)
	_ = vmmconf.ClearDir(root, vmmconf.RunscDir)
}

// cleanupStopped removes what a stopped or killed helper of sandbox id
// leaves: the runtime files and, with root, the cgroups of runsc.
func (d *driver) cleanupStopped(id, run string) {
	d.cleanupRuntime(run)
	cleanupCgroups(id)
}

// removeRuntimeFiles removes the files of the last helper from the runtime
// folder root.
func removeRuntimeFiles(root *os.Root) {
	for _, f := range []string{vmmconf.PIDFile, vmmconf.GuestPIDs, vmmconf.SocketFile, vmmconf.StopFile, vmmconf.GuestDir + "/" + vmmconf.AgentSocket} {
		_ = root.Remove(f)
	}
}

func (d *driver) Remove(ctx context.Context, id string) error {
	data, run, err := d.dirs(id)
	if err != nil {
		return err
	}
	unlock := d.lock(id)
	defer unlock()
	if st, _ := d.status(id); st.State == backend.StateRunning {
		return fmt.Errorf("sandbox %s still runs; stop it first", id)
	}
	if err := d.waitUnlocked(ctx, data); err != nil {
		return err
	}
	cleanupCgroups(id)
	var existing []string
	for _, p := range append([]string{data, run}, d.opts.Paths.EarlierSandboxRuntimeDirs(id)...) {
		if _, err := os.Lstat(p); err == nil {
			existing = append(existing, p)
		}
	}
	if len(existing) == 0 {
		return nil
	}
	if err := d.removeTrees(ctx, existing); err != nil {
		return fmt.Errorf("remove sandbox %s: %w", id, err)
	}
	return nil
}

func (d *driver) Status(ctx context.Context, id string) (backend.Status, error) {
	if _, _, err := d.dirs(id); err != nil {
		return backend.Status{}, err
	}
	return d.status(id)
}

func (d *driver) status(id string) (backend.Status, error) {
	_, run, err := d.dirs(id)
	if err != nil {
		return backend.Status{}, err
	}
	h, err := d.find(id)
	switch {
	case err != nil:
		return backend.Status{State: backend.StateStopped, StopReason: readStopReason(run)}, nil
	case h.PID == 0:
		return backend.Status{State: backend.StateStopped, Message: "the helper is not running", StopReason: readStopReason(run)}, nil
	}
	st := backend.Status{State: backend.StateRunning, HelperPID: h.PID, StartedAt: h.Since, Unreachable: h.Lost}
	if h.RuntimeDir != "" {
		if gpid, _, err := helperproc.ReadPIDFile(filepath.Join(h.RuntimeDir, vmmconf.GuestPIDs)); err == nil {
			st.GuestPID = gpid
		}
	}
	d.mu.Lock()
	if c := d.children[id]; c != nil && c.pid == h.PID && c.limitsApplied != nil {
		v := *c.limitsApplied
		st.LimitsApplied = &v
	}
	d.mu.Unlock()
	return st, nil
}

// readStopReason returns the reason of the end of the last run, from the file
// that the helper wrote in the runtime folder run, or "".
func readStopReason(run string) string {
	data, _, err := helperproc.ReadFile(filepath.Join(run, vmmconf.StopFile), vmmconf.MaxStopFile)
	if err != nil {
		return ""
	}
	i, err := vmmconf.ParseStopInfo(data)
	if err != nil {
		return ""
	}
	switch i.Reason {
	case vmmconf.StopMemoryLimit:
		return backend.StopReasonMemoryLimit
	case vmmconf.StopHostMemory:
		return backend.StopReasonHostMemory
	}
	return ""
}

func (d *driver) DialHelper(ctx context.Context, id string) (net.Conn, error) {
	return d.dial(id, func(run string) (net.Conn, error) {
		return helperproc.DialUnixNoFollow(ctx, filepath.Join(run, vmmconf.SocketFile))
	})
}

func (d *driver) DialGuest(ctx context.Context, id string) (net.Conn, error) {
	return d.dial(id, func(run string) (net.Conn, error) {
		// The guest controls this folder (it is /run/sandpit in the
		// guest), so the dial must not follow a link that the guest made.
		return d.dialAgent(ctx, filepath.Join(run, vmmconf.GuestDir, vmmconf.AgentSocket))
	})
}

// dial connects to a socket of the helper of sandbox id with connect. run
// is the runtime folder of the sandbox. When that fails, it is the runtime
// folder that a helper of an earlier daemon uses.
func (d *driver) dial(id string, connect func(run string) (net.Conn, error)) (net.Conn, error) {
	_, run, err := d.dirs(id)
	if err != nil {
		return nil, err
	}
	conn, err := connect(run)
	if err == nil {
		return conn, nil
	}
	if h, _ := d.find(id); h.RuntimeDir != "" && h.RuntimeDir != run {
		if conn, err = connect(h.RuntimeDir); err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("%w: %v", backend.ErrNotRunning, err)
}

func (d *driver) DiskUsage(ctx context.Context, id string) (int64, error) {
	data, _, err := d.dirs(id)
	if err != nil {
		return 0, err
	}
	return d.measureTree(ctx, data)
}

// ExportChanges writes the changes of the stopped sandbox id to its root
// file system to w as one OCI layer: an uncompressed tar stream of the upper
// layer of the root overlay (overlay.WriteLayer). It implements
// backend.ChangeExporter.
//
// It refuses a running sandbox. It holds the lock of the sandbox while it
// writes, so the sandbox cannot start during the export. With root, it
// reads the upper layer in this process, with the "trusted.overlay."
// attributes. With no root, "sandpit-vmm export" reads it in the outer user
// namespace, where it has the rights of root over the files of all the IDs
// of the sandbox, with the "user.overlay." attributes. The owners in the
// layer are guest IDs (userns.Plan.HostToGuest). The paths in
// ExportStats.Skipped are guest paths.
func (d *driver) ExportChanges(ctx context.Context, id string, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	if _, _, err := d.dirs(id); err != nil {
		return backend.ExportStats{}, err
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return backend.ExportStats{}, err
	}
	return d.exportChanges(ctx, id, o, w, plan)
}

// exportChanges is ExportChanges with the plan of the daemon user. A
// rootless plan uses sandpit-vmm, a root plan this process.
func (d *driver) exportChanges(ctx context.Context, id string, o backend.ExportOptions, w io.Writer, plan userns.Plan) (backend.ExportStats, error) {
	data, _, err := d.dirs(id)
	if err != nil {
		return backend.ExportStats{}, err
	}
	unlock := d.lock(id)
	defer unlock()
	if st, _ := d.status(id); st.State == backend.StateRunning {
		return backend.ExportStats{}, fmt.Errorf("sandbox %s is running; stop it before the export", id)
	}
	upper := filepath.Join(data, vmmconf.UpperDir)
	fi, err := os.Lstat(upper)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return backend.ExportStats{}, fmt.Errorf("sandbox %s has no disk", id)
	case err != nil:
		return backend.ExportStats{}, err
	case !fi.IsDir():
		return backend.ExportStats{}, fmt.Errorf("the disk of sandbox %s is not a folder", id)
	}
	lo := overlay.LayerOptions{
		Exclude:    o.Exclude,
		MapOwner:   plan.HostToGuest,
		UserXattr:  plan.Rootless,
		MaxBytes:   o.MaxBytes,
		MaxEntries: o.MaxEntries,
	}
	var st overlay.LayerStats
	if plan.Rootless {
		st, err = d.exportWithVMM(ctx, plan, upper, lo, w)
	} else {
		st, err = overlay.WriteLayer(ctx, upper, lo, w)
	}
	out := backend.ExportStats{Entries: st.Entries, Bytes: st.Bytes}
	for _, p := range st.Skipped {
		out.Skipped = append(out.Skipped, "/"+p)
	}
	return out, err
}

func (d *driver) UnpackLayers(ctx context.Context, layers []string, dst string) error {
	if len(layers) == 0 {
		return errors.New("no layers to unpack")
	}
	if !filepath.IsAbs(dst) || filepath.Clean(dst) != dst || dst == "/" {
		return fmt.Errorf("bad target folder %q", dst)
	}
	abs, err := absPaths(layers)
	if err != nil {
		return err
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return err
	}
	return d.unpack(ctx, plan, abs, dst)
}

// UnpackStack unpacks the layers of an image into several folders, each
// above the ones before it (Image.RootfsDirs). It implements
// templates.StackUnpacker.
func (d *driver) UnpackStack(ctx context.Context, folders []unpack.Folder, work string) error {
	folders = slices.Clone(folders)
	for i := range folders {
		abs, err := absPaths(folders[i].Layers)
		if err != nil {
			return err
		}
		folders[i].Layers = abs
	}
	plan, err := userns.NewPlan()
	if err != nil {
		return err
	}
	return d.unpackStack(ctx, plan, folders, work)
}

// StacksRootfs tells that Start accepts Image.RootfsDirs. It implements
// backend.RootfsStacker.
func (d *driver) StacksRootfs() bool { return true }

func absPaths(names []string) ([]string, error) {
	out := make([]string, len(names))
	for i, n := range names {
		a, err := filepath.Abs(n)
		if err != nil {
			return nil, err
		}
		out[i] = a
	}
	return out, nil
}
