package workspace

import (
	"strings"
	"testing"
)

func TestGuestPathFor(t *testing.T) {
	long := "/" + strings.Repeat("a", MaxGuestPath)
	tests := []struct {
		goos, host, want, err string
	}{
		{goos: "linux", host: "/home/me/src/app", want: "/home/me/src/app"},
		{goos: "linux", host: "/home/me/./src//app/", want: "/home/me/src/app"},
		{goos: "linux", host: "/home/me/src/../app", want: "/home/me/app"},
		{goos: "darwin", host: "/Users/me/src", want: "/Users/me/src"},
		{goos: "linux", host: "/", want: "/"},
		{goos: "linux", host: "src/app", err: "not absolute"},
		{goos: "linux", host: `C:\Users\me`, err: "not absolute"},
		{goos: "linux", host: "", err: "empty"},
		{goos: "linux", host: "/a\x00b", err: "NUL"},
		{goos: "linux", host: long, err: "longer than"},

		{goos: "windows", host: `C:\Users\me\src\app`, want: "/c/Users/me/src/app"},
		{goos: "windows", host: `d:\Work`, want: "/d/Work"},
		{goos: "windows", host: `C:/Users/me/src`, want: "/c/Users/me/src"},
		{goos: "windows", host: `C:\Users\me\.\src\\app\`, want: "/c/Users/me/src/app"},
		{goos: "windows", host: `C:\Users\me\..\you`, want: "/c/Users/you"},
		{goos: "windows", host: `C:\..\..\x`, want: "/c/x"},
		{goos: "windows", host: `C:\`, want: "/c"},
		{goos: "windows", host: `Z:\My Files\a b`, want: "/z/My Files/a b"},
		{goos: "windows", host: `\\server\share\src`, err: "network share"},
		{goos: "windows", host: `//server/share/src`, err: "network share"},
		{goos: "windows", host: `\\?\C:\Users\me`, err: "device path"},
		{goos: "windows", host: `\\.\C:\Users\me`, err: "device path"},
		{goos: "windows", host: `\Users\me`, err: "not an absolute path on a drive"},
		{goos: "windows", host: `C:Users\me`, err: "not an absolute path on a drive"},
		{goos: "windows", host: `C:`, err: "not an absolute path on a drive"},
		{goos: "windows", host: `1:\x`, err: "not an absolute path on a drive"},
		{goos: "windows", host: `/home/me`, err: "not an absolute path on a drive"},
		{goos: "windows", host: `C:\src\file.txt:stream`, err: "colon after the drive"},
		{goos: "windows", host: `C:\src\D:\x`, err: "colon after the drive"},
		{goos: "windows", host: "", err: "empty"},
		{goos: "windows", host: "C:\\a\x00", err: "NUL"},
		{goos: "windows", host: `C:\` + strings.Repeat("a", MaxGuestPath), err: "longer than"},
	}
	for _, tt := range tests {
		got, err := GuestPathFor(tt.goos, tt.host)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("GuestPathFor(%q, %q) = %q, %v; want an error with %q", tt.goos, tt.host, got, err, tt.err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("GuestPathFor(%q, %q) = %q, %v; want %q", tt.goos, tt.host, got, err, tt.want)
		}
	}
}

// TestGuestPathForResult checks that each guest path is a clean absolute
// slash path with no colon, so that the guest and the sandbox checks accept
// it.
func TestGuestPathForResult(t *testing.T) {
	for _, host := range []string{`C:\a`, `c:\a\b\..\c`, `E:\x y\z`, `C:\`} {
		g, err := GuestPathFor("windows", host)
		if err != nil {
			t.Fatalf("GuestPathFor(%q): %v", host, err)
		}
		if !strings.HasPrefix(g, "/") || strings.ContainsAny(g, `\:`) || strings.Contains(g, "//") {
			t.Errorf("GuestPathFor(%q) = %q; want a clean slash path", host, g)
		}
	}
}
