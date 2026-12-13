package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Limits of a manifest.
const (
	// MaxManifest is the largest manifest in bytes that ParseManifest
	// reads.
	MaxManifest = 1 << 20
	// MaxArtifacts is the largest number of artefacts in a manifest.
	MaxArtifacts = 16
	// MaxNotes is the longest release notes text in bytes in a manifest.
	MaxNotes = 64 << 10
	// MaxArtifactSize is the largest artefact in bytes. The app refuses a
	// manifest that gives a larger size, and stops a download that sends
	// more bytes than the manifest gives.
	MaxArtifactSize = 512 << 20
	// MaxURL is the longest artefact URL in bytes.
	MaxURL = 2048
)

// SchemaVersion is the version of the Wails update manifest format that
// this package writes and reads.
const SchemaVersion = 1

// MetadataSignatures is the key in the metadata of a manifest that holds
// the statement signatures (see Statement). Its value is an object from
// "<platform>/<arch>" to the standard base64 form of the signature.
const MetadataSignatures = "sandpit.signatures"

// Algorithms of the artefact checks. The Wails updater computes the
// digest while it downloads, and checks the signature of the digest with
// the public release key.
const (
	DigestAlgo    = "sha256"
	SignatureAlgo = "ed25519"
)

// Manifest is the update manifest of one channel. It is the update
// manifest of the Wails updater (schema version 1), with the statement
// signatures in Metadata. The release job publishes one manifest for
// each channel: <channel>.json.
type Manifest struct {
	SchemaVersion int        `json:"schemaVersion"`
	Version       string     `json:"version"`
	Channel       string     `json:"channel"`
	Notes         string     `json:"notes,omitempty"`
	PublishedAt   string     `json:"publishedAt,omitempty"`
	Artifacts     []Artifact `json:"artifacts"`
	Metadata      Metadata   `json:"metadata"`
}

// Metadata is the metadata object of a manifest.
type Metadata struct {
	// Signatures maps "<platform>/<arch>" to the standard base64 form of
	// the signature of the statement of that artefact.
	Signatures map[string]string `json:"sandpit.signatures"`
}

// Artifact is one file of a release, for one platform and architecture.
// Filename is required: the Wails updater uses it to find if the file is
// an archive that it must unpack, so the statement signature binds it.
type Artifact struct {
	URL           string `json:"url"`
	Filename      string `json:"filename,omitempty"`
	Size          int64  `json:"size"`
	Platform      string `json:"platform"`
	Arch          string `json:"arch"`
	DigestAlgo    string `json:"digestAlgo"`
	Digest        string `json:"digest"`
	SignatureAlgo string `json:"signatureAlgo"`
	Signature     string `json:"signature"`
}

// Key returns "<platform>/<arch>", the key of the artefact in
// Metadata.Signatures.
func (a Artifact) Key() string { return a.Platform + "/" + a.Arch }

// SHA256 returns the digest of the artefact. ok is false when the digest
// is not the base64 form of a SHA-256 digest.
func (a Artifact) SHA256() (sum []byte, ok bool) {
	d, ok := decodeB64(a.Digest)
	return d, ok && len(d) == sha256.Size
}

