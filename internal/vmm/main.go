package vmm

import (
	"fmt"
	"os"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/ownership"
	"github.com/itbm-labs/sandpit/internal/vmm/openvmm"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vz"
)

const usage = `usage: sandpit-vmm <command> [arguments]

The Sandpit daemon starts this program. Do not run it by hand.

Commands:
  gvisor --config <vmm.json>          run the helper of one gVisor sandbox
  krun --config <vmm.json>            run the helper of one libkrun microVM
  vz --config <vmm.json>              run the helper of one
                                      Virtualization.framework microVM
                                      (macOS)
  openvmm --config <vmm.json>         run the helper of one OpenVMM microVM
                                      (Windows)
  unpack --dst <dir> --plan <json> -- <layer>...
                                      unpack image layers with guest owners
  unpack-stack                        read a list of folders and layers as
                                      JSON on standard input, and unpack the
                                      layers into the folders, each above
                                      the ones before it
  rm -- <dir>...                      remove sandbox folders
  du -- <dir>                         print the bytes that a folder uses on
                                      the disk
  disk-copy --trees <json> [--live]   copy the folders of the disk of a gVisor
                                      sandbox; with --live, wait for a line on
                                      standard input before the last changes
  disk-place --staged <dir> --live <dir> [--old <dir>] -- <name>...
                                      put a copy of a disk in the place of the
                                      disk of a stopped gVisor sandbox
  give-back --root <uid> [--root-only] [--since <ns>] [--timeout <time>]
         [--dry-run] [--skip <path>]... -- <path>...
                                      give files of subordinate IDs back to
                                      the user (gVisor with no root)
  export --src <dir> --plan <json> [--userxattr] [--exclude <path>]...
         [--max-bytes <n>] [--max-entries <n>] [--stats-fd <n>]
                                      write the changes of a stopped gVisor
                                      sandbox as an image layer (tar) to
                                      standard output
  review-list --src <dir> --plan <json> [--no-hash]
                                      write the entries of the review
                                      overlay of a gVisor sandbox to
                                      standard output
  review-get --src <dir> --plan <json>
                                      read a JSON path list on standard
                                      input and write these entries of the
                                      review overlay of a gVisor sandbox as
                                      a tar stream to standard output
  review-refresh                      refresh the review overlay of a running
                                      gVisor sandbox for its helper
  shadow-keep                         keep the shadow files and folders of a
                                      running gVisor sandbox over their paths
                                      for its helper
  probe --dir <dir> [--rootless]      check namespaces, TAP and overlayfs
  probe --krun --dir <dir> --libkrun <file> --libkrunfw <file>
                                      check KVM, libkrun and the jail of the
                                      libkrun helper
  vz --probe --dir <dir> --kernel <file>
                                      check Virtualization.framework, the
                                      entitlement, a test VM and the
                                      Seatbelt profile (macOS)
  openvmm --probe --dir <dir> --kernel <file> --openvmm <file>
                                      check the Windows Hypervisor Platform,
                                      openvmm.exe, a test boot and the jail
                                      of the probe (Windows)
  connect --path <socket>             connect to a Unix socket and send the
                                      connection on file descriptor 4
`

// refreshCommand is the command of the refresher (refresh_linux.go).
const refreshCommand = "review-refresh"

// keepCommand is the command of the shadow keeper (shadow_linux.go).
const keepCommand = "shadow-keep"

func main(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "gvisor":
		return runGVisor(args[1:])
	case "krun":
		return runKrun(args[1:])
	case "vz":
		return vz.Main(args[1:])
	case "openvmm":
		return openvmm.Main(args[1:])
	case "unpack":
		return runUnpack(args[1:])
	case "unpack-stack":
		return runUnpackStack(args[1:])
	case "rm":
		return runRemove(args[1:])
	case "du":
		return runDiskUsage(args[1:])
	case "disk-copy":
		return runDiskCopy(args[1:])
	case "disk-place":
		return runDiskPlace(args[1:])
	case ownership.Command:
		return runGiveBack(args[1:])
	case "export":
		return runExport(args[1:])
	case "review-list":
		return runReviewList(args[1:])
	case "review-get":
		return runReviewGet(args[1:])
	case refreshCommand:
		return runReviewRefresh(args[1:])
	case keepCommand:
		return runShadowKeep(args[1:])
	case "probe":
		return runProbe(args[1:])
	case "connect":
		return runConnect(args[1:])
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "sandpit-vmm: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

// fail prints an error and returns the exit code: vmmconf.ExitDiskFull for
// a disk with no free space, else 1.
func fail(err error) int {
	fmt.Fprintln(os.Stderr, "sandpit-vmm:", err)
	if diskspace.IsFull(err) {
		return vmmconf.ExitDiskFull
	}
	return 1
}
