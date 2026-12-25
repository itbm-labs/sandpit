package vmm

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/opencontainers/runtime-spec/specs-go"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Guest paths.
const (
	guestInitPath   = guestproto.GuestDir + "/bin/sandpit-init"
	guestDockerDir  = "/var/lib/docker"
	defaultPath     = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	cpuPeriod       = 100000
	nofileLimit     = 1 << 20
	defaultShmBytes = "size=268435456" // 256 MiB for /dev/shm
	// sshAgentDirBytes is the size of the tmpfs at
	// guestproto.SSHAgentSocketDir. The folder holds only the socket.
	sshAgentDirBytes = "size=64k"
	// browserDirBytes is the size of the tmpfs at
	// guestproto.BrowserSocketDir. The folder holds only the socket of the
	// BROWSER shim and the link of the shim.
	browserDirBytes = "size=64k"
	// reviewDirBytes is the size of the tmpfs at guestproto.ReviewDir. The
	// folder holds only the mount point of the view of the upper layer.
	reviewDirBytes = "size=64k"
	// kitDirBytes is the size of the tmpfs at guestproto.KitDir. The
	// folder holds the rendered credential files and the scratch files of
	// the kit hooks.
	kitDirBytes = "size=64m"
	// agentConnsFD is the file descriptor of runsc, and then of
	// sandpit-init, that gives the connections to the guest agent (see
	// agentConns).
	agentConnsFD = 3
)

// allCaps is the capability set of the guest init. The guest is root in its
// own gVisor kernel, and the agent gets root with sudo, so the guest gets
// all capabilities; gVisor implements them inside the sandbox.
var allCaps = []string{
	"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_DAC_READ_SEARCH", "CAP_FOWNER", "CAP_FSETID",
	"CAP_KILL", "CAP_SETGID", "CAP_SETUID", "CAP_SETPCAP", "CAP_LINUX_IMMUTABLE",
	"CAP_NET_BIND_SERVICE", "CAP_NET_BROADCAST", "CAP_NET_ADMIN", "CAP_NET_RAW",
	"CAP_IPC_LOCK", "CAP_IPC_OWNER", "CAP_SYS_MODULE", "CAP_SYS_RAWIO", "CAP_SYS_CHROOT",
	"CAP_SYS_PTRACE", "CAP_SYS_PACCT", "CAP_SYS_ADMIN", "CAP_SYS_BOOT", "CAP_SYS_NICE",
	"CAP_SYS_RESOURCE", "CAP_SYS_TIME", "CAP_SYS_TTY_CONFIG", "CAP_MKNOD", "CAP_LEASE",
	"CAP_AUDIT_WRITE", "CAP_AUDIT_CONTROL", "CAP_SETFCAP", "CAP_MAC_OVERRIDE",
	"CAP_MAC_ADMIN", "CAP_SYSLOG", "CAP_WAKE_ALARM", "CAP_BLOCK_SUSPEND", "CAP_AUDIT_READ",
	"CAP_PERFMON", "CAP_BPF", "CAP_CHECKPOINT_RESTORE",
}

