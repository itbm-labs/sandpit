package config

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"time"
)

// Limits of the resources keys. The settings API and "sandpit settings"
// use the same limits. The value 0 means the default.
const (
	// MaxCPUs is the largest number of CPUs, on a host that has no more.
	MaxCPUs = 256
	// MinMemory and MinDisk are the smallest sizes. A sandbox can have
	// less with a limit of its own, but an agent does not run well with it.
	MinMemory = 256 << 20
	MinDisk   = 1 << 30
	// MaxSize is the largest memory or disk size, 1 PiB. A larger value is
	// not real. Also, the settings file reads a size through a float64, so
	// a larger value can come back changed.
	MaxSize = 1 << 50
	// MinHelperMemory and MinHelperDisk are the smallest sizes of an MCP
	// helper sandbox (mcp.helper.resources). They are the smallest sizes
	// that a sandbox can have.
	MinHelperMemory = 64 << 20
	MinHelperDisk   = 64 << 20
)

// Limits of approvals.timeout.
const (
	MinApprovalTimeout = time.Second
	MaxApprovalTimeout = 24 * time.Hour
	// DefaultApprovalTimeout is the timeout when the file sets 0.
	DefaultApprovalTimeout = 30 * time.Second
)

// Wait returns the time that the daemon waits for the answer to an
// approval. An older version accepted each timeout in the file, so a value
// that is out of the limits does not stop the daemon: Wait returns the
// nearest limit.
func (a Approvals) Wait() time.Duration {
	if a.Timeout <= 0 {
		return DefaultApprovalTimeout
	}
	return min(max(a.Timeout.D(), MinApprovalTimeout), MaxApprovalTimeout)
}

// LimitErrors returns an error for each value that Load accepts, but that is
// out of its limits: with such a value no sandbox starts, or the daemon
// uses another value. An older version accepted these values, so they do
// not stop the daemon. SetKey and CheckChange refuse them, and a reload
// warns about them. Each error names its key.
func (s Settings) LimitErrors() []error {
	var out []error
	if t := s.Approvals.Timeout.D(); t < MinApprovalTimeout || t > MaxApprovalTimeout {
		out = append(out, fmt.Errorf("approvals.timeout must be from %s to %s, not %s", FormatDuration(MinApprovalTimeout), FormatDuration(MaxApprovalTimeout), FormatDuration(t)))
	}
	for _, r := range []struct {
		key             string
		res             Resources
		minMem, minDisk int64
	}{
		{"resources", s.Resources, MinMemory, MinDisk},
		{"mcp.helper.resources", s.MCP.Helper.Resources, MinHelperMemory, MinHelperDisk},
	} {
		if n, most := r.res.CPUs, max(MaxCPUs, runtime.NumCPU()); n < 0 || n > most {
			out = append(out, fmt.Errorf("%s.cpus must be from 0 to %d, not %d", r.key, most, n))
		}
		out = append(out, sizeError(r.key+".memory", r.res.Memory, r.minMem), sizeError(r.key+".disk", r.res.Disk, r.minDisk))
	}
	return slices.DeleteFunc(out, func(err error) bool { return err == nil })
}

// sizeError checks a size that is 0, or from least to MaxSize.
func sizeError(key string, v ByteSize, least int64) error {
	n := int64(v)
	if n == 0 || n >= least && n <= MaxSize {
		return nil
	}
	text := fmt.Sprintf("%s must be 0, or from %s to %s, not %s", key, formatSize(least), formatSize(MaxSize), formatSize(n))
	if n > 0 && n < 1<<20 {
		// Probably "8" for "8GiB".
		text += " (a number with no unit is a number of bytes; write for example 8GiB)"
	}
	return errors.New(text)
}

// CheckChange checks data, the new text of a settings file with the text
// old: Load must accept it, and the change must not set a value that is out
// of its limits (see LimitErrors). A value that was out of its limits
// before does not stop another change.
func CheckChange(old, data []byte) error {
	s, err := parseFile(data)
	if err != nil {
		return err
	}
	had := map[string]bool{}
	if o, err := parseFile(old); err == nil {
		for _, e := range o.LimitErrors() {
			had[e.Error()] = true
		}
	}
	for _, e := range s.LimitErrors() {
		if !had[e.Error()] {
			return e
		}
	}
	return nil
}

// parseFile reads data, the text of a settings file, as Load does.
func parseFile(data []byte) (Settings, error) {
	s := Defaults()
	if err := decodeSettings(data, &s); err != nil {
		return s, err
	}
	return s, s.Validate()
}
