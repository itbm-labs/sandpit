package update

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// statementHeader is the first line of each statement. It makes a
// statement different from each other message that the release key
// signs: the artefact signature of the Wails updater signs a raw SHA-256
// digest of 32 bytes.
const statementHeader = "sandpit-desktop-update 1"

// MaxVersion is the longest version in bytes that a manifest can give.
const MaxVersion = 64

// MaxFilename is the longest artefact file name in bytes that a manifest
// can give.
const MaxFilename = 255

// validFilename tells if name is a file name with no folder: 1 to
// MaxFilename bytes of UTF-8 text, not "." or "..", with no slash, no
// backslash and no control characters.
func validFilename(name string) bool {
	if name == "" || len(name) > MaxFilename || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// versionRe matches a semantic version 2.0.0 with no "v" in front, for
// example "1.2.3", "1.3.0-beta.1" or "1.2.3+build.5".
var versionRe = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)` +
	`(-(0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(\.(0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*)?` +
	`(\+[0-9a-zA-Z-]+(\.[0-9a-zA-Z-]+)*)?$`)

// ValidVersion tells if v is a release version: a semantic version with
// no "v" in front and at most MaxVersion bytes.
func ValidVersion(v string) bool {
	return len(v) <= MaxVersion && versionRe.MatchString(v)
}

// Platforms and Arches are the operating systems and the processor
// architectures that a manifest can name. They are the values of
// runtime.GOOS and runtime.GOARCH for the builds of the app.
var (
	Platforms = []string{"darwin", "linux", "windows"}
	Arches    = []string{"amd64", "arm64"}
)

func known(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// Statement is what the release key signs for one artefact of a release,
// in addition to the SHA-256 digest of the artefact. The statement binds
// the digest to the channel, the version, the platform, the file name
// and the notes of the release, so that a changed manifest cannot give a
// signed artefact to another channel or as another version, or change
// how the updater installs it.
type Statement struct {
	Channel  string
	Version  string
	Platform string
	Arch     string
	// Filename is the file name of the artefact. The Wails updater uses
	// it to find if the artefact is an archive (.zip, .tar.gz or .tgz)
	// that it must unpack.
	Filename string
	Size     int64
	// SHA256 is the digest of the artefact (32 bytes).
	SHA256 []byte
	// Notes are the release notes of the manifest.
	Notes string
}

// Check checks the fields of the statement.
func (s Statement) Check() error {
	switch {
	case !ValidChannel(s.Channel):
		return fmt.Errorf("the channel must be %s or %s", ChannelStable, ChannelBeta)
	case !ValidVersion(s.Version):
		return errors.New("the version is not a semantic version such as 1.2.3")
	case !known(Platforms, s.Platform):
		return fmt.Errorf("the platform must be one of %s", strings.Join(Platforms, ", "))
	case !known(Arches, s.Arch):
		return fmt.Errorf("the architecture must be one of %s", strings.Join(Arches, ", "))
	case !validFilename(s.Filename):
		return fmt.Errorf("the file name of the artefact must have from 1 to %d bytes, with no folder and no control characters", MaxFilename)
	case s.Size <= 0 || s.Size > MaxArtifactSize:
		return fmt.Errorf("the size of the artefact must be from 1 byte to %d bytes", int64(MaxArtifactSize))
	case len(s.SHA256) != sha256.Size:
		return errors.New("the digest is not a SHA-256 digest")
	}
	return nil
}

// Bytes returns the signed form of the statement. Check must pass first.
func (s Statement) Bytes() []byte {
	notes := sha256.Sum256([]byte(s.Notes))
	var b strings.Builder
	b.WriteString(statementHeader + "\n")
	b.WriteString("channel " + s.Channel + "\n")
	b.WriteString("version " + s.Version + "\n")
	b.WriteString("platform " + s.Platform + "\n")
	b.WriteString("arch " + s.Arch + "\n")
	b.WriteString("filename " + s.Filename + "\n")
	b.WriteString("size " + strconv.FormatInt(s.Size, 10) + "\n")
	b.WriteString("sha256 " + hex.EncodeToString(s.SHA256) + "\n")
	b.WriteString("notes-sha256 " + hex.EncodeToString(notes[:]) + "\n")
	return []byte(b.String())
}

// Sign signs the statement with the private release key.
func (s Statement) Sign(key ed25519.PrivateKey) ([]byte, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("the release key is not an ed25519 private key")
	}
	return ed25519.Sign(key, s.Bytes()), nil
}

// Verify checks the signature of the statement with the public release
// key.
func (s Statement) Verify(pub ed25519.PublicKey, sig []byte) error {
	if err := s.Check(); err != nil {
		return err
	}
	if len(pub) != ed25519.PublicKeySize {
		return ErrNoKey
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, s.Bytes(), sig) {
		return errors.New("the release signature does not agree with the release key of this app")
	}
	return nil
}

// ParsePublicKey reads a public release key: the standard base64 form of
// the 32 bytes of an ed25519 public key. "sandpit-update-manifest
// public-key" writes this form. An empty string gives ErrNoKey.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, ErrNoKey
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("the release key is not the base64 form of an ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}

// FormatPublicKey returns the form of a public release key that
// ParsePublicKey reads.
func FormatPublicKey(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

// decodeB64 decodes standard base64, with or without padding, as the
// endpoint provider of the Wails updater does.
func decodeB64(s string) ([]byte, bool) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, true
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, true
	}
	return nil, false
}
