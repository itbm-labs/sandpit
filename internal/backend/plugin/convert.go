package plugin

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// Limits of the text from a plug-in.
const (
	// maxErrText is the largest error, alert or log message with text of
	// a plug-in.
	maxErrText = 1024
	// maxWord is the largest Check.Limited item and Check.Details key.
	maxWord = 64
)

// specToPlugin converts a spec of the daemon for the plug-in. The data
// folder and the runtime folder must be the folders of the sandbox in
// Options.SandboxesDir and Options.RuntimeDir, because the driver checks
// the endpoints and the disk file against them. The guest configuration
// gets the defaults that the built-in drivers also set: the sandbox ID,
// the name, the host name and the Docker flag.
func (d *Driver) specToPlugin(s *backend.Spec) (*driverplugin.Spec, error) {
	if s == nil {
		return nil, d.errorf(driverplugin.ErrInvalid, "no sandbox spec")
	}
	if !driverplugin.ValidID(s.ID) {
		return nil, d.errorf(driverplugin.ErrInvalid, "the sandbox ID must be 12 lower-case hex digits")
	}
	if s.DataDir != "" && filepath.Clean(s.DataDir) != filepath.Join(d.data, s.ID) {
		return nil, d.errorf(driverplugin.ErrInvalid, "the data folder of the sandbox is not in the sandboxes folder of the plug-in")
	}
	if filepath.Clean(s.RuntimeDir) != filepath.Join(d.run, s.ID) {
		return nil, d.errorf(driverplugin.ErrInvalid, "the runtime folder of the sandbox is not in the runtime folder of the plug-in")
	}
	g := s.Guest
	if g.SandboxID == "" {
		g.SandboxID = s.ID
	}
	if g.Name == "" {
		g.Name = s.Name
	}
	if g.Hostname == "" {
		g.Hostname = s.Name
	}
	g.Docker = s.Docker
	gc, err := json.Marshal(g)
	if err != nil {
		return nil, d.errorf(driverplugin.ErrInvalid, "encode the guest configuration: %v", err)
	}
	ps := &driverplugin.Spec{
		ID:   s.ID,
		Name: s.Name,
		Image: driverplugin.Image{
			Ref:       s.Image.Ref,
			Digest:    s.Image.Digest,
			RootfsDir: s.Image.RootfsDir,
			Env:       s.Image.Env,
		},
		Resources: driverplugin.Resources{
			CPUs:        s.Resources.CPUs,
			MemoryBytes: s.Resources.MemoryBytes,
			DiskBytes:   s.Resources.DiskBytes,
		},
		GuestConfigJSON: gc,
		CACertPEM:       s.CACertPEM,
		DataDir:         s.DataDir,
		RuntimeDir:      s.RuntimeDir,
		Docker:          s.Docker,
	}
	// Only a plug-in that boots from a base disk gets it.
	if d.has(driverplugin.CapBaseDisk) {
		ps.Image.BaseDisk = s.Image.BaseDisk
	}
	for _, m := range s.Mounts {
		ps.Mounts = append(ps.Mounts, driverplugin.Mount{Source: m.Source, Destination: m.Destination, ReadOnly: m.ReadOnly, Review: m.Review})
	}
	for _, sh := range s.Shadows {
		if sh.File && !d.has(driverplugin.CapShadowFile) {
			return nil, d.errorf(driverplugin.ErrUnsupported, "the plug-in cannot hide the file %s; remove its shadow, or use another backend", sh.GuestPath)
		}
		ps.Shadows = append(ps.Shadows, driverplugin.Shadow{GuestPath: sh.GuestPath, HostDir: sh.HostDir, File: sh.File})
	}
	for _, r := range s.ReviewPrune {
		ps.ReviewPrune = append(ps.ReviewPrune, driverplugin.ReviewPrune{Path: r.Path, Type: r.Type, SHA256: r.SHA256, Link: r.Link})
	}
	if err := ps.Validate(); err != nil {
		return nil, d.wrap(err)
	}
	return ps, nil
}

