// Package ownership gives files of subordinate IDs back to the host user.
//
// On the gVisor backend with no root, a file that root makes in a sandbox has
// a subordinate ID of the user on the host (package userns). The user cannot
// change or delete it, and a folder of it with files stays also when the
// sandbox is gone. In the outer user namespace, where the subordinate IDs are
// mapped, the user has the rights of root over these files. So a short
// command of sandpit-vmm changes the owner there.
//
// The subordinate range belongs to the user and not to Sandpit: rootless
// Podman and Docker use it too, and a database in a container stops when its
// files get another owner. So the daemon gives back only files of guest root
// that are newer than the sandbox. For all other files, the user runs sandpit
// fix-ownership.
package ownership

import (
	"errors"
	"time"
)

// Command is the command of sandpit-vmm that does the work.
const Command = "give-back"

// ErrUnsupported tells that this host has no files of subordinate IDs: the
// system is not Linux, or the process has the rights of root.
var ErrUnsupported = errors.New("the files of a sandbox belong to your user on this system")

const (
	// maxSamples limits the paths of each list of a Report.
	maxSamples = 10
	// maxDepth limits the depth of the walk. Each level has an open folder.
	maxDepth = 512
)

// Options select the files.
type Options struct {
	// RootOnly selects only the files of guest root, which is the first
	// subordinate ID. The report counts the others in Other.
	RootOnly bool
	// Since selects only files that were made at this time or later. The zero
	// time selects all files.
	Since time.Time
	// Skip are absolute paths that the walk does not enter.
	Skip []string
	// DryRun changes nothing. The report counts the files in the same way.
	DryRun bool
	// Timeout ends the walk. The report then has Incomplete. Zero means no
	// limit.
	Timeout time.Duration
}

// Report is the result of a walk. The paths come from the sandbox, so they
// are untrusted.
type Report struct {
	// Given is the number of the files and folders that belong to the user
	// now, and Root the part of them that belonged to guest root.
	Given int `json:"given"`
	Root  int `json:"root"`
	// GivenPaths are some of them. A folder stands for all files under it.
	GivenPaths []string `json:"given_paths,omitempty"`
	// Other is the number of the files of other subordinate IDs that Options
	// did not select because of RootOnly.
	Other      int      `json:"other"`
	OtherPaths []string `json:"other_paths,omitempty"`
	// Failed is the number of the selected files whose owner did not change,
	// and Error the first error.
	Failed      int      `json:"failed"`
	FailedPaths []string `json:"failed_paths,omitempty"`
	Error       string   `json:"error,omitempty"`
	// Incomplete tells that the walk did not see all files.
	Incomplete bool `json:"incomplete,omitempty"`
}

// add adds the counts of o.
func (r *Report) add(o Report) {
	r.Given += o.Given
	r.Root += o.Root
	r.Other += o.Other
	r.Failed += o.Failed
	r.GivenPaths = samples(r.GivenPaths, o.GivenPaths...)
	r.OtherPaths = samples(r.OtherPaths, o.OtherPaths...)
	r.FailedPaths = samples(r.FailedPaths, o.FailedPaths...)
	if r.Error == "" {
		r.Error = o.Error
	}
	r.Incomplete = r.Incomplete || o.Incomplete
}

func samples(list []string, more ...string) []string {
	if n := maxSamples - len(list); n < len(more) {
		more = more[:max(n, 0)]
	}
	return append(list, more...)
}
