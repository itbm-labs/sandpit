// Package config reads settings.yaml, the user settings of the daemon.
//
// Example:
//
//	backend: auto            # auto | gvisor
//	resources:
//	  cpus: 2
//	  memory: 4GiB
//	  disk: 64GiB
//	approvals:
//	  enabled: false
//	  timeout: 30s
//	docker: true
//	runsc:
//	  path: /usr/bin/runsc
//	  platform: systrap
//	hooks:
//	  start: ["/home/me/bin/notify-start"]
//	decision_hooks:
//	  - exec: /home/me/bin/opa-check
//	network:
//	  upstream_ca_file: /etc/ssl/corp-ca.pem
//	  upstream_proxy: http://proxy.example.com:3128   # http:// or https://
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Settings are the daemon settings.
type Settings struct {
	// Backend is the default backend: "auto" or "gvisor".
	Backend string `yaml:"backend" json:"backend"`
	// Resources are the default limits of a new sandbox.
	Resources Resources `yaml:"resources" json:"resources"`
	// Approvals control the approval prompts for connections that no rule
	// matches.
	Approvals Approvals `yaml:"approvals" json:"approvals"`
	// Docker turns on the Docker Engine in the guest. On the gVisor backend
	// this mode is limited.
	Docker *bool `yaml:"docker,omitempty" json:"docker,omitempty"`
	// Runsc configures the gVisor backend.
	Runsc Runsc `yaml:"runsc" json:"runsc"`
	// Hooks are host commands that run on sandbox lifecycle events. Only the
	// user can add them, never a template or a kit.
	Hooks Hooks `yaml:"hooks" json:"hooks"`
	// DecisionHooks run when no policy rule matches, before the proxy asks
	// the user.
	DecisionHooks []DecisionHook `yaml:"decision_hooks" json:"decision_hooks"`
	// Network holds settings of the egress proxy.
	Network Network `yaml:"network" json:"network"`
	// Agents maps an agent name to a template reference, to override the
	// default template of an agent.
	Agents map[string]string `yaml:"agents,omitempty" json:"agents,omitempty"`
}

// Resources are sandbox limits.
type Resources struct {
	CPUs   int      `yaml:"cpus" json:"cpus"`
	Memory ByteSize `yaml:"memory" json:"memory"`
	Disk   ByteSize `yaml:"disk" json:"disk"`
}

// Approvals are the approval prompt settings.
type Approvals struct {
	Enabled bool     `yaml:"enabled" json:"enabled"`
	Timeout Duration `yaml:"timeout" json:"timeout"`
}

// Runsc configures gVisor.
type Runsc struct {
	// Path is the runsc binary. Empty means "runsc" in PATH, then
	// /usr/lib/sandpit/runsc.
	Path string `yaml:"path" json:"path"`
	// Platform is the gVisor platform. The default is "systrap".
	Platform string `yaml:"platform" json:"platform"`
	// ExtraFlags are added to each runsc command.
	ExtraFlags []string `yaml:"extra_flags" json:"extra_flags"`
}

// Hooks are lifecycle hook commands. Each entry is one executable path. The
// daemon runs it with no shell, and sets SANDPIT_EVENT, SANDPIT_SANDBOX_ID,
// SANDPIT_SANDBOX_NAME, SANDPIT_AGENT and SANDPIT_WORKSPACE.
type Hooks struct {
	Create []string `yaml:"create" json:"create"`
	Start  []string `yaml:"start" json:"start"`
	Stop   []string `yaml:"stop" json:"stop"`
}

