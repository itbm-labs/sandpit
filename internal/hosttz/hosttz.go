// Package hosttz finds the name of the time zone of the host, for example
// "Europe/London".
//
// The package time knows the rules of the local zone, but not its name: the
// name of time.Local is "Local". A sandbox needs the name, because its image
// has its own zone data.
package hosttz

import (
	"io"
	"os"
	"runtime"
	"strings"
	"time"
)

// maxName is the longest name that Name returns. The longest name of the
// IANA database has 32 characters.
const maxName = 64

// host has the parts of the host that Name reads.
type host struct {
	goos      string
	lookupEnv func(string) (string, bool)
	readlink  func(string) (string, error)
	readFile  func(string) ([]byte, error)
	// known tells if the host has the rules of a zone.
	known func(string) bool
}

// Name returns the name of the time zone of the host in the IANA database,
// or "" when it is not known. It reads the host each time, because the user
// can change the zone while the daemon runs:
//
//  1. The variable TZ of this process, when it is set. A value that is not
//     the name of a zone, for example "EST5EDT4,M3.2.0,M11.1.0", gives "".
//  2. The link /etc/localtime on Linux and macOS, and then the file
//     /etc/timezone on Linux, for a host where /etc/localtime is a copy.
//
// On Windows, only TZ gives a name: Windows has its own names of the zones,
// and Go does not export a table for them.
func Name() string {
	return host{
		goos:      runtime.GOOS,
		lookupEnv: os.LookupEnv,
		readlink:  os.Readlink,
		readFile:  readSmall,
		known: func(name string) bool {
			// Windows has no zone database that Go can read.
			_, err := time.LoadLocation(name)
			return err == nil || runtime.GOOS == "windows"
		},
	}.name()
}

func (h host) name() string {
	if tz, ok := h.lookupEnv("TZ"); ok {
		return h.fromTZ(tz)
	}
	if h.goos == "windows" {
		return ""
	}
	if link, err := h.readlink("/etc/localtime"); err == nil {
		if name := h.check(zoneOfPath(link)); name != "" {
			return name
		}
	}
	if h.goos == "linux" {
		if b, err := h.readFile("/etc/timezone"); err == nil {
			line, _, _ := strings.Cut(string(b), "\n")
			return h.check(strings.TrimSpace(line))
		}
	}
	return ""
}

// fromTZ reads the value of TZ as the C library does: an optional ":", and
// then the name of a zone or the path of its file. An empty value is UTC.
func (h host) fromTZ(tz string) string {
	tz = strings.TrimPrefix(tz, ":")
	if tz == "" {
		return "UTC"
	}
	if strings.HasPrefix(tz, "/") {
		if tz == "/etc/localtime" {
			link, err := h.readlink(tz)
			if err != nil {
				return ""
			}
			tz = link
		}
		return h.check(zoneOfPath(tz))
	}
	return h.check(tz)
}

// zoneOfPath returns the name of the zone of a file in a zone database: the
// part after the last "zoneinfo" folder. The names of these folders are not
// the same on each system, for example /usr/share/zoneinfo on Linux,
// /var/db/timezone/zoneinfo on macOS and /etc/zoneinfo on NixOS. The folders
// "posix" and "right" have a second copy of the zones.
func zoneOfPath(path string) string {
	const dir = "/zoneinfo/"
	i := strings.LastIndex(path, dir)
	if i < 0 {
		return ""
	}
	name := path[i+len(dir):]
	for _, p := range []string{"posix/", "right/"} {
		name = strings.TrimPrefix(name, p)
	}
	return name
}

// check returns name when it is the name of a zone, else "".
func (h host) check(name string) string {
	if !validName(name) || !h.known(name) {
		return ""
	}
	return name
}

// validName tells if name can be the name of a zone: parts of letters,
// digits, "_", "+" and "-", with "/" between them. "Local" is a name of Go,
// not of the database.
func validName(name string) bool {
	if len(name) > maxName || name == "Local" {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" {
			return false
		}
		for i := 0; i < len(part); i++ {
			c := part[i]
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			case c == '_', c == '+', c == '-':
			default:
				return false
			}
		}
	}
	return true
}

// readSmall reads the start of a file.
func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1024))
}
