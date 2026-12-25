package services

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/recent"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

const (
	// maxHostPath is the longest host path in bytes that a page can give.
	maxHostPath = 4096
	// folderTime is the longest time of a look at the folders. A folder on
	// a server that does not answer can block for a long time.
	folderTime = 3 * time.Second
	// maxRepoDepth is the most folders that repoOf looks at.
	maxRepoDepth = 64
)

// FolderState tells if a new sandbox can use a folder.
type FolderState string

// The states of a folder.
const (
	FolderOK FolderState = "ok"
	// FolderMissing: the folder does not exist.
	FolderMissing FolderState = "missing"
	// FolderFile: the path is not a folder.
	FolderFile FolderState = "file"
	// FolderUnreadable: the app cannot read the folder.
	FolderUnreadable FolderState = "unreadable"
	// FolderUnknown: the folder is on another computer, or did not answer
	// in time.
	FolderUnknown FolderState = "unknown"
)

// Folder is what the app knows about a folder for a new sandbox.
type Folder struct {
	// Path is the absolute path of the folder, with the home folder in
	// place of "~".
	Path  string      `json:"path"`
	State FolderState `json:"state"`
	// Repo is the top folder of the Git repository that has the folder. It
	// is empty when the folder is in no repository.
	Repo string `json:"repo,omitempty"`
	// Home tells that the path is the home folder of the user.
	Home bool `json:"home"`
}

// Computer describes the computer of the daemon, for the New sandbox dialog.
type Computer struct {
	// Remote tells that the daemon runs on another computer. The host paths
	// are then paths of that computer.
	Remote bool `json:"remote"`
	// Host is the value of --host of the CLI for this daemon, or empty for
	// the local daemon.
	Host string `json:"host"`
	// CPUs is the number of CPUs of the computer, or 0 for another computer.
	CPUs int `json:"cpus"`
}

// Computer returns what the app knows about the computer of the daemon.
func (s *AppService) Computer(context.Context) Computer {
	c := Computer{Remote: s.d.Client.Remote(), Host: s.d.Host}
	if !c.Remote {
		c.CPUs = s.d.NumCPU
		if c.CPUs <= 0 {
			c.CPUs = runtime.NumCPU()
		}
	}
	return c
}

// CheckFolder looks at a folder that the user typed: "~" can stand for the
// home folder. It returns an error only for a path that no sandbox can use,
// for example a relative path. The state tells every other problem, because
// the daemon has the last word.
func (s *AppService) CheckFolder(ctx context.Context, path string) (*Folder, error) {
	p, err := s.d.hostPath("folder", path)
	if err != nil {
		return nil, err
	}
	if s.d.Client.Remote() {
		return &Folder{Path: p, State: FolderUnknown}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, folderTime)
	defer cancel()
	ch := make(chan *Folder, 1)
	go func() { ch <- lookAtFolder(p) }()
	select {
	case f := <-ch:
		return f, nil
	case <-ctx.Done():
		return &Folder{Path: p, State: FolderUnknown}, nil
	}
}

func lookAtFolder(p string) *Folder {
	f := &Folder{Path: p, State: folderState(p)}
	if f.State != FolderOK {
		return f
	}
	f.Repo = repoOf(p)
	if home, err := os.UserHomeDir(); err == nil {
		if a, err := os.Stat(home); err == nil {
			if b, err := os.Stat(p); err == nil {
				f.Home = os.SameFile(a, b)
			}
		}
	}
	return f
}

func folderState(p string) FolderState {
	fi, err := os.Stat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return FolderMissing
	case err != nil:
		return FolderUnreadable
	case !fi.IsDir():
		return FolderFile
	}
	return FolderOK
}

// repoOf returns the nearest folder that has ".git", from p to the root, or
// "". The daemon examines the repository; this is only for a hint.
func repoOf(p string) string {
	for range maxRepoDepth {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return p
		}
		up := filepath.Dir(p)
		if up == p {
			return ""
		}
		p = up
	}
	return ""
}