// ParseManifest reads a manifest of at most MaxManifest bytes and checks
// its form with Check. It does not check the signatures: use Verify.
func ParseManifest(data []byte) (*Manifest, error) {
	if len(data) > MaxManifest {
		return nil, fmt.Errorf("the manifest has more than %d bytes", MaxManifest)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("the manifest is not valid JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("the manifest has data after the JSON object")
	}
	if err := m.Check(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Check checks the form of the manifest: the version, the channel, the
// artefacts and their digests, and that each artefact has a statement
// signature. It does not check the signatures.
func (m *Manifest) Check() error {
	if m.SchemaVersion != SchemaVersion {
		return fmt.Errorf("the manifest has the schema version %d, not %d", m.SchemaVersion, SchemaVersion)
	}
	if !ValidVersion(m.Version) {
		return errors.New("the version of the manifest is not a semantic version such as 1.2.3")
	}
	if !ValidChannel(m.Channel) {
		return fmt.Errorf("the channel of the manifest must be %s or %s", ChannelStable, ChannelBeta)
	}
	if len(m.Notes) > MaxNotes {
		return fmt.Errorf("the release notes have more than %d bytes", MaxNotes)
	}
	if m.PublishedAt != "" {
		if _, err := time.Parse(time.RFC3339, m.PublishedAt); err != nil {
			return errors.New("the publication time of the manifest is not an RFC 3339 time")
		}
	}
	if len(m.Artifacts) == 0 || len(m.Artifacts) > MaxArtifacts {
		return fmt.Errorf("the manifest must have from 1 to %d artefacts", MaxArtifacts)
	}
	seen := make(map[string]bool, len(m.Artifacts))
	for i, a := range m.Artifacts {
		if err := a.check(); err != nil {
			return fmt.Errorf("artefact %d: %w", i+1, err)
		}
		if seen[a.Key()] {
			return fmt.Errorf("artefact %d: the manifest has two artefacts for %s", i+1, a.Key())
		}
		seen[a.Key()] = true
		if _, ok := decodeB64(m.Metadata.Signatures[a.Key()]); !ok || m.Metadata.Signatures[a.Key()] == "" {
			return fmt.Errorf("artefact %d: the manifest has no release signature for %s", i+1, a.Key())
		}
	}
	if len(m.Metadata.Signatures) != len(m.Artifacts) {
		return errors.New("the manifest has release signatures for artefacts that it does not have")
	}
	return nil
}

func (a Artifact) check() error {
	if !known(Platforms, a.Platform) {
		return fmt.Errorf("the platform must be one of %s", strings.Join(Platforms, ", "))
	}
	if !known(Arches, a.Arch) {
		return fmt.Errorf("the architecture must be one of %s", strings.Join(Arches, ", "))
	}
	if err := CheckArtifactURL(a.URL); err != nil {
		return err
	}
	if !validFilename(a.Filename) {
		return fmt.Errorf("the file name must have from 1 to %d bytes, with no folder and no control characters", MaxFilename)
	}
	if a.Size <= 0 || a.Size > MaxArtifactSize {
		return fmt.Errorf("the size must be from 1 byte to %d bytes", int64(MaxArtifactSize))
	}
	if a.DigestAlgo != DigestAlgo || a.SignatureAlgo != SignatureAlgo {
		return fmt.Errorf("the algorithms must be %s and %s", DigestAlgo, SignatureAlgo)
	}
	if d, ok := decodeB64(a.Digest); !ok || len(d) != sha256.Size {
		return errors.New("the digest is not the base64 form of a SHA-256 digest")
	}
	if s, ok := decodeB64(a.Signature); !ok || len(s) != ed25519.SignatureSize {
		return errors.New("the signature is not the base64 form of an ed25519 signature")
	}
	return nil
}

// CheckArtifactURL checks the URL of an artefact: an absolute https URL
// with a host, with no user information and no fragment.
func CheckArtifactURL(raw string) error {
	if len(raw) > MaxURL {
		return fmt.Errorf("the artefact URL has more than %d bytes", MaxURL)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return errors.New("the artefact URL must be an https URL with no user information")
	}
	return nil
}

// Statement returns the statement of an artefact of the manifest. The
// artefact must pass the checks of Check.
func (m *Manifest) Statement(a Artifact) Statement {
	d, _ := decodeB64(a.Digest)
	return Statement{
		Channel:  m.Channel,
		Version:  m.Version,
		Platform: a.Platform,
		Arch:     a.Arch,
		Filename: a.Filename,
		Size:     a.Size,
		SHA256:   d,
		Notes:    m.Notes,
	}
}

// Verify checks the manifest with Check, and then each signature with
// the public release key: the artefact signature of the digest, which
// the Wails updater checks, and the statement signature, which this
// package checks.
func (m *Manifest) Verify(pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return ErrNoKey
	}
	if err := m.Check(); err != nil {
		return err
	}
	for i, a := range m.Artifacts {
		d, _ := decodeB64(a.Digest)
		s, _ := decodeB64(a.Signature)
		if !ed25519.Verify(pub, d, s) {
			return fmt.Errorf("artefact %d (%s): the artefact signature does not agree with the release key", i+1, a.Key())
		}
		sig, _ := decodeB64(m.Metadata.Signatures[a.Key()])
		if err := m.Statement(a).Verify(pub, sig); err != nil {
			return fmt.Errorf("artefact %d (%s): %w", i+1, a.Key(), err)
		}
	}
	return nil
}

// SignArtifact fills the digest, the algorithms and the artefact
// signature of a, and adds the statement signature of a to the metadata
// of m. sum is the SHA-256 digest of the file of a. Set m.Channel,
// m.Version, m.Notes and the URL, file name, size, platform and
// architecture of a first.
func (m *Manifest) SignArtifact(key ed25519.PrivateKey, a *Artifact, sum []byte) error {
	if len(key) != ed25519.PrivateKeySize {
		return errors.New("the release key is not an ed25519 private key")
	}
	if len(sum) != sha256.Size {
		return errors.New("the digest is not a SHA-256 digest")
	}
	a.DigestAlgo = DigestAlgo
	a.Digest = base64.StdEncoding.EncodeToString(sum)
	a.SignatureAlgo = SignatureAlgo
	a.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, sum))
	sig, err := m.Statement(*a).Sign(key)
	if err != nil {
		return err
	}
	if m.Metadata.Signatures == nil {
		m.Metadata.Signatures = map[string]string{}
	}
	m.Metadata.Signatures[a.Key()] = base64.StdEncoding.EncodeToString(sig)
	return nil
}
