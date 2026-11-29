package vz

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The Seatbelt profile of the helper. Seatbelt is the sandbox of macOS
// (sandbox_init). The profile is a text in the sandbox profile language
// (SBPL). In SBPL, the last rule that matches an operation wins. So the
// profile starts with "allow default", then it refuses the operations
// that the helper does not need, and then it allows the exceptions.
//
// The helper applies the profile after the VM started. The VMM runs in a
// process of Virtualization.framework, with its own sandbox, so the
// profile does not change the disks and shares of the guest. The profile
// limits what a helper that a guest took over (for example through the
// network stack) can do on the host:
//
//   - no IP network: the helper uses only Unix sockets;
//   - no new processes, no launchd jobs, no applications through
//     LaunchServices, no Apple events, and no signals to other processes;
//   - writes only in the runtime folder of the sandbox and to /dev/null;
//   - in /Users and /Volumes, reads only in the folders of the sandbox.

// profileSpec are the paths of a Seatbelt profile. All paths are absolute
// real paths (see realPath).
type profileSpec struct {
	// WriteDirs are the folders in which the helper can write.
	WriteDirs []string
	// DenyReadDirs are the folders in which the helper cannot read files,
	// apart from ReadDirs and ReadFiles.
	DenyReadDirs []string
	// ReadDirs and ReadFiles are the folders and files that the helper
	// can read in DenyReadDirs.
	ReadDirs  []string
	ReadFiles []string
}

// denyReadDirs are the folders of user files on macOS: the home folders
// and the other volumes.
var denyReadDirs = []string{"/Users", "/Volumes"}

// maxProfilePath limits a path in the profile.
const maxProfilePath = 4096

// seatbeltProfile returns the SBPL text of s. Each path must be absolute
// and clean, and it must not have control characters.
func seatbeltProfile(s profileSpec) (string, error) {
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	// No new processes. The VMM process of Virtualization.framework
	// already runs: launchd started it for the VM.
	b.WriteString("(deny process-exec*)\n")
	b.WriteString("(deny process-fork)\n")
	// No programs through other processes either: launchd starts a job
	// (job-creation), LaunchServices opens an application (lsopen), and an
	// Apple event can tell an application to run a command. These
	// programs run outside the profile of the helper.
	b.WriteString("(deny job-creation)\n")
	b.WriteString("(deny lsopen)\n")
	b.WriteString("(deny appleevent-send)\n")
	// Signals only to the helper itself. The Go runtime signals its own
	// threads.
	b.WriteString("(deny signal)\n")
	b.WriteString("(allow signal (target self))\n")
	// No network but Unix sockets: helper.sock, the agent socket, the
	// socket pair of the network card and the vsock connections.
	b.WriteString("(deny network*)\n")
	b.WriteString("(allow network* (local unix-socket))\n")
	b.WriteString("(allow network* (remote unix-socket))\n")
	// Writes only in the runtime folder.
	b.WriteString("(deny file-write*)\n")
	allowWrite := []string{`(literal "/dev/null")`}
	for _, d := range s.WriteDirs {
		q, err := sbplPath(d)
		if err != nil {
			return "", err
		}
		allowWrite = append(allowWrite, "(subpath "+q+")")
	}
	b.WriteString("(allow file-write* " + strings.Join(allowWrite, " ") + ")\n")
	// No reads of user files out of the folders of the sandbox.
	if len(s.DenyReadDirs) > 0 {
		var deny []string
		for _, d := range s.DenyReadDirs {
			q, err := sbplPath(d)
			if err != nil {
				return "", err
			}
			deny = append(deny, "(subpath "+q+")")
		}
		b.WriteString("(deny file-read-data " + strings.Join(deny, " ") + ")\n")
		var allow []string
		for _, d := range s.ReadDirs {
			q, err := sbplPath(d)
			if err != nil {
				return "", err
			}
			allow = append(allow, "(subpath "+q+")")
		}
		for _, f := range s.ReadFiles {
			q, err := sbplPath(f)
			if err != nil {
				return "", err
			}
			allow = append(allow, "(literal "+q+")")
		}
		if len(allow) > 0 {
			b.WriteString("(allow file-read-data " + strings.Join(allow, " ") + ")\n")
		}
	}
	return b.String(), nil
}

// sbplPath returns p as an SBPL string. The SBPL string escapes are a
// backslash before a backslash and before a double quote. The path must
// not have other special characters: sbplPath refuses control characters
// and bad UTF-8.
func sbplPath(p string) (string, error) {
	switch {
	case p == "":
		return "", errors.New("the Seatbelt profile has an empty path")
	case len(p) > maxProfilePath:
		return "", fmt.Errorf("the Seatbelt profile has a path of more than %d bytes", maxProfilePath)
	case !utf8.ValidString(p):
		return "", fmt.Errorf("the path %q for the Seatbelt profile is not valid UTF-8", p)
	case !filepath.IsAbs(p) || filepath.Clean(p) != p:
		return "", fmt.Errorf("the path %q for the Seatbelt profile is not an absolute clean path", p)
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("the path %q for the Seatbelt profile has a control character", p)
		}
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(p) + `"`, nil
}

// realPath returns the real path of p: Seatbelt compares the paths after
// the kernel resolved the symbolic links, for example /var to
// /private/var. When p does not exist, realPath resolves its folder and
// adds the last name.
func realPath(p string) (string, error) {
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(p)), nil
}

// realPaths returns the real path of each path, with no duplicates and no
// empty paths.
func realPaths(paths ...string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" {
			continue
		}
		real, err := realPath(p)
		if err != nil {
			return nil, fmt.Errorf("the path %s for the Seatbelt profile: %w", p, err)
		}
		if !seen[real] {
			seen[real] = true
			out = append(out, real)
		}
	}
	return out, nil
}