// statusFromPlugin converts the status of a plug-in. Client already
// checked and cleaned it; statusFromPlugin checks it again, because the
// daemon trusts these values.
func statusFromPlugin(s driverplugin.Status) (backend.Status, error) {
	var st backend.Status
	switch s.State {
	case driverplugin.StateRunning:
		st.State = backend.StateRunning
	case driverplugin.StateStopped:
		st.State = backend.StateStopped
	default:
		return backend.Status{}, errors.New("the driver plug-in gave a state that is not known")
	}
	if s.HelperPID < 0 || s.GuestPID < 0 {
		return backend.Status{}, errors.New("the driver plug-in gave a negative process ID")
	}
	st.HelperPID, st.GuestPID = s.HelperPID, s.GuestPID
	if !s.StartedAt.IsZero() && s.StartedAt.Unix() > 0 {
		st.StartedAt = s.StartedAt
	}
	st.Message = cleanText(s.Message, driverplugin.MaxText)
	if s.LimitsApplied != nil {
		v := *s.LimitsApplied
		st.LimitsApplied = &v
	}
	return st, nil
}

// checkFromPlugin converts the check result of a plug-in, with clean
// text.
func checkFromPlugin(name string, c driverplugin.Check) backend.Check {
	out := backend.Check{Name: name, Available: c.Available, Reason: cleanText(c.Reason, driverplugin.MaxText)}
	for _, l := range c.Limited {
		if len(out.Limited) == driverplugin.MaxLimited {
			break
		}
		if l = cleanText(l, maxWord); l != "" {
			out.Limited = append(out.Limited, l)
		}
	}
	for k, v := range c.Details {
		if len(out.Details) == driverplugin.MaxDetails {
			break
		}
		if k = cleanText(k, maxWord); k != "" {
			if out.Details == nil {
				out.Details = make(map[string]string, min(len(c.Details), driverplugin.MaxDetails))
			}
			out.Details[k] = cleanText(v, driverplugin.MaxText)
		}
	}
	if !out.Available && out.Reason == "" {
		out.Reason = "the driver plug-in " + name + " is not available on this host"
	}
	return out
}

// statsFromPlugin converts the counts of an export, with clean paths.
func statsFromPlugin(s driverplugin.ExportStats) backend.ExportStats {
	out := backend.ExportStats{Entries: max(s.Entries, 0), Bytes: max(s.Bytes, 0)}
	for _, p := range s.Skipped {
		if len(out.Skipped) == driverplugin.MaxSkipped {
			break
		}
		out.Skipped = append(out.Skipped, cleanText(p, driverplugin.MaxPath))
	}
	return out
}

// cleanText makes a text from a plug-in safe to show: it replaces each
// control character, each line or paragraph separator, each
// bidirectional control and each byte that is not valid UTF-8 with a
// space. A text longer than limit bytes is cut, and gets "..." at the
// end. The result has at most limit bytes (limit must be at least 3).
func cleanText(s string, limit int) string {
	var b strings.Builder
	b.Grow(min(len(s), limit))
	cut := false
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if unsafeRune(r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > limit {
			cut = true
			break
		}
		b.WriteRune(r)
	}
	out := b.String()
	if cut {
		n := min(max(limit-len("..."), 0), len(out))
		for n > 0 && n < len(out) && !utf8.RuneStart(out[n]) {
			n--
		}
		out = out[:n] + "..."
	}
	return strings.TrimSpace(out)
}

// unsafeRune tells if cleanText replaces r: a control character, a line
// or paragraph separator, a bidirectional control, or utf8.RuneError,
// which is also the rune of a byte that is not valid UTF-8.
func unsafeRune(r rune) bool {
	return r == utf8.RuneError || unicode.IsControl(r) || r == ' ' || r == ' ' ||
		unicode.Is(unicode.Bidi_Control, r)
}
