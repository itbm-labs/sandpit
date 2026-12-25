package driverplugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Limits of the protocol. Both sides check them.
const (
	// MaxRequestSize is the largest gRPC message from the daemon to a
	// plug-in. The prune list of the review overlay and the guest
	// configuration make the Spec of Start large.
	MaxRequestSize = 64 << 20
	// MaxReplySize is the largest gRPC message from a plug-in to the
	// daemon, also for each message of a stream.
	MaxReplySize = 1 << 20
	// ChunkSize is the largest data part of a stream message.
	ChunkSize = 256 << 10
	// MaxGuestConfig is the largest Spec.GuestConfigJSON.
	MaxGuestConfig = 16 << 20
	// MaxCACert is the largest Spec.CACertPEM.
	MaxCACert = 256 << 10
	// MaxPath is the largest path in bytes.
	MaxPath = 4096
	// MaxMounts is the largest number of Spec.Mounts.
	MaxMounts = 128
	// MaxShadows is the largest number of Spec.Shadows.
	MaxShadows = 128
	// MaxImageEnv is the largest number of Image.Env items.
	MaxImageEnv = 4096
	// MaxEnvItem is the largest Image.Env item in bytes.
	MaxEnvItem = 128 << 10
	// MaxReviewPrune is the largest number of Spec.ReviewPrune items.
	MaxReviewPrune = guestproto.MaxReviewPrune
	// MaxLayers is the largest number of layers of UnpackLayers and
	// BuildDisk.
	MaxLayers = 1000
	// MaxExclude is the largest number of ExportOptions.Exclude paths.
	MaxExclude = 1024
	// MaxReviewPaths is the largest number of paths of ReviewGet.
	MaxReviewPaths = guestproto.MaxReviewGetPaths
	// MaxSkipped is the largest number of ExportStats.Skipped paths that
	// the protocol carries. The plug-in drops the paths after this number,
	// and also after maxSkippedBytes bytes of paths.
	MaxSkipped = 4096
	// MaxText is the largest text of a reply, for example Check.Reason,
	// Status.Message or an error message. Longer text is cut.
	MaxText = 1024
	// MaxDetails is the largest number of Check.Details. The plug-in
	// drops the details after this number.
	MaxDetails = 64
	// MaxLimited is the largest number of Check.Limited items.
	MaxLimited = 32
	// MaxCapabilities is the largest number of Info.Capabilities.
	MaxCapabilities = 32
	// MaxStopTimeout is the longest timeout of Stop.
	MaxStopTimeout = 24 * time.Hour

	// maxWord is the largest kind, capability, Check.Limited item or
	// Check.Details key.
	maxWord = 64
	// maxRef is the largest Image.Ref and Image.Digest.
	maxRef = 1024
	// maxVersion is the largest Info.Version and Host.Version.
	maxVersion = 128
	// maxLayerText is the largest Layer.Digest and Layer.MediaType.
	maxLayerText = 256
	// maxSkippedBytes is the largest total size of the ExportStats.Skipped
	// paths of a reply, so that the reply stays below MaxReplySize.
	maxSkippedBytes = 512 << 10
)

// Guest paths of the files that a plug-in writes into the guest before it
// starts. They are the same as for the built-in drivers.
const (
	// GuestConfigPath is the guest path of Spec.GuestConfigJSON.
	GuestConfigPath = guestproto.ConfigPath
	// GuestCACertPath is the guest path of Spec.CACertPEM.
	GuestCACertPath = guestproto.CACertPath
)

// Spec is everything that a plug-in needs to start a sandbox.
type Spec struct {
	// ID is the sandbox ID: 12 lower-case hex digits.
	ID string
	// Name is the sandbox name: 1 to 63 letters, digits, "-" and ".". It
	// becomes the host name of the guest.
	Name  string
	Image Image
	// Mounts are the workspace mounts and the extra mounts, primary
	// first.
	Mounts  []Mount
	Shadows []Shadow
	// Resources are the limits.
	Resources Resources
	// GuestConfigJSON is the guest configuration, a JSON object. The
	// plug-in writes it to GuestConfigPath in the guest.
	GuestConfigJSON []byte
	// CACertPEM is the CA certificate of the gateway. The plug-in writes
	// it to GuestCACertPath in the guest.
	CACertPEM []byte
	// DataDir is the persistent folder of the sandbox (its disk). It is
	// Host.SandboxDataDir of the ID.
	DataDir string
	// RuntimeDir is the runtime folder of the sandbox (sockets). It is
	// Host.SandboxRuntimeDir of the ID. The sockets of Endpoints must be
	// in this folder.
	RuntimeDir string
	// Docker turns on Docker Engine support in the guest.
	Docker bool
	// ReviewPrune is the prune list of the review overlay. Before it
	// mounts the overlay, the plug-in removes each upper entry of the list
	// whose type, SHA-256 or link target is still the same.
	ReviewPrune []ReviewPrune
}

