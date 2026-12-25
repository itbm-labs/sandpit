// Package gvisor is the gVisor backend for Linux hosts with no KVM, for
// example CI runners and cloud VMs with no nested virtualisation.
//
// The isolation boundary is gVisor, a user-space kernel that receives the
// system calls of the sandbox, with the systrap platform. Each sandbox has a
// jailed helper (sandpit-vmm) in a private network namespace with a TAP
// device, and the helper runs the user-space network stack that sends all
// guest traffic to the gateway in the daemon. The workspace is a bind mount
// at the same absolute path as on the host. The host-to-guest channel is a
// Unix socket.
//
// In review mode, the helper mounts an overlay on the host: the workspace
// is the lower layer, and <data>/review/upper is the upper layer. The guest
// sees the merged view at the workspace path, and the host workspace does
// not change. The driver reads the upper layer on the host, also while the
// sandbox runs (backend.LiveReviewReader); see review_linux.go.
//
// The daemon runs as the user. With no root, it makes a user namespace and a
// network namespace, as rootlesskit does. This needs the newuidmap and
// newgidmap helpers and a subordinate ID range of the user.
//
// Docker inside the sandbox works with extra runsc settings, so the backend
// marks the "docker" feature as limited. The netstack of gVisor has no full
// netfilter. Thus the driver gives dockerd the flags --iptables=false,
// --ip6tables=false and --mtu, and it asks the guest agent for a source NAT
// rule and the legacy iptables programs (Config.DockerSNAT and
// Config.DockerLegacyIPTables).
//
// The disk of a sandbox is the upper layer of an overlay over the template
// root file system. For a template save, the driver writes the upper layer
// of a stopped sandbox as one image layer (backend.ChangeExporter). With no
// root, "sandpit-vmm export" reads it in the outer user namespace.
package gvisor

import (
	"log/slog"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// Name is the backend name.
const Name = "gvisor"

// Options configure the driver.
type Options struct {
	Paths paths.Paths
	// Settings returns the current settings (runsc path, platform, flags).
	Settings func() config.Settings
	// VMMPath is the sandpit-vmm binary. Empty means the binary next to the
	// running executable, then PATH, then /usr/lib/sandpit/sandpit-vmm.
	VMMPath string
	// InitPath is the static sandpit-init binary for the guest. Empty means
	// the same search as VMMPath.
	InitPath string
	// Logger gets the warnings of the driver. Nil means no log.
	Logger *slog.Logger
	// Backend is the backend name that the helper of each sandbox sends
	// in its hello. Empty means no name, as for the built-in driver. A
	// driver plug-in that serves this driver sets its plug-in name.
	Backend string
}

// New returns the gVisor driver.
func New(opts Options) (backend.Driver, error) { return newDriver(opts) }
