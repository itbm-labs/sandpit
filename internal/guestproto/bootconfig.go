package guestproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path"
	"strings"
)

// The boot share of a microVM. The VMM shows a host folder (the
// guest-files folder of the sandbox) to the guest as its root file system
// at boot, read-only. Stage 0 of sandpit-init reads these items from it:
//
//   - BootConfigPath: the BootConfig.
//   - config.json and ca.pem: the files that stage 0 copies to ConfigPath
//     and CACertPath.
//   - resolv.conf and hosts: the files that stage 0 mounts on
//     /etc/resolv.conf and /etc/hosts.
//   - BootMke2fsPath: a static mke2fs program. Stage 0 uses it to make
//     the file system of a new read-write disk.
//   - The empty folders of BootShareDirs. Stage 0 mounts file systems on
//     them before the root file system of the sandbox is ready.
const (
	// BootMke2fsPath is the path of the static mke2fs program in the boot
	// share. The daemon copies it from the guest tools of the release, for
	// example /usr/lib/sandpit/guest/<arch>/mke2fs.
	BootMke2fsPath = "/bin/mke2fs"
	// MaxBootConfig is the largest BootConfig file in bytes.
	MaxBootConfig = 1 << 20
	// MaxBootShares is the largest number of shares in a BootConfig.
	MaxBootShares = 64
	// MaxBootShadows is the largest number of shadow folders in a
	// BootConfig. Shadow.Index is less than this value.
	MaxBootShadows = 64
	// MaxBootEnv is the largest number of variables in BootConfig.Env.
	MaxBootEnv = 4096
	// MaxBootSerial is the largest length of a disk serial. The virtio-blk
	// serial has 20 bytes.
	MaxBootSerial = 20
	// MaxBootTag is the largest length of a virtio-fs tag.
	MaxBootTag = 36
	// maxBootPath is the largest length of a guest path (PATH_MAX).
	maxBootPath = 4096
	// maxBootEnvEntry is the largest length of one variable of Env.
	maxBootEnvEntry = 128 << 10
)

// BootShareDirs returns the empty folders that the boot share must have,
// relative to its root. Stage 0 mounts /proc, /sys, /dev and a staging
// tmpfs on /mnt there.
func BootShareDirs() []string { return []string{"dev", "proc", "sys", "mnt"} }

// bootSystemPaths are the guest paths that a share, a shadow folder and
// the Docker folder must not cover, and must not be in. Stage 0 or the
// guest agent mounts their own file systems there, or makes their own
// folders. The list is the list of system paths of the daemon, with the
// SSH agent, BROWSER, review and kit folders. Only the review share of
// BootConfig.Review is in ReviewDir, at ReviewLowerDir.
var bootSystemPaths = []string{"/proc", "/sys", "/dev", GuestDir, "/run/sandpit", SSHAgentSocketDir, BrowserSocketDir, ReviewDir, KitDir, "/etc/resolv.conf", "/etc/hosts"}