// Image is the template image of a sandbox.
type Image struct {
	Ref    string
	Digest string
	// RootfsDir is the unpacked, read-only root file system of the
	// template. All sandboxes of the template share it.
	RootfsDir string
	// Env is the image environment, KEY=VALUE.
	Env []string
	// BaseDisk is the read-only base disk of the template. Only a
	// plug-in with CapBaseDisk gets it.
	BaseDisk string
}

// Mount is a host folder in the guest.
type Mount struct {
	// Source is the absolute host path.
	Source string
	// Destination is the absolute guest path. It is not "/".
	Destination string
	ReadOnly    bool
	// Review tells that the mount is the lower layer of the review
	// overlay at Destination. Only Mounts[0] can have it, and it is also
	// ReadOnly.
	Review bool
}

// Shadow puts a sandbox-local folder or file over a guest path.
type Shadow struct {
	// GuestPath is the absolute guest path.
	GuestPath string
	// HostDir is the sandbox-local host folder that holds the data. With
	// File, it is the file with the data.
	HostDir string
	// File tells that the shadow is a file, for example over a .env file
	// that holds a secret. Only a plug-in with CapShadowFile gets it. When
	// a host program replaces the file, the driver must put the shadow over
	// the new file at once. When it cannot cover the path, Start must fail.
	File bool
}

// Resources are the limits of a sandbox. Zero means no limit.
type Resources struct {
	CPUs        int
	MemoryBytes int64
	DiskBytes   int64
}

// ReviewPrune is one item of the prune list of the review overlay.
type ReviewPrune struct {
	// Path is relative to the workspace.
	Path string
	// Type is the entry type, for example "file".
	Type   string
	SHA256 string
	Link   string
}

// Check is the result of an availability check.
type Check struct {
	Available bool
	// Reason tells why the backend is not available.
	Reason string
	// Limited are the features that do not work on this host.
	Limited []string
	Details map[string]string
}

// State is the run state of a sandbox.
type State string

// States.
const (
	StateRunning State = "running"
	StateStopped State = "stopped"
)

// Status is the run status of a sandbox.
type Status struct {
	State     State
	HelperPID int
	GuestPID  int
	// StartedAt is zero when the plug-in does not know it.
	StartedAt time.Time
	Message   string
	// LimitsApplied tells if the CPU, memory and process limits apply to
	// this run of a running sandbox. Nil means that the plug-in does not
	// know.
	LimitsApplied *bool
}

// Endpoints are the sockets of a running sandbox. Each one is an absolute
// path in the runtime folder of the sandbox, with no control character.
type Endpoints struct {
	// HelperSocket is the socket of the helper (the helper protocol).
	HelperSocket string
	// GuestSocket is the socket of the guest agent (the guest protocol).
	GuestSocket string
}

// ExportOptions are the options of ChangeExporter.ExportChanges.
type ExportOptions struct {
	// Exclude are the guest paths to leave out of the layer.
	Exclude []string
	// MaxBytes is the largest size of the tar stream. Zero means no limit.
	MaxBytes int64
	// MaxEntries is the largest number of tar entries. Zero means no
	// limit.
	MaxEntries int64
}

// ExportStats are the counts of ChangeExporter.ExportChanges.
type ExportStats struct {
	Entries int64
	Bytes   int64
	// Skipped are the guest paths that the export left out. They come
	// from the sandbox and are untrusted.
	Skipped []string
}

// Layer is one layer blob of a template image, for DiskBuilder.
type Layer struct {
	// Path is the blob file. The plug-in must only read it.
	Path string
	// Digest is the digest of the blob, "sha256:...".
	Digest string
	// MediaType is the OCI media type of the blob.
	MediaType string
	// Size is the length of the blob file in bytes.
	Size int64
}

