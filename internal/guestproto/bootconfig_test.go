package guestproto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func testBootConfig() BootConfig {
	return BootConfig{
		Mode:       BootModeSandbox,
		BaseSerial: DiskSerialBase,
		RWSerial:   DiskSerialRW,
		Shares: []Share{
			{Tag: "m0", Path: "/home/me/app"},
			{Tag: "m1", Path: "/run/sandbox/source", ReadOnly: true},
		},
		Shadows:   []Shadow{{Index: 0, GuestPath: "/home/me/app/node_modules"}},
		Net:       NetConfig{MAC: "5a:94:ef:e4:0c:de", Address: "192.168.127.2/30", Gateway: "192.168.127.1", MTU: 1500},
		DockerDir: "/var/lib/docker",
		Env:       []string{"PATH=/usr/bin:/bin", "EMPTY="},
	}
}

func TestParseBootConfig(t *testing.T) {
	want := testBootConfig()
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"mode"`, `"base_serial"`, `"rw_serial"`, `"shares"`, `"read_only"`, `"shadows"`, `"guest_path"`, `"net"`, `"mac"`, `"mtu"`, `"docker_dir"`, `"env"`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("the JSON has no %s: %s", key, data)
		}
	}
	got, err := ParseBootConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("got %+v, want %+v", *got, want)
	}

	build := BootConfig{Mode: BootModeBuild, RWSerial: DiskSerialBase}
	data, _ = json.Marshal(build)
	if _, err := ParseBootConfig(data); err != nil {
		t.Fatalf("builder VM: %v", err)
	}
	// A sandbox with no network card, shares or Docker folder is valid.
	min := BootConfig{Mode: BootModeSandbox, BaseSerial: "a", RWSerial: "b"}
	data, _ = json.Marshal(min)
	if _, err := ParseBootConfig(data); err != nil {
		t.Fatalf("minimal sandbox: %v", err)
	}
}

func TestParseBootConfigRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*BootConfig)
		want string
	}{
		{"no mode", func(c *BootConfig) { c.Mode = "" }, "no mode"},
		{"bad mode", func(c *BootConfig) { c.Mode = "other" }, "unknown mode"},
		{"no base serial", func(c *BootConfig) { c.BaseSerial = "" }, "base_serial"},
		{"long serial", func(c *BootConfig) { c.RWSerial = strings.Repeat("a", 21) }, "rw_serial"},
		{"upper-case serial", func(c *BootConfig) { c.RWSerial = "RW" }, "rw_serial"},
		{"same serials", func(c *BootConfig) { c.RWSerial = c.BaseSerial }, "the same"},
		{"build with base", func(c *BootConfig) { c.Mode = BootModeBuild }, "no base_serial"},
		{"build with shares", func(c *BootConfig) { c.Mode, c.BaseSerial = BootModeBuild, "" }, "a builder VM has no shares"},
		{"bad tag", func(c *BootConfig) { c.Shares[0].Tag = "a/b" }, "shares[0].tag"},
		{"long tag", func(c *BootConfig) { c.Shares[0].Tag = strings.Repeat("t", 37) }, "shares[0].tag"},
		{"same tags", func(c *BootConfig) { c.Shares[1].Tag = "m0" }, "not unique"},
		{"relative path", func(c *BootConfig) { c.Shares[0].Path = "home/me" }, "shares[0].path"},
		{"unclean path", func(c *BootConfig) { c.Shares[0].Path = "/home/me/../x" }, "shares[0].path"},
		{"root path", func(c *BootConfig) { c.Shares[0].Path = "/" }, "shares[0].path"},
		{"NUL in path", func(c *BootConfig) { c.Shares[0].Path = "/a\x00b" }, "shares[0].path"},
		{"same paths", func(c *BootConfig) { c.Shares[1].Path = "/home/me/app" }, "same path"},
		{"share in proc", func(c *BootConfig) { c.Shares[0].Path = "/proc/x" }, "/proc"},
		{"share on run", func(c *BootConfig) { c.Shares[0].Path = "/run" }, "/run/sandpit"},
		{"share on etc", func(c *BootConfig) { c.Shares[0].Path = "/etc" }, "/etc/resolv.conf"},
		{"share in guest folder", func(c *BootConfig) { c.Shares[0].Path = GuestDir + "/x" }, GuestDir},
		{"share on SSH folder", func(c *BootConfig) { c.Shares[0].Path = SSHAgentSocketDir }, SSHAgentSocketDir},
		{"shadow index", func(c *BootConfig) { c.Shadows[0].Index = MaxBootShadows }, "shadows[0].index"},
		{"negative shadow index", func(c *BootConfig) { c.Shadows[0].Index = -1 }, "shadows[0].index"},
		{"same shadow index", func(c *BootConfig) {
			c.Shadows = append(c.Shadows, Shadow{Index: 0, GuestPath: "/home/me/app/x"})
		}, "not unique"},
		{"shadow on share", func(c *BootConfig) { c.Shadows[0].GuestPath = "/home/me/app" }, "same path"},
		{"docker in dev", func(c *BootConfig) { c.DockerDir = "/dev/docker" }, "/dev"},
		{"docker in a share", func(c *BootConfig) { c.Shares[0].Path = "/var" }, "docker_dir is in shares[0].path"},
		{"too many shares", func(c *BootConfig) {
			c.Shares = make([]Share, MaxBootShares+1)
		}, "shares; the limit"},
		{"net without address", func(c *BootConfig) { c.Net.Address = "" }, "no address"},
		{"IPv6 address", func(c *BootConfig) { c.Net.Address = "fd00::2/64" }, "net.address"},
		{"address with no prefix", func(c *BootConfig) { c.Net.Address = "192.168.127.2" }, "net.address"},
		{"gateway outside", func(c *BootConfig) { c.Net.Gateway = "10.0.0.1" }, "net.gateway"},
		{"gateway is guest", func(c *BootConfig) { c.Net.Gateway = "192.168.127.2" }, "net.gateway"},
		{"bad gateway", func(c *BootConfig) { c.Net.Gateway = "x" }, "net.gateway"},
		{"small MTU", func(c *BootConfig) { c.Net.MTU = 67 }, "net.mtu"},
		{"large MTU", func(c *BootConfig) { c.Net.MTU = 65536 }, "net.mtu"},
		{"multicast MAC", func(c *BootConfig) { c.Net.MAC = "01:00:5e:00:00:01" }, "net.mac"},
		{"long MAC", func(c *BootConfig) { c.Net.MAC = "00:00:00:00:fe:80:00:00:00:00:00:00:02:00:5e:10:00:00:00:01" }, "net.mac"},
		{"env with no equals", func(c *BootConfig) { c.Env = []string{"PATH"} }, "env[0]"},
		{"env with no name", func(c *BootConfig) { c.Env = []string{"=x"} }, "env[0]"},
		{"env with NUL", func(c *BootConfig) { c.Env = []string{"A=\x00"} }, "env[0]"},
		{"too many env", func(c *BootConfig) {
			c.Env = make([]string, MaxBootEnv+1)
		}, "env has"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testBootConfig()
			tc.mod(&c)
			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ParseBootConfig(data)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func TestParseBootConfigJSON(t *testing.T) {
	good, _ := json.Marshal(testBootConfig())
	for _, tc := range []struct {
		name string
		data string
		want string
	}{
		{"unknown field", strings.Replace(string(good), `"mode"`, `"extra":1,"mode"`, 1), "unknown field"},
		{"data after the object", string(good) + "{}", "data after"},
		{"not JSON", "x", "read the boot configuration"},
		{"too large", string(good) + strings.Repeat(" ", MaxBootConfig), "the limit is"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseBootConfig([]byte(tc.data))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
	// Space after the object is not data.
	if _, err := ParseBootConfig(append(good, " \n"...)); err != nil {
		t.Fatalf("space after the object: %v", err)
	}
}

func TestBootShareDirs(t *testing.T) {
	dirs := BootShareDirs()
	dirs[0] = "changed"
	if BootShareDirs()[0] == "changed" {
		t.Fatal("BootShareDirs returns a shared slice")
	}
	for _, d := range BootShareDirs() {
		if d == "" || strings.Contains(d, "/") {
			t.Errorf("bad folder %q", d)
		}
	}
}

// FuzzBootConfig checks that ParseBootConfig never panics, and that a
// configuration that it accepts is still valid after a JSON round trip.
func FuzzBootConfig(f *testing.F) {
	good, _ := json.Marshal(testBootConfig())
	f.Add(good)
	build, _ := json.Marshal(BootConfig{Mode: BootModeBuild, RWSerial: "sandpit-base"})
	f.Add(build)
	f.Add([]byte(`{"mode":"sandbox","base_serial":"a","rw_serial":"b","shares":[{"tag":"t","path":"/w"}],"net":{"address":"10.0.0.2/8","gateway":"10.0.0.1"}}`))
	f.Add([]byte(`{"mode":"sandbox"}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := ParseBootConfig(data)
		if err != nil {
			if c != nil {
				t.Fatal("a configuration with an error")
			}
			return
		}
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate after Parse: %v", err)
		}
		again, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		c2, err := ParseBootConfig(again)
		if err != nil {
			t.Fatalf("parse after a round trip: %v\n%s", err, again)
		}
		if again2, _ := json.Marshal(c2); string(again2) != string(again) {
			t.Fatalf("the round trip changed the configuration:\n%s\n%s", again, again2)
		}
		for _, sh := range c.Shares {
			if !strings.HasPrefix(sh.Path, "/") || strings.Contains(sh.Path, "\x00") {
				t.Fatalf("bad share path %q", sh.Path)
			}
		}
	})
}