// DecisionHook is an HTTP endpoint or an executable. Set one of Exec or URL.
type DecisionHook struct {
	Exec    string   `yaml:"exec,omitempty" json:"exec,omitempty"`
	URL     string   `yaml:"url,omitempty" json:"url,omitempty"`
	Timeout Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// Network holds proxy settings.
type Network struct {
	// UpstreamCAFile adds trusted CA certificates for upstream TLS, for
	// example for a company TLS proxy.
	UpstreamCAFile string `yaml:"upstream_ca_file,omitempty" json:"upstream_ca_file,omitempty"`
	// UpstreamProxy is the proxy for outbound connections, for example
	// "http://proxy.example.com:3128". The scheme is http or https. Empty
	// means the system proxy from HTTPS_PROXY, HTTP_PROXY and NO_PROXY of
	// the daemon.
	UpstreamProxy string `yaml:"upstream_proxy,omitempty" json:"upstream_proxy,omitempty"`
}

// DockerEnabled tells if the Docker Engine is on in new sandboxes.
func (s Settings) DockerEnabled() bool { return s.Docker == nil || *s.Docker }

// Defaults returns the default settings for this host.
//
// The defaults answer an open question of the design: half of the host CPUs
// (at least 1), half of the host memory clamped to 512 MiB to 32 GiB, and a
// 64 GiB disk.
func Defaults() Settings {
	cpus := runtime.NumCPU() / 2
	if cpus < 1 {
		cpus = 1
	}
	mem := hostMemory() / 2
	const minMem, maxMem = 512 << 20, 32 << 30
	if mem < minMem {
		mem = minMem
	}
	if mem > maxMem {
		mem = maxMem
	}
	return Settings{
		Backend:   "auto",
		Resources: Resources{CPUs: cpus, Memory: ByteSize(mem), Disk: 64 << 30},
		Approvals: Approvals{Enabled: false, Timeout: Duration(30 * time.Second)},
		Runsc:     Runsc{Platform: "systrap"},
	}
}

// FileError is an error in the content of the settings file.
type FileError struct {
	Path string
	Err  error
}

func (e *FileError) Error() string { return "read " + e.Path + ": " + e.Err.Error() }

// Unwrap returns the error of the content.
func (e *FileError) Unwrap() error { return e.Err }

// Load reads the settings file. A missing file gives the defaults. Fields
// that the file does not set keep their default values. An error in the
// file is a *FileError.
func Load(path string) (Settings, error) {
	s := Defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := yaml.Unmarshal(data, &s); err != nil {
		return Defaults(), &FileError{Path: path, Err: err}
	}
	if err := s.Validate(); err != nil {
		return Defaults(), &FileError{Path: path, Err: err}
	}
	return s, nil
}

// Validate checks the settings.
func (s Settings) Validate() error {
	switch s.Backend {
	case "", "auto", "gvisor":
	case "microvm", "libkrun", "vz", "openvmm":
		return fmt.Errorf("backend %q comes in a later phase; use auto or gvisor", s.Backend)
	default:
		return fmt.Errorf("unknown backend %q", s.Backend)
	}
	if s.Resources.CPUs < 0 || s.Resources.Memory < 0 || s.Resources.Disk < 0 {
		return errors.New("resources must not be negative")
	}
	if s.Approvals.Timeout < 0 {
		return errors.New("approvals.timeout must not be negative")
	}
	for i, h := range s.DecisionHooks {
		if (h.Exec == "") == (h.URL == "") {
			return fmt.Errorf("decision_hooks[%d]: set exec or url", i)
		}
	}
	if s.Network.UpstreamProxy != "" {
		if _, err := ParseUpstreamProxy(s.Network.UpstreamProxy); err != nil {
			return err
		}
	}
	return nil
}

// ParseUpstreamProxy checks network.upstream_proxy and returns its URL. The
// gateway connects through an HTTP or an HTTPS proxy, so the scheme must be
// http or https. The error does not hold the value, because the value can
// hold a password.
func ParseUpstreamProxy(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("network.upstream_proxy is not a valid URL; use for example http://proxy.example.com:3128")
	}
	switch u.Scheme {
	case "http", "https":
	default:
		return nil, fmt.Errorf("network.upstream_proxy must start with http:// or https://, not %s://; the gateway supports only HTTP and HTTPS proxies", u.Scheme)
	}
	return u, nil
}

// Duration is a time.Duration that YAML reads from text such as "30s".
type Duration time.Duration

// D returns the time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// UnmarshalYAML reads "30s", "2m" or a number of seconds.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		*d = Duration(time.Duration(v) * time.Second)
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("bad duration %q", s)
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML writes the duration as text.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// ByteSize is a number of bytes that YAML reads from text such as "4GiB",
// "512m" or "8g".
type ByteSize int64

// UnmarshalYAML reads a size.
func (b *ByteSize) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := ParseByteSize(s)
	if err != nil {
		return err
	}
	*b = ByteSize(v)
	return nil
}

// MarshalYAML writes the size in bytes.
func (b ByteSize) MarshalYAML() (any, error) { return int64(b), nil }

// ParseByteSize reads "1024", "512k", "512m", "4g", "4GiB", "4GB" or "1t".
// All units are powers of 1024.
func ParseByteSize(s string) (int64, error) {
	t := strings.TrimSpace(strings.ToLower(s))
	t = strings.TrimSuffix(strings.TrimSuffix(t, "ib"), "b")
	mult := int64(1)
	if t != "" {
		switch t[len(t)-1] {
		case 'k':
			mult = 1 << 10
		case 'm':
			mult = 1 << 20
		case 'g':
			mult = 1 << 30
		case 't':
			mult = 1 << 40
		}
		if mult != 1 {
			t = t[:len(t)-1]
		}
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return int64(v * float64(mult)), nil
}
