//go:build linux

package agent

import (
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
)

// envSpec is the input of buildEnv.
type envSpec struct {
	// Image is the environment of sandpit-init: the image environment that
	// the OCI spec gives to PID 1.
	Image []string
	User  userInfo
	// Terminal are the variables of the terminal of the client. Only a
	// session with TTY gets them.
	Terminal map[string]string
	// Config is guestproto.Config.Env.
	Config map[string]string
	// CA are the CA variables of the boot step. They do not replace a value
	// of Config.
	CA map[string]string
	// Request is the environment of the exec request.
	Request map[string]string
	TTY     bool
}

// buildEnv returns the session environment, sorted by name. The layers are,
// in order: the image environment, the user variables, the variables of the
// terminal, Config.Env, the CA variables (only when Config.Env does not set
// them), and the request environment. So a value that the user gives wins over
// the value of the terminal. TERM and LANG get a default when no layer sets them.
func buildEnv(s envSpec) []string {
	m := map[string]string{}
	for _, kv := range s.Image {
		k, v, ok := strings.Cut(kv, "=")
		if ok && k != "" {
			m[k] = v
		}
	}
	if m["PATH"] == "" {
		m["PATH"] = defaultPath
	}
	m["HOME"] = s.User.Home
	m["USER"] = s.User.Name
	m["LOGNAME"] = s.User.Name
	m["SHELL"] = s.User.Shell
	if s.TTY {
		maps.Copy(m, s.Terminal)
	}
	maps.Copy(m, s.Config)
	for k, v := range s.CA {
		if _, set := s.Config[k]; !set {
			m[k] = v
		}
	}
	maps.Copy(m, s.Request)
	if _, ok := m["TERM"]; !ok && s.TTY {
		m["TERM"] = "xterm-256color"
	}
	if _, ok := m["LANG"]; !ok {
		m["LANG"] = "C.UTF-8"
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// checkEnv refuses variable names and values that cannot be in an
// environment. The error names the variable but never shows its value.
func checkEnv(env map[string]string) error {
	for k, v := range env {
		if k == "" {
			return errors.New("an environment variable has no name")
		}
		if strings.ContainsAny(k, "=\x00") {
			return fmt.Errorf("bad environment variable name %q", k)
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("the value of environment variable %s has a NUL byte", k)
		}
	}
	return nil
}

// envValue returns the value of k in an environment list.
func envValue(env []string, k string) string {
	for _, kv := range env {
		if name, v, ok := strings.Cut(kv, "="); ok && name == k {
			return v
		}
	}
	return ""
}