// buildSpec makes the OCI spec of the guest. netnsPath is the network
// namespace with the TAP device (/proc/<helper pid>/ns/net).
func buildSpec(c *vmmconf.Config, netnsPath string) *specs.Spec {
	env := append([]string(nil), c.Env...)
	if !hasEnv(env, "PATH") {
		env = append(env, defaultPath)
	}
	caps := append([]string(nil), allCaps...)
	s := &specs.Spec{
		Version: specs.Version,
		Process: &specs.Process{
			Terminal: false,
			User:     specs.User{UID: 0, GID: 0},
			Args:     []string{guestInitPath, "-" + guestproto.ConnsFDFlag + "=" + strconv.Itoa(agentConnsFD)},
			Env:      env,
			Cwd:      "/",
			Capabilities: &specs.LinuxCapabilities{
				Bounding: caps, Effective: caps, Permitted: caps,
			},
			Rlimits: []specs.POSIXRlimit{{Type: "RLIMIT_NOFILE", Hard: nofileLimit, Soft: nofileLimit}},
		},
		Root:     &specs.Root{Path: c.Path(vmmconf.RootfsDir), Readonly: false},
		Hostname: c.Hostname,
		Mounts:   buildMounts(c),
		Linux: &specs.Linux{
			Namespaces: []specs.LinuxNamespace{
				{Type: specs.PIDNamespace},
				{Type: specs.IPCNamespace},
				{Type: specs.UTSNamespace},
				{Type: specs.MountNamespace},
				{Type: specs.NetworkNamespace, Path: netnsPath},
			},
			Resources: buildResources(c),
		},
	}
	if c.Plan.Rootless {
		uid, gid := c.Plan.InnerMappings()
		s.Linux.Namespaces = append(s.Linux.Namespaces, specs.LinuxNamespace{Type: specs.UserNamespace})
		s.Linux.UIDMappings = uid
		s.Linux.GIDMappings = gid
	} else if !c.NoCgroups {
		// With root, runsc applies the limits in this cgroup.
		s.Linux.CgroupsPath = "/sandpit/" + c.SandboxID
	}
	return s
}

func hasEnv(env []string, key string) bool {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return true
		}
	}
	return false
}

func buildResources(c *vmmconf.Config) *specs.LinuxResources {
	r := &specs.LinuxResources{Pids: &specs.LinuxPids{Limit: ptr(int64(vmmconf.PidsLimit))}}
	if c.Resources.MemoryBytes > 0 {
		r.Memory = &specs.LinuxMemory{Limit: ptr(c.Resources.MemoryBytes)}
	}
	if c.Resources.CPUs > 0 {
		r.CPU = &specs.LinuxCPU{Quota: ptr(int64(c.Resources.CPUs) * cpuPeriod), Period: ptr(uint64(cpuPeriod))}
	}
	return r
}

func ptr[T any](v T) *T { return &v }

func bind(src, dst string, ro bool) specs.Mount {
	opt := "rw"
	if ro {
		opt = "ro"
	}
	return specs.Mount{Destination: dst, Type: "bind", Source: src, Options: []string{"rbind", opt}}
}