// RecentFolders returns folders for a new sandbox: the folders of the last
// new sandboxes of this app, and then the folders of the sandboxes of the
// daemon, the newest first. It returns only folders that exist.
func (s *AppService) RecentFolders(ctx context.Context) ([]string, error) {
	remote := s.d.Client.Remote()
	var all []string
	if !remote {
		// A broken file must not hide the folders of the sandboxes.
		all, _ = s.d.Recent.List()
	}
	// The daemon can be off. The list of the app is still of use.
	if list, err := s.d.Client.ListSandboxes(ctx, nil); err == nil {
		slices.SortStableFunc(list, func(a, b api.Sandbox) int { return b.CreatedAt.Compare(a.CreatedAt) })
		for _, sb := range list {
			p := str(sb.Workspace)
			if p == "" && sb.Clone != nil {
				p = sb.Clone.Source
			}
			if p != "" && len(p) <= maxHostPath && !hasControl(p) {
				all = append(all, p)
			}
		}
	}
	out := []string{}
	if remote {
		for _, p := range all {
			if len(out) < recent.Max && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, folderTime)
	defer cancel()
	ch := make(chan string)
	go func() {
		defer close(ch)
		for _, p := range all {
			if folderState(p) != FolderOK {
				continue
			}
			select {
			case ch <- p:
			case <-ctx.Done():
				return
			}
		}
	}()
	for len(out) < recent.Max {
		select {
		case p, ok := <-ch:
			if !ok {
				return out, nil
			}
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		case <-ctx.Done():
			return out, nil
		}
	}
	return out, nil
}

// hostPath returns the absolute path of a host path that the user typed.
// what names the path in an error, for example "workspace folder". A path
// that starts with "~" is in the home folder. The daemon refuses a relative
// path, and a shell is not there to replace "~".
func (d *Deps) hostPath(what, p string) (string, error) {
	if p == "" {
		return "", invalidf("the %s is empty", what)
	}
	if len(p) > maxHostPath || hasControl(p) {
		return "", invalidf("the %s is not valid", what)
	}
	remote := d.Client.Remote()
	if rest, ok := homePath(p); ok {
		if remote {
			return "", &Error{Code: CodeInvalid, Message: "the daemon is on another computer, so the " + what + " cannot start with ~",
				Hint: "Give the absolute path on the computer of the daemon."}
		}
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", &Error{Code: CodeInvalid, Message: "the app does not know your home folder", Hint: "Give the absolute path."}
		}
		return filepath.Join(home, rest), nil
	}
	if remote {
		if !strings.HasPrefix(p, "/") {
			return "", &Error{Code: CodeInvalid, Message: "the " + what + " " + quoteText(p) + " is not an absolute path",
				Hint: "Give the absolute path on the computer of the daemon, for example /srv/project."}
		}
		return p, nil
	}
	if !filepath.IsAbs(p) {
		hint := "Start the path with / or ~/."
		if runtime.GOOS == "windows" {
			hint = `Start the path with a drive, for example C:\, or with ~\.`
		}
		return "", &Error{Code: CodeInvalid, Message: "the " + what + " " + quoteText(p) + " is not an absolute path", Hint: hint}
	}
	return filepath.Clean(p), nil
}

// homePath returns the part of p after "~", when p is in the home folder.
func homePath(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "~")
	if !ok || rest != "" && rest[0] != '/' && (runtime.GOOS != "windows" || rest[0] != '\\') {
		return "", false
	}
	return rest, true
}

// expandCreate returns req with absolute host paths: the workspace, the
// sources of the mounts and the SSH keys that are a path in the home folder.
// A mount with no destination gets the path of its source, as in the CLI.
func (d *Deps) expandCreate(req api.SandboxCreate) (api.SandboxCreate, error) {
	if p := str(req.Workspace); p != "" {
		abs, err := d.hostPath("workspace folder", p)
		if err != nil {
			return req, err
		}
		req.Workspace = &abs
	}
	if req.Mounts != nil {
		mounts := slices.Clone(*req.Mounts)
		for i := range mounts {
			m := &mounts[i]
			abs, err := d.hostPath("folder of a mount", m.Source)
			if err != nil {
				return req, err
			}
			m.Source = abs
			if m.Destination != "" {
				continue
			}
			goos := runtime.GOOS
			if d.Client.Remote() {
				goos = "linux"
			}
			if m.Destination, err = workspace.GuestPathFor(goos, abs); err != nil {
				return req, &Error{Code: CodeInvalid, Message: "the mount of " + quoteText(abs) + " has no place in the sandbox",
					Hint: "Give the path in the sandbox."}
			}
		}
		req.Mounts = &mounts
	}
	if req.SshAgent != nil && req.SshAgent.Keys != nil {
		ssh, keys := *req.SshAgent, slices.Clone(*req.SshAgent.Keys)
		for i, k := range keys {
			if _, ok := homePath(k); !ok {
				continue
			}
			abs, err := d.hostPath("SSH key", k)
			if err != nil {
				return req, err
			}
			keys[i] = abs
		}
		ssh.Keys = &keys
		req.SshAgent = &ssh
	}
	return req, nil
}
