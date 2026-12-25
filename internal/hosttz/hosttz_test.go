package hosttz

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestName(t *testing.T) {
	zones := []string{"UTC", "Asia/Tokyo", "Europe/London", "America/Argentina/Buenos_Aires", "Etc/GMT+5", "Etc/UTC", "EST5EDT"}
	const none = "\x00"
	for _, tc := range []struct {
		name                     string
		goos, tz, link, zoneFile string
		want                     string
	}{
		{"debian", "linux", none, "/usr/share/zoneinfo/Europe/London", "Europe/London\n", "Europe/London"},
		{"relative link", "linux", none, "../usr/share/zoneinfo/America/Argentina/Buenos_Aires", none, "America/Argentina/Buenos_Aires"},
		{"macos", "darwin", none, "/var/db/timezone/zoneinfo/Asia/Tokyo", none, "Asia/Tokyo"},
		{"nixos", "linux", none, "/etc/zoneinfo/Asia/Tokyo", none, "Asia/Tokyo"},
		{"posix copy", "linux", none, "/usr/share/zoneinfo/posix/Asia/Tokyo", none, "Asia/Tokyo"},
		{"copied file", "linux", none, none, "Asia/Tokyo\n", "Asia/Tokyo"},
		{"copied file on macos", "darwin", none, none, "Asia/Tokyo\n", ""},
		{"link to another place", "linux", none, "/etc/my-zone", "Etc/UTC\n", "Etc/UTC"},
		{"no zone files", "linux", none, none, none, ""},
		{"tz wins", "linux", "Asia/Tokyo", "/usr/share/zoneinfo/Europe/London", "Europe/London\n", "Asia/Tokyo"},
		{"tz with a colon", "linux", ":Asia/Tokyo", none, none, "Asia/Tokyo"},
		{"tz path", "linux", ":/usr/share/zoneinfo/Etc/GMT+5", none, none, "Etc/GMT+5"},
		{"tz path of localtime", "linux", ":/etc/localtime", "/usr/share/zoneinfo/Europe/London", none, "Europe/London"},
		{"empty tz is utc", "linux", "", "/usr/share/zoneinfo/Europe/London", none, "UTC"},
		// The programs of the host use these rules, so the zone of
		// /etc/localtime is not correct for the sandbox.
		{"tz with rules", "linux", "EST5EDT4,M3.2.0,M11.1.0", "/usr/share/zoneinfo/Europe/London", none, ""},
		{"tz that is not known", "linux", "Mars/Olympus", "/usr/share/zoneinfo/Europe/London", none, ""},
		{"tz with control characters", "linux", "Asia/Tokyo\x1b[2J", none, none, ""},
		{"tz goes out of the folder", "linux", "../../etc/passwd", none, none, ""},
		{"windows", "windows", none, none, none, ""},
		{"windows with tz", "windows", "Asia/Tokyo", none, none, "Asia/Tokyo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := host{
				goos: tc.goos,
				lookupEnv: func(k string) (string, bool) {
					if k != "TZ" || tc.tz == none {
						return "", false
					}
					return tc.tz, true
				},
				readlink: func(p string) (string, error) {
					if p != "/etc/localtime" || tc.link == none {
						return "", errors.New("not a link")
					}
					return tc.link, nil
				},
				readFile: func(p string) ([]byte, error) {
					if p != "/etc/timezone" || tc.zoneFile == none {
						return nil, os.ErrNotExist
					}
					return []byte(tc.zoneFile), nil
				},
				known: func(n string) bool { return slices.Contains(zones, n) },
			}
			if got := h.name(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNameOfThisHost(t *testing.T) {
	t.Setenv("TZ", "UTC")
	if got := Name(); got != "UTC" {
		t.Fatalf("got %q for TZ=UTC", got)
	}
	os.Unsetenv("TZ")
	// The zone of the test computer is not known, but the name is valid.
	if got := Name(); got != "" && !validName(got) {
		t.Fatalf("got %q", got)
	}
}

func TestValidName(t *testing.T) {
	for _, bad := range []string{"", "/", "a//b", "/Asia/Tokyo", "Asia/", "..", "a/../b", "Local", "a b", "a\nb", strings.Repeat("a", maxName+1)} {
		if validName(bad) {
			t.Errorf("%q is valid", bad)
		}
	}
}
