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

// testReviewBootConfig is a sandbox in review mode: the host workspace is
// the read-only share m0 at ReviewLowerDir, and the overlay is at the
// workspace path.
func testReviewBootConfig() BootConfig {
	c := testBootConfig()
	c.Shares[0] = Share{Tag: "m0", Path: ReviewLowerDir, ReadOnly: true}
	c.Review = &BootReview{Share: "m0", Path: "/home/me/app"}
	return c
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
	// A builder VM of a layers disk has the base disk below it.
	data, _ = json.Marshal(buildBootConfig())
	if _, err := ParseBootConfig(data); err != nil {
		t.Fatalf("builder VM of a layers disk: %v", err)
	}
	// A sandbox can have a layers disk above the base disk.
	split := testBootConfig()
	split.LayersSerial = DiskSerialLayers
	data, _ = json.Marshal(split)
	if got, err := ParseBootConfig(data); err != nil || got.LayersSerial != DiskSerialLayers {
		t.Fatalf("sandbox with a layers disk: %+v, %v", got, err)
	}
	// A sandbox with no network card, shares or Docker folder is valid.
	min := BootConfig{Mode: BootModeSandbox, BaseSerial: "a", RWSerial: "b"}
	data, _ = json.Marshal(min)
	if _, err := ParseBootConfig(data); err != nil {
		t.Fatalf("minimal sandbox: %v", err)
	}
	// A sandbox can reset its root file system.
	reset := testBootConfig()
	reset.ResetRoot = true
	data, _ = json.Marshal(reset)
	if !strings.Contains(string(data), `"reset_root":true`) {
		t.Errorf("the JSON has no reset_root: %s", data)
	}
	if got, err := ParseBootConfig(data); err != nil || !got.ResetRoot {
		t.Fatalf("sandbox with a root reset: %+v, %v", got, err)
	}

	// An export VM has only the read-write disk.
	export := BootConfig{Mode: BootModeExport, RWSerial: DiskSerialRW}
	data, _ = json.Marshal(export)
	if got, err := ParseBootConfig(data); err != nil || !reflect.DeepEqual(*got, export) {
		t.Fatalf("export VM: got %+v, %v", got, err)
	}

	// A sandbox in review mode.
	review := testReviewBootConfig()
	data, _ = json.Marshal(review)
	for _, key := range []string{`"review":{"share":"m0","path":"/home/me/app"}`, `"path":"/run/sandpit-review/lower","read_only":true`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("the JSON has no %s: %s", key, data)
		}
	}
	if got, err := ParseBootConfig(data); err != nil || !reflect.DeepEqual(*got, review) {
		t.Fatalf("review mode: got %+v, %v", got, err)
	}

	// A network card that sends its frames over vsock.
	vsock := testBootConfig()
	vsock.Net.Transport = NetTransportVsock
	data, _ = json.Marshal(vsock)
	if !strings.Contains(string(data), `"transport":"vsock"`) {
		t.Errorf("the JSON has no transport: %s", data)
	}
	if got, err := ParseBootConfig(data); err != nil || !reflect.DeepEqual(*got, vsock) {
		t.Fatalf("vsock network: got %+v, %v", got, err)
	}
}