func buildMounts(c *vmmconf.Config) []specs.Mount {
	cgroupMode := "ro"
	if c.Docker {
		cgroupMode = "rw"
	}
	ms := []specs.Mount{
		{Destination: "/proc", Type: "proc", Source: "proc"},
		{Destination: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "strictatime", "mode=755", "size=65536k"}},
		{Destination: "/dev/pts", Type: "devpts", Source: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
		{Destination: "/dev/shm", Type: "tmpfs", Source: "shm", Options: []string{"nosuid", "noexec", "nodev", "mode=1777", defaultShmBytes}},
		{Destination: "/dev/mqueue", Type: "mqueue", Source: "mqueue", Options: []string{"nosuid", "noexec", "nodev"}},
		{Destination: "/sys", Type: "sysfs", Source: "sysfs", Options: []string{"nosuid", "noexec", "nodev", "ro"}},
		{Destination: "/sys/fs/cgroup", Type: "cgroup", Source: "cgroup", Options: []string{"nosuid", "noexec", "nodev", "relatime", cgroupMode}},
	}
	files := c.DataPath(vmmconf.GuestFilesDir)
	ms = append(ms,
		bind(files, guestproto.GuestDir, true),
		bind(c.InitPath, guestInitPath, true),
		// The SSH agent socket of the guest goes on a small tmpfs, so that
		// the folder is new at each start. The guest agent sets the mode
		// and the owner of the folder. The mount is there also with no
		// SSH agent forwarding, because vmm.json does not tell the
		// forwarding.
		specs.Mount{Destination: guestproto.SSHAgentSocketDir, Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=700", sshAgentDirBytes}},
		// The socket of the BROWSER shim also goes on a small tmpfs, for
		// the same reason. The shim is a symbolic link to
		// sandpit-init in GuestDir, so noexec does not stop it. The
		// folder stays empty while the BROWSER shim is off.
		specs.Mount{Destination: guestproto.BrowserSocketDir, Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=755", browserDirBytes}},
		// The kit folder is a tmpfs of gVisor with mode 700, so that only
		// guest root can open it and its files never go to the host. As
		// the /run tmpfs of a microVM, it is not noexec. It stays empty
		// while the sandbox has no kit.
		specs.Mount{Destination: guestproto.KitDir, Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "mode=700", kitDirBytes}},
		bind(filepath.Join(files, vmmconf.ResolvConfFile), "/etc/resolv.conf", true),
		bind(filepath.Join(files, vmmconf.HostsFile), "/etc/hosts", true),
	)
	if r := c.Review; r != nil {
		// The review overlay. guestproto.ReviewDir is a small tmpfs of
		// gVisor with mode 700, so that only guest root can see the
		// upper layer: the guest agent reads it there, read-only. The
		// merged view takes the place of the workspace mount, before
		// the extra mounts and the shadow folders. With dcache=0, runsc
		// keeps no file of the merged view that no guest program uses.
		// Such a file would hold its name in the overlay of the host, and
		// the refresh could not drop it (see refresh_linux.go).
		merged := bind(c.Path(vmmconf.ReviewDir), r.Target, false)
		merged.Options = append(merged.Options, "dcache=0")
		ms = append(ms,
			specs.Mount{Destination: guestproto.ReviewDir, Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=700", reviewDirBytes}},
			bind(c.DataPath(filepath.Join(vmmconf.ReviewDir, vmmconf.UpperDir)), guestproto.ReviewUpperDir, true),
			merged,
		)
	}
	for i, m := range c.Mounts {
		src := m.Source
		if st := c.StagePath(i); st != "" {
			// The shadows are on the stage, and a shadow that the keeper
			// mounts there later also comes to this mount.
			src = st
		}
		ms = append(ms, bind(src, m.Destination, m.ReadOnly))
	}
	// The shadows come after the workspace, so that they cover it. They are
	// also on the stage. But only a mount of runsc makes gVisor refuse to
	// rename another file over the path, or to delete it: this would change
	// the file of the host.
	for _, s := range c.Shadows {
		ms = append(ms, bind(s.HostDir, s.GuestPath, false))
	}
	if c.Docker {
		ms = append(ms, bind(c.DataPath(vmmconf.DockerDir), guestDockerDir, false))
	}
	return ms
}

// runscArgs returns the runsc arguments to run the bundle.
func runscArgs(c *vmmconf.Config) []string {
	platform := c.Runsc.Platform
	if platform == "" {
		platform = "systrap"
	}
	args := []string{
		"--root=" + c.Path(vmmconf.RunscDir),
		"--platform=" + platform,
		"--network=sandbox",
		// The Unix sockets of the guest stay in the memory of gVisor.
		// Package connpass tells why --host-uds=create is not good.
		"--host-uds=none",
		"--overlay2=none",
		// The agent user has sudo (see the base template), so setuid
		// programs must work in the guest. gVisor applies the setuid bit
		// itself, so it changes IDs only in the guest, not on the host.
		"--allow-suid",
	}
	if c.Plan.Rootless || c.NoCgroups {
		args = append(args, "--ignore-cgroups")
	}
	if c.Docker {
		// dockerd needs raw and packet sockets for its bridge networks.
		// With a cgroup v2 file system in the guest, dockerd and
		// containerd do not use the deprecated cgroup v1 code, and the
		// OOM monitor of containerd works. The flag changes only the
		// guest view: runsc still uses the cgroups of the host, or none.
		args = append(args, "--net-raw", "--allow-packet-socket-write", "--in-sandbox-cgroup=v2")
	}
	args = append(args, c.Runsc.ExtraFlags...)
	fd := strconv.Itoa(agentConnsFD)
	return append(args, "run", "--pass-fd="+fd+":"+fd, "--bundle", c.Path(vmmconf.BundleDir), c.SandboxID)
}