// ParseBootConfig reads a BootConfig from JSON and validates it. It refuses
// a file larger than MaxBootConfig, unknown fields and data after the JSON
// object, so that a newer daemon cannot ask an older guest for a setting
// that the guest would then ignore.
func ParseBootConfig(data []byte) (*BootConfig, error) {
	if len(data) > MaxBootConfig {
		return nil, fmt.Errorf("the boot configuration has %d bytes; the limit is %d", len(data), MaxBootConfig)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c BootConfig
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("read the boot configuration: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("read the boot configuration: data after the JSON object")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate checks the values of a BootConfig. It checks only the form of
// the values. The errors give the field and not the value, except for
// short values with a fixed form.
func (c *BootConfig) Validate() error {
	switch c.Mode {
	case BootModeSandbox:
		if err := checkSerial("base_serial", c.BaseSerial); err != nil {
			return err
		}
		if err := checkSerial("rw_serial", c.RWSerial); err != nil {
			return err
		}
		if c.BaseSerial == c.RWSerial {
			return errors.New("boot configuration: base_serial and rw_serial are the same")
		}
		if c.LayersSerial != "" {
			if err := checkSerial("layers_serial", c.LayersSerial); err != nil {
				return err
			}
			if c.LayersSerial == c.BaseSerial || c.LayersSerial == c.RWSerial {
				return errors.New("boot configuration: layers_serial and another serial are the same")
			}
		}
	case BootModeBuild:
		// A builder VM has the new disk, and for a layers disk also the
		// base disk below it. It has no shares, no network card and no
		// Docker folder.
		if err := checkSerial("rw_serial", c.RWSerial); err != nil {
			return err
		}
		if c.BaseSerial != "" {
			if err := checkSerial("base_serial", c.BaseSerial); err != nil {
				return err
			}
			if c.BaseSerial == c.RWSerial {
				return errors.New("boot configuration: base_serial and rw_serial are the same")
			}
		}
		if c.LayersSerial != "" {
			return errors.New("boot configuration: a builder VM has no layers_serial")
		}
		if len(c.Shares) > 0 || len(c.Shadows) > 0 || c.DockerDir != "" || c.Net != (NetConfig{}) || c.Review != nil || c.ResetRoot {
			return errors.New("boot configuration: a builder VM has no shares, shadow folders, Docker folder, network card, review overlay or root reset")
		}
	case BootModeExport:
		// An export VM has one disk: the read-write disk of a stopped
		// sandbox. It has no base disk, no shares, no network card and
		// no Docker folder.
		if c.BaseSerial != "" {
			return errors.New("boot configuration: an export VM has no base_serial")
		}
		if c.LayersSerial != "" {
			return errors.New("boot configuration: an export VM has no layers_serial")
		}
		if err := checkSerial("rw_serial", c.RWSerial); err != nil {
			return err
		}
		if len(c.Shares) > 0 || len(c.Shadows) > 0 || c.DockerDir != "" || c.Net != (NetConfig{}) || c.Review != nil || c.ResetRoot {
			return errors.New("boot configuration: an export VM has no shares, shadow folders, Docker folder, network card, review overlay or root reset")
		}
	case "":
		return errors.New("boot configuration: no mode")
	default:
		return fmt.Errorf("boot configuration: unknown mode %q", clip(c.Mode))
	}
	if len(c.Shares) > MaxBootShares {
		return fmt.Errorf("boot configuration: %d shares; the limit is %d", len(c.Shares), MaxBootShares)
	}
	if len(c.Shadows) > MaxBootShadows {
		return fmt.Errorf("boot configuration: %d shadow folders; the limit is %d", len(c.Shadows), MaxBootShadows)
	}
	paths := map[string]string{}
	addPath := func(field, p string) error {
		if err := checkBootPath(field, p); err != nil {
			return err
		}
		if other, ok := paths[p]; ok {
			return fmt.Errorf("boot configuration: %s has the same path as %s", field, other)
		}
		paths[p] = field
		return nil
	}
	if c.Review != nil {
		if err := checkTag("review.share", c.Review.Share); err != nil {
			return err
		}
		if err := addPath("review.path", c.Review.Path); err != nil {
			return err
		}
	}
	tags := map[string]bool{}
	for i, s := range c.Shares {
		field := fmt.Sprintf("shares[%d]", i)
		if err := checkTag(field+".tag", s.Tag); err != nil {
			return err
		}
		if tags[s.Tag] {
			return fmt.Errorf("boot configuration: %s.tag is not unique", field)
		}
		tags[s.Tag] = true
		if c.Review != nil && s.Tag == c.Review.Share {
			// The review share is the lower layer of the review overlay.
			// It is the only share in ReviewDir, and the guest must not
			// write to it.
			if s.Path != ReviewLowerDir || !s.ReadOnly {
				return fmt.Errorf("boot configuration: %s is the review share, but it is not read-only at %s", field, ReviewLowerDir)
			}
			paths[s.Path] = field + ".path"
			continue
		}
		if err := addPath(field+".path", s.Path); err != nil {
			return err
		}
	}
	if c.Review != nil && !tags[c.Review.Share] {
		return errors.New("boot configuration: review.share is not the tag of a share")
	}
	idx := map[int]bool{}
	for i, s := range c.Shadows {
		field := fmt.Sprintf("shadows[%d]", i)
		if s.Index < 0 || s.Index >= MaxBootShadows {
			return fmt.Errorf("boot configuration: %s.index is not 0 to %d", field, MaxBootShadows-1)
		}
		if idx[s.Index] {
			return fmt.Errorf("boot configuration: %s.index is not unique", field)
		}
		idx[s.Index] = true
		if err := addPath(field+".guest_path", s.GuestPath); err != nil {
			return err
		}
	}
	if c.DockerDir != "" {
		if err := addPath("docker_dir", c.DockerDir); err != nil {
			return err
		}
		// Stage 0 mounts the Docker folder before the shares, so a share
		// over it would hide it. The review overlay would also hide it.
		for i, s := range c.Shares {
			if pathWithin(c.DockerDir, s.Path) {
				return fmt.Errorf("boot configuration: docker_dir is in shares[%d].path", i)
			}
		}
		if c.Review != nil && pathWithin(c.DockerDir, c.Review.Path) {
			return errors.New("boot configuration: docker_dir is in review.path")
		}
	}
	if err := c.Net.validate(); err != nil {
		return err
	}
	return checkBootEnv(c.Env)
}

func (n NetConfig) validate() error {
	if n.Address == "" {
		if n != (NetConfig{}) {
			return errors.New("boot configuration: net has values but no address")
		}
		return nil
	}
	pfx, err := netip.ParsePrefix(n.Address)
	if err != nil || !pfx.Addr().Is4() || pfx.Bits() < 1 {
		return errors.New("boot configuration: net.address is not an IPv4 address with a prefix length, for example 192.168.127.2/30")
	}
	gw, err := netip.ParseAddr(n.Gateway)
	if err != nil || !gw.Is4() {
		return errors.New("boot configuration: net.gateway is not an IPv4 address")
	}
	if gw == pfx.Addr() || !pfx.Contains(gw) {
		return errors.New("boot configuration: net.gateway is not another address in the network of net.address")
	}
	if n.MTU != 0 && (n.MTU < 68 || n.MTU > 65535) {
		return errors.New("boot configuration: net.mtu is not 68 to 65535")
	}
	if n.MAC != "" {
		hw, err := net.ParseMAC(n.MAC)
		if err != nil || len(hw) != 6 || hw[0]&1 != 0 {
			return errors.New("boot configuration: net.mac is not a unicast MAC address")
		}
	}
	switch n.Transport {
	case "":
	case NetTransportVsock:
		// The guest makes the TAP device itself, so it must know the
		// MAC address that the network stack of the helper expects.
		if n.MAC == "" {
			return errors.New("boot configuration: net.transport vsock needs net.mac")
		}
		// A frame on the vsock connection has at most MaxNetFrame bytes
		// with the 14-byte Ethernet header, and a larger frame ends the
		// connection.
		if maxMTU := MaxNetFrame - 14; n.MTU > maxMTU {
			return fmt.Errorf("boot configuration: net.mtu is larger than %d for net.transport vsock", maxMTU)
		}
	default:
		return fmt.Errorf("boot configuration: unknown net.transport %q", clip(n.Transport))
	}
	return nil
}

// checkSerial checks a disk serial: 1 to MaxBootSerial characters a-z,
// 0-9, '-' and '_'.
func checkSerial(field, s string) error {
	if s == "" || len(s) > MaxBootSerial || strings.TrimFunc(s, func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_'
	}) != "" {
		return fmt.Errorf("boot configuration: %s is not 1 to %d characters a-z, 0-9, '-' and '_'", field, MaxBootSerial)
	}
	return nil
}

// checkTag checks a virtio-fs tag: 1 to MaxBootTag characters A-Z, a-z,
// 0-9, '.', '-' and '_'.
func checkTag(field, s string) error {
	if s == "" || len(s) > MaxBootTag || strings.TrimFunc(s, func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_'
	}) != "" {
		return fmt.Errorf("boot configuration: %s is not 1 to %d characters A-Z, a-z, 0-9, '.', '-' and '_'", field, MaxBootTag)
	}
	return nil
}

// checkBootPath checks a guest mount path: absolute, clean, not /, and not
// at, in or over a system path. The guest is always Linux, but the daemon
// checks the paths too, also on Windows: use package path here, not
// path/filepath.
func checkBootPath(field, p string) error {
	if p == "" || len(p) > maxBootPath || strings.ContainsRune(p, 0) || !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
		return fmt.Errorf("boot configuration: %s is not an absolute, clean guest path other than /", field)
	}
	for _, sp := range bootSystemPaths {
		if pathWithin(p, sp) || pathWithin(sp, p) {
			return fmt.Errorf("boot configuration: %s covers the system path %s", field, sp)
		}
	}
	return nil
}

// pathWithin tells if p is base or a path in base. Both are clean and
// absolute.
func pathWithin(p, base string) bool {
	return p == base || strings.HasPrefix(p, base+"/")
}

// checkBootEnv checks the image environment: KEY=VALUE items with a name,
// and no NUL bytes.
func checkBootEnv(env []string) error {
	if len(env) > MaxBootEnv {
		return fmt.Errorf("boot configuration: env has %d variables; the limit is %d", len(env), MaxBootEnv)
	}
	for i, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" || len(kv) > maxBootEnvEntry || strings.ContainsRune(kv, 0) {
			return fmt.Errorf("boot configuration: env[%d] is not NAME=VALUE with a name and no NUL byte", i)
		}
	}
	return nil
}

// clip shortens a value for an error message.
func clip(s string) string {
	const n = 32
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