// The new fields of review mode and of the vsock network are not in the
// JSON when they are not set, so that the JSON of an older configuration
// does not change.
func TestBootConfigOmitsNewFields(t *testing.T) {
	data, err := json.Marshal(testBootConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"review"`, `"transport"`, `"reset_root"`} {
		if strings.Contains(string(data), key) {
			t.Errorf("the JSON has %s: %s", key, data)
		}
	}
}

// The review, export and vsock rules of Validate.
func TestParseBootConfigRefusesNewModes(t *testing.T) {
	for _, tc := range []struct {
		name string
		base func() BootConfig
		mod  func(*BootConfig)
		want string
	}{
		{"share on browser folder", testBootConfig, func(c *BootConfig) { c.Shares[0].Path = BrowserSocketDir }, BrowserSocketDir},
		{"share in browser folder", testBootConfig, func(c *BootConfig) { c.Shares[0].Path = BrowserSocket }, BrowserSocketDir},
		{"share on review folder", testBootConfig, func(c *BootConfig) { c.Shares[0].Path = ReviewDir }, ReviewDir},
		{"share at review lower in direct mode", testBootConfig, func(c *BootConfig) { c.Shares[0].Path = ReviewLowerDir }, ReviewDir},
		{"shadow on review upper", testBootConfig, func(c *BootConfig) { c.Shadows[0].GuestPath = ReviewUpperDir }, ReviewDir},
		{"shadow on browser folder", testBootConfig, func(c *BootConfig) { c.Shadows[0].GuestPath = BrowserSocketDir }, BrowserSocketDir},
		{"docker in review folder", testBootConfig, func(c *BootConfig) { c.DockerDir = ReviewDir + "/docker" }, ReviewDir},
		{"share on kit folder", testBootConfig, func(c *BootConfig) { c.Shares[0].Path = KitDir }, KitDir},
		{"share in kit folder", testBootConfig, func(c *BootConfig) { c.Shares[0].Path = KitDir + "/x" }, KitDir},
		{"shadow on kit folder", testBootConfig, func(c *BootConfig) { c.Shadows[0].GuestPath = KitDir }, KitDir},
		{"docker in kit folder", testBootConfig, func(c *BootConfig) { c.DockerDir = KitDir + "/docker" }, KitDir},

		{"review share not read-only", testReviewBootConfig, func(c *BootConfig) { c.Shares[0].ReadOnly = false }, "not read-only at " + ReviewLowerDir},
		{"review share at the workspace", testReviewBootConfig, func(c *BootConfig) { c.Shares[0].Path = "/home/me/app" }, "is the review share"},
		{"review share in review upper", testReviewBootConfig, func(c *BootConfig) { c.Shares[0].Path = ReviewUpperDir }, "is the review share"},
		{"second share at review lower", testReviewBootConfig, func(c *BootConfig) {
			c.Shares[1] = Share{Tag: "m1", Path: ReviewLowerDir, ReadOnly: true}
		}, ReviewDir},
		{"no review share", testReviewBootConfig, func(c *BootConfig) { c.Shares = c.Shares[1:] }, "review.share is not the tag of a share"},
		{"review share is another share", testReviewBootConfig, func(c *BootConfig) { c.Review.Share = "m1" }, "shares[0].path covers the system path " + ReviewDir},
		{"bad review tag", testReviewBootConfig, func(c *BootConfig) { c.Review.Share = "a/b" }, "review.share"},
		{"relative review path", testReviewBootConfig, func(c *BootConfig) { c.Review.Path = "home/me/app" }, "review.path"},
		{"root review path", testReviewBootConfig, func(c *BootConfig) { c.Review.Path = "/" }, "review.path"},
		{"review path in review folder", testReviewBootConfig, func(c *BootConfig) { c.Review.Path = ReviewUpperDir }, "review.path covers the system path " + ReviewDir},
		{"review path on a share", testReviewBootConfig, func(c *BootConfig) { c.Review.Path = "/run/sandbox/source" }, "same path as review.path"},
		{"review path on a shadow", testReviewBootConfig, func(c *BootConfig) { c.Review.Path = "/home/me/app/node_modules" }, "same path as review.path"},
		{"docker in review path", testReviewBootConfig, func(c *BootConfig) { c.Review.Path = "/var" }, "docker_dir is in review.path"},
		{"build with review", testReviewBootConfig, func(c *BootConfig) {
			c.Mode, c.BaseSerial, c.Shares, c.Shadows, c.DockerDir, c.Net = BootModeBuild, "", nil, nil, "", NetConfig{}
		}, "review overlay"},

		{"build with the same disks", buildBootConfig, func(c *BootConfig) { c.BaseSerial = c.RWSerial }, "the same"},
		{"build with a bad base", buildBootConfig, func(c *BootConfig) { c.BaseSerial = "A" }, "base_serial"},
		{"build with layers", buildBootConfig, func(c *BootConfig) { c.LayersSerial = DiskSerialLayers }, "a builder VM has no layers_serial"},

		{"export with layers", exportBootConfig, func(c *BootConfig) { c.LayersSerial = DiskSerialLayers }, "an export VM has no layers_serial"},
		{"export with base", exportBootConfig, func(c *BootConfig) { c.BaseSerial = DiskSerialBase }, "an export VM has no base_serial"},
		{"export with no disk", exportBootConfig, func(c *BootConfig) { c.RWSerial = "" }, "rw_serial"},
		{"export with shares", exportBootConfig, func(c *BootConfig) { c.Shares = []Share{{Tag: "m0", Path: "/w"}} }, "an export VM has no shares"},
		{"export with shadows", exportBootConfig, func(c *BootConfig) { c.Shadows = []Shadow{{GuestPath: "/w"}} }, "an export VM has no shares"},
		{"export with docker", exportBootConfig, func(c *BootConfig) { c.DockerDir = "/var/lib/docker" }, "an export VM has no shares"},
		{"export with network", exportBootConfig, func(c *BootConfig) { c.Net = testBootConfig().Net }, "an export VM has no shares"},
		{"export with review", exportBootConfig, func(c *BootConfig) { c.Review = &BootReview{Share: "m0", Path: "/w"} }, "review overlay"},
		{"export with root reset", exportBootConfig, func(c *BootConfig) { c.ResetRoot = true }, "root reset"},
		{"build with root reset", testBootConfig, func(c *BootConfig) {
			c.Mode, c.BaseSerial, c.Shares, c.Shadows, c.DockerDir, c.Net, c.ResetRoot = BootModeBuild, "", nil, nil, "", NetConfig{}, true
		}, "root reset"},

		{"vsock with no MAC", testBootConfig, func(c *BootConfig) { c.Net.Transport, c.Net.MAC = NetTransportVsock, "" }, "net.transport vsock needs net.mac"},
		{"vsock with a large MTU", testBootConfig, func(c *BootConfig) { c.Net.Transport, c.Net.MTU = NetTransportVsock, 1501 }, "net.mtu is larger than 1500 for net.transport vsock"},
		{"unknown transport", testBootConfig, func(c *BootConfig) { c.Net.Transport = "tcp" }, `unknown net.transport "tcp"`},
		{"transport with no address", testBootConfig, func(c *BootConfig) { c.Net = NetConfig{Transport: NetTransportVsock} }, "no address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.base()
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

func buildBootConfig() BootConfig {
	return BootConfig{Mode: BootModeBuild, BaseSerial: DiskSerialBase, RWSerial: DiskSerialRW}
}

func exportBootConfig() BootConfig {
	return BootConfig{Mode: BootModeExport, RWSerial: DiskSerialRW}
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
		{"same layers and base serials", func(c *BootConfig) { c.LayersSerial = c.BaseSerial }, "layers_serial and another serial are the same"},
		{"same layers and rw serials", func(c *BootConfig) { c.LayersSerial = c.RWSerial }, "layers_serial and another serial are the same"},
		{"bad layers serial", func(c *BootConfig) { c.LayersSerial = "a b" }, "layers_serial"},
		{"build with shares", func(c *BootConfig) { c.Mode, c.BaseSerial = BootModeBuild, "" }, "a builder VM has no shares"},
		{"build above a base with shares", func(c *BootConfig) { c.Mode = BootModeBuild }, "a builder VM has no shares"},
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
	review, _ := json.Marshal(testReviewBootConfig())
	f.Add(review)
	export, _ := json.Marshal(exportBootConfig())
	f.Add(export)
	f.Add([]byte(`{"mode":"sandbox","base_serial":"a","rw_serial":"b","net":{"mac":"02:00:00:00:00:01","address":"10.0.0.2/8","gateway":"10.0.0.1","transport":"vsock"}}`))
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
			// Only the review share is in ReviewDir, read-only at
			// ReviewLowerDir. No share is in the BROWSER folder.
			review := c.Review != nil && sh.Tag == c.Review.Share
			if review != pathWithin(sh.Path, ReviewDir) || review && (sh.Path != ReviewLowerDir || !sh.ReadOnly) {
				t.Fatalf("share %+v with the review overlay %+v", sh, c.Review)
			}
			if pathWithin(sh.Path, BrowserSocketDir) || pathWithin(sh.Path, KitDir) {
				t.Fatalf("share %+v in a system folder", sh)
			}
		}
		for _, sh := range c.Shadows {
			if pathWithin(sh.GuestPath, ReviewDir) || pathWithin(sh.GuestPath, BrowserSocketDir) || pathWithin(sh.GuestPath, KitDir) {
				t.Fatalf("shadow folder %+v in a system folder", sh)
			}
		}
		if c.Review != nil && (c.Mode != BootModeSandbox || pathWithin(c.Review.Path, ReviewDir)) {
			t.Fatalf("review overlay %+v in mode %s", c.Review, c.Mode)
		}
		if c.LayersSerial != "" && (c.Mode != BootModeSandbox || c.LayersSerial == c.BaseSerial || c.LayersSerial == c.RWSerial) {
			t.Fatalf("layers disk %s in mode %s with the disks %s and %s", c.LayersSerial, c.Mode, c.BaseSerial, c.RWSerial)
		}
		if c.Mode == BootModeExport && (c.BaseSerial != "" || len(c.Shares) > 0 || len(c.Shadows) > 0 || c.DockerDir != "" || c.Net != (NetConfig{})) {
			t.Fatalf("export VM with more than one disk: %s", again)
		}
		if c.Net.Transport != "" && (c.Net.Transport != NetTransportVsock || c.Net.MAC == "" || c.Net.MTU > MaxNetFrame-14) {
			t.Fatalf("bad network transport: %+v", c.Net)
		}
	})
}

// TestBootPathsOnEachHost checks that Validate takes the paths of the Linux
// guest on each host. The daemon on Windows validates each boot
// configuration, and a guest path is not an absolute Windows path.
func TestBootPathsOnEachHost(t *testing.T) {
	c := testBootConfig()
	c.Shares[0].Path = "/c/Users/me/src/app"
	c.Shadows[0].GuestPath = "/c/Users/me/src/app/node_modules"
	if err := c.Validate(); err != nil {
		t.Error(err)
	}
	for _, p := range []string{`C:\Users\me\src`, `C:/Users/me/src`, `\c\src`, "/c/../src", "/c/src/", "c/src"} {
		c := testBootConfig()
		c.Shares[0].Path = p
		if err := c.Validate(); err == nil {
			t.Errorf("the guest path %q passed", p)
		}
	}
}
