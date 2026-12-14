//go:build linux

package agent

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestResolveImageUser checks the rules that find the image user of an
// sbx@1 kit in /etc/passwd and /etc/group.
func TestResolveImageUser(t *testing.T) {
	passwd := strings.Join([]string{
		"# a comment line",
		"root:x:0:0:root:/root:/bin/bash",
		"sbx:x:1234:1234:kit user:/home/sbx:/bin/bash",
		"noshell:x:1300:1300::/home/noshell:",
		"1000:x:2000:2000:a user with a numeric name:/home/num:/bin/sh",
		"other:x:1000:1000::/home/other:/bin/sh",
		"relhome:x:1400:1400::home/rel:/bin/sh",
		"short:x:1500:1500:/home/short:/bin/sh",
		":x:1600:1600::/home/empty:/bin/sh",
		"baduid:x:12a:1700::/home/bad:/bin/sh",
		"biguid:x:4294967295:1800::/home/big:/bin/sh",
		"dup:x:1900:1900::/home/dup1:/bin/sh",
		"dup:x:1901:1901::/home/dup2:/bin/sh",
		"crlf:x:1950:1950::/home/crlf:/bin/sh\r",
	}, "\n")
	group := strings.Join([]string{
		"# a comment line",
		"root:x:0:",
		"sbx:x:1234:",
		"tools:x:3000:sbx,other",
		"wheel:x:3001:other",
		"more:x:3002:sbx",
		"again:x:1234:sbx",
		"broken:x:30x3:sbx",
		"short:x:3004",
		"staff:x:50:",
	}, "\n")
	tests := []struct {
		spec   string
		name   string
		uid    int
		gid    int
		home   string
		shell  string
		groups []uint32
		err    string
	}{
		{spec: "sbx", name: "sbx", uid: 1234, gid: 1234, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{3000, 3002}},
		{spec: "1234", name: "sbx", uid: 1234, gid: 1234, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{3000, 3002}},
		{spec: "001234", name: "sbx", uid: 1234, gid: 1234, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{3000, 3002}},
		// A numeric user is a UID, also when a user has that name.
		{spec: "1000", name: "other", uid: 1000, gid: 1000, home: "/home/other", shell: "/bin/sh", groups: []uint32{3000, 3001}},
		{spec: "0", name: "root", uid: 0, gid: 0, home: "/root", shell: "/bin/bash"},
		{spec: "noshell", name: "noshell", uid: 1300, gid: 1300, home: "/home/noshell", shell: "/bin/sh"},
		{spec: "sbx:50", name: "sbx", uid: 1234, gid: 50, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{1234, 3000, 3002}},
		{spec: "sbx:staff", name: "sbx", uid: 1234, gid: 50, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{1234, 3000, 3002}},
		{spec: "sbx:tools", name: "sbx", uid: 1234, gid: 3000, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{1234, 3002}},
		{spec: "sbx:", name: "sbx", uid: 1234, gid: 1234, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{3000, 3002}},
		{spec: "1234:0", name: "sbx", uid: 1234, gid: 0, home: "/home/sbx", shell: "/bin/bash", groups: []uint32{1234, 3000, 3002}},
		{spec: "dup", name: "dup", uid: 1900, gid: 1900, home: "/home/dup1", shell: "/bin/sh"},
		{spec: "crlf", name: "crlf", uid: 1950, gid: 1950, home: "/home/crlf", shell: "/bin/sh"},
		{spec: "", err: "has no user"},
		{spec: ":1234", err: "not a valid user"},
		{spec: "nobody", err: "not a valid user"},
		{spec: "4321", err: "not a valid user"},
		{spec: "4294967295", err: "not a valid user"},
		{spec: "99999999999999999999", err: "not a valid user"},
		{spec: "relhome", err: "not a valid user"},
		{spec: "short", err: "not a valid user"},
		{spec: "baduid", err: "not a valid user"},
		{spec: "biguid", err: "not a valid user"},
		{spec: "1600", err: "not a valid user"},
		{spec: "sbx:nogroup", err: "not a valid group"},
		{spec: "sbx:broken", err: "not a valid group"},
		{spec: "sbx:4294967295", err: "not a valid group"},
		{spec: "# a comment line", err: "not a valid user"},
	}
	for _, tt := range tests {
		t.Run(tt.spec, func(t *testing.T) {
			u, err := resolveImageUser([]byte(passwd), []byte(group), tt.spec)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("resolveImageUser(%q) = %+v, %v; want error %q", tt.spec, u, err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveImageUser(%q): %v", tt.spec, err)
			}
			if u.Name != tt.name || u.UID != tt.uid || u.GID != tt.gid || u.Home != tt.home || u.Shell != tt.shell {
				t.Errorf("resolveImageUser(%q) = %+v", tt.spec, u)
			}
			if !slices.Equal(u.Groups, tt.groups) {
				t.Errorf("resolveImageUser(%q) groups = %v, want %v", tt.spec, u.Groups, tt.groups)
			}
		})
	}
	if _, err := resolveImageUser(nil, nil, ""); !errors.Is(err, errNoImageUser) {
		t.Errorf("no user: %v", err)
	}
}

// TestResolveImageUserError checks that the error quotes only a short,
// printable part of the spec.
func TestResolveImageUserError(t *testing.T) {
	spec := "bad\x1b[31m" + strings.Repeat("x", 200)
	_, err := resolveImageUser(nil, nil, spec)
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	if strings.Contains(msg, "\x1b") || strings.Contains(msg, strings.Repeat("x", 100)) {
		t.Errorf("error %q", msg)
	}
}

// TestParseAccountID checks the range of a UID or GID.
func TestParseAccountID(t *testing.T) {
	for s, want := range map[string]bool{
		"0": true, "1000": true, "4294967294": true, "007": true,
		"4294967295": false, "": false, "-1": false, "+1": false, "1 ": false, "0x10": false,
	} {
		if _, ok := parseAccountID(s); ok != want {
			t.Errorf("parseAccountID(%q) = %v, want %v", s, ok, want)
		}
	}
}

// FuzzResolveImageUser checks that any content of /etc/passwd and
// /etc/group gives a valid user or an error, and never a panic.
func FuzzResolveImageUser(f *testing.F) {
	f.Add("sbx:x:1234:1234::/home/sbx:/bin/bash\n", "tools:x:3000:sbx\n", "sbx:tools")
	f.Add("1000:x:2000:2000::/h:/bin/sh\nb:x:1000:1:::\n", "", "1000")
	f.Add("a:x:1:1::/a:\r\n", "g:x:2:a,b\n", "a:g")
	f.Fuzz(func(t *testing.T, passwd, group, spec string) {
		u, err := resolveImageUser([]byte(passwd), []byte(group), spec)
		if err != nil {
			if len(err.Error()) > 200 {
				t.Errorf("long error: %d bytes", len(err.Error()))
			}
			return
		}
		if u.Name == "" || u.UID < 0 || u.GID < 0 || !strings.HasPrefix(u.Home, "/") || u.Shell == "" {
			t.Errorf("bad user %+v", u)
		}
		if strings.Contains(u.Name, ":") || strings.Contains(u.Name, "\n") {
			t.Errorf("bad name %q", u.Name)
		}
		if !slices.IsSorted(u.Groups) || slices.Contains(u.Groups, uint32(u.GID)) {
			t.Errorf("bad groups %v (gid %d)", u.Groups, u.GID)
		}
	})
}