// ValidID tells if id is a sandbox ID: 12 lower-case hex digits.
func ValidID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validName accepts the sandbox names of the daemon: 1 to 63 letters,
// digits, "-" and ".".
func validName(n string) bool {
	if n == "" || len(n) > 63 {
		return false
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// validWord accepts a kind, a capability, a Check.Limited item or a
// Check.Details key: 1 to 64 lower-case letters, digits, "-", "_" and
// ".", and the first character is a letter.
func validWord(s string) bool {
	if s == "" || len(s) > maxWord || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// errInvalid marks an error of a bad request or a bad reply.
type errInvalid struct{ msg string }

func (e *errInvalid) Error() string { return e.msg }

func invalidf(format string, args ...any) error {
	return &errInvalid{msg: fmt.Sprintf(format, args...)}
}

// checkText checks a string of a request: valid UTF-8, no NUL byte and at
// most max bytes. The error does not hold the string.
func checkText(what, s string, max int) error {
	switch {
	case len(s) > max:
		return invalidf("%s has %d bytes; the limit is %d", what, len(s), max)
	case !utf8.ValidString(s):
		return invalidf("%s is not valid UTF-8", what)
	case strings.IndexByte(s, 0) >= 0:
		return invalidf("%s has a NUL byte", what)
	}
	return nil
}

// checkHostPath checks an absolute host path that is not the root folder.
// With empty, the path can also be empty.
func checkHostPath(what, p string, empty bool) error {
	if p == "" && empty {
		return nil
	}
	if err := checkText(what, p, MaxPath); err != nil {
		return err
	}
	if c := filepath.Clean(p); !filepath.IsAbs(p) || filepath.Dir(c) == c {
		return invalidf("%s must be an absolute path that is not the root folder", what)
	}
	return nil
}

// checkReplyPath checks a host path of a reply: an absolute path that is
// not the root folder, with no rune that cleanText replaces. The daemon
// connects to the path or opens it, so the client cannot clean it, and it
// must be safe to show in a log or an error.
func checkReplyPath(what, p string) error {
	if err := checkHostPath(what, p, false); err != nil {
		return err
	}
	if strings.IndexFunc(p, unsafeRune) >= 0 {
		return invalidf("%s has a control character", what)
	}
	return nil
}

// checkGuestPath checks an absolute, clean guest path (with "/") that is
// not "/".
func checkGuestPath(what, p string) error {
	if err := checkText(what, p, MaxPath); err != nil {
		return err
	}
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
		return invalidf("%s must be an absolute, clean guest path that is not /", what)
	}
	return nil
}

// Validate checks the spec. The daemon checks it before it sends the
// spec, and the plug-in checks it again before it calls the driver. The
// error does not hold the guest configuration or the CA certificate.
func (s *Spec) Validate() error {
	if s == nil {
		return invalidf("no sandbox spec")
	}
	if !ValidID(s.ID) {
		return invalidf("the sandbox ID must be 12 lower-case hex digits")
	}
	if !validName(s.Name) {
		return invalidf("the sandbox name must be 1 to 63 letters, digits, \"-\" and \".\"")
	}
	if err := s.Image.validate(); err != nil {
		return err
	}
	if len(s.Mounts) > MaxMounts {
		return invalidf("the spec has %d mounts; the limit is %d", len(s.Mounts), MaxMounts)
	}
	for i, m := range s.Mounts {
		if err := checkHostPath(fmt.Sprintf("the source of mount %d", i), m.Source, false); err != nil {
			return err
		}
		if err := checkGuestPath(fmt.Sprintf("the destination of mount %d", i), m.Destination); err != nil {
			return err
		}
		if m.Review && (i != 0 || !m.ReadOnly) {
			return invalidf("mount %d: only the first mount can be the lower layer of the review overlay, and it must be read-only", i)
		}
	}
	if len(s.Shadows) > MaxShadows {
		return invalidf("the spec has %d shadows; the limit is %d", len(s.Shadows), MaxShadows)
	}
	for i, sh := range s.Shadows {
		if err := checkGuestPath(fmt.Sprintf("the guest path of shadow folder %d", i), sh.GuestPath); err != nil {
			return err
		}
		if err := checkHostPath(fmt.Sprintf("the host folder of shadow folder %d", i), sh.HostDir, false); err != nil {
			return err
		}
	}
	r := s.Resources
	if r.CPUs < 0 || r.MemoryBytes < 0 || r.DiskBytes < 0 {
		return invalidf("the resource limits cannot be negative")
	}
	if len(s.GuestConfigJSON) > MaxGuestConfig {
		return invalidf("the guest configuration has %d bytes; the limit is %d", len(s.GuestConfigJSON), MaxGuestConfig)
	}
	if len(s.GuestConfigJSON) > 0 && !jsonObject(s.GuestConfigJSON) {
		return invalidf("the guest configuration is not a JSON object")
	}
	if len(s.CACertPEM) > MaxCACert {
		return invalidf("the CA certificate has %d bytes; the limit is %d", len(s.CACertPEM), MaxCACert)
	}
	if err := checkHostPath("the data folder", s.DataDir, true); err != nil {
		return err
	}
	if err := checkHostPath("the runtime folder", s.RuntimeDir, true); err != nil {
		return err
	}
	if len(s.ReviewPrune) > MaxReviewPrune {
		return invalidf("the prune list has %d items; the limit is %d", len(s.ReviewPrune), MaxReviewPrune)
	}
	if len(s.ReviewPrune) > 0 && (len(s.Mounts) == 0 || !s.Mounts[0].Review) {
		return invalidf("the spec has a prune list but no review overlay")
	}
	for i, p := range s.ReviewPrune {
		if err := checkText(fmt.Sprintf("the path of prune item %d", i), p.Path, MaxPath); err != nil {
			return err
		}
		if err := checkText(fmt.Sprintf("the link target of prune item %d", i), p.Link, MaxPath); err != nil {
			return err
		}
		gp := guestproto.ReviewPrune{Path: p.Path, Type: p.Type, SHA256: p.SHA256, Link: p.Link}
		if err := guestproto.CheckReviewPrune(gp); err != nil {
			return invalidf("prune item %d: %v", i, err)
		}
	}
	return nil
}

func (im *Image) validate() error {
	if err := checkText("the image reference", im.Ref, maxRef); err != nil {
		return err
	}
	if err := checkText("the image digest", im.Digest, maxRef); err != nil {
		return err
	}
	if err := checkHostPath("the root file system folder", im.RootfsDir, true); err != nil {
		return err
	}
	if err := checkHostPath("the base disk", im.BaseDisk, true); err != nil {
		return err
	}
	if len(im.Env) > MaxImageEnv {
		return invalidf("the image environment has %d items; the limit is %d", len(im.Env), MaxImageEnv)
	}
	for i, e := range im.Env {
		if err := checkText(fmt.Sprintf("image environment item %d", i), e, MaxEnvItem); err != nil {
			return err
		}
		if k, _, ok := strings.Cut(e, "="); !ok || k == "" {
			return invalidf("image environment item %d is not KEY=VALUE", i)
		}
	}
	return nil
}

// jsonObject tells if b is valid JSON with an object at the top.
func jsonObject(b []byte) bool {
	t := bytes.TrimLeft(b, " \t\r\n")
	return len(t) > 0 && t[0] == '{' && json.Valid(b)
}

// Validate checks the options. The daemon checks them before it sends
// them, and the plug-in checks them again before it calls the driver.
func (o *ExportOptions) Validate() error {
	if len(o.Exclude) > MaxExclude {
		return invalidf("the export has %d excluded paths; the limit is %d", len(o.Exclude), MaxExclude)
	}
	for i, p := range o.Exclude {
		if err := checkGuestPath(fmt.Sprintf("excluded path %d", i), p); err != nil {
			return err
		}
	}
	if o.MaxBytes < 0 || o.MaxEntries < 0 {
		return invalidf("the export limits cannot be negative")
	}
	return nil
}

// checkLayers checks the layer blob files of UnpackLayers and the target
// folder.
func checkLayers(layers []string, dst string) error {
	if len(layers) == 0 {
		return invalidf("no layers to unpack")
	}
	if len(layers) > MaxLayers {
		return invalidf("the image has %d layers; the limit is %d", len(layers), MaxLayers)
	}
	for i, l := range layers {
		if err := checkHostPath(fmt.Sprintf("layer %d", i), l, false); err != nil {
			return err
		}
	}
	return checkHostPath("the target folder", dst, false)
}

// checkDiskLayers checks the layers and the disk file of BuildDisk.
func checkDiskLayers(layers []Layer, dst string) error {
	if len(layers) == 0 {
		return invalidf("no layers for the disk")
	}
	if len(layers) > MaxLayers {
		return invalidf("the image has %d layers; the limit is %d", len(layers), MaxLayers)
	}
	for i, l := range layers {
		if err := checkHostPath(fmt.Sprintf("layer %d", i), l.Path, false); err != nil {
			return err
		}
		if err := checkText(fmt.Sprintf("the digest of layer %d", i), l.Digest, maxLayerText); err != nil {
			return err
		}
		if err := checkText(fmt.Sprintf("the media type of layer %d", i), l.MediaType, maxLayerText); err != nil {
			return err
		}
		if l.Size < 0 {
			return invalidf("layer %d has a negative size", i)
		}
	}
	return checkHostPath("the disk file", dst, false)
}

// checkReviewPaths checks the paths of ReviewGet: relative to the
// workspace, with no NUL byte.
func checkReviewPaths(paths []string) error {
	if len(paths) > MaxReviewPaths {
		return invalidf("the request has %d paths; the limit is %d", len(paths), MaxReviewPaths)
	}
	for i, p := range paths {
		if p == "" {
			return invalidf("path %d is empty", i)
		}
		if err := checkText(fmt.Sprintf("path %d", i), p, MaxPath); err != nil {
			return err
		}
	}
	return nil
}
