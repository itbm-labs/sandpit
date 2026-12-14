package orgpolicy

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aead.dev/minisign"
)

// The files of the organisation policy folder.
const (
	// PolicyFile is the policy document.
	PolicyFile = "org-policy.yaml"
	// SignatureFile is the minisign signature of PolicyFile.
	SignatureFile = "org-policy.yaml.minisig"
	// KeysDir is the folder of the trusted public keys. Each key is a
	// minisign public key file with the extension KeySuffix.
	KeysDir = "keys"
	// KeySuffix is the extension of a public key file.
	KeySuffix = ".pub"
)

// Limits of the files of a bundle.
const (
	// MaxSignature is the largest signature file in bytes.
	MaxSignature = 4 << 10
	// MaxKey is the largest public key file in bytes.
	MaxKey = 4 << 10
	// MaxKeys is the largest number of trusted public keys.
	MaxKeys = 16

	// maxDirEntries limits the entries that Load reads from a folder.
	maxDirEntries = 1024
	// maxErrText limits the text of a Status error.
	maxErrText = 512
)

// CommentPrefix is the start of the trusted comment of each signature of
// a bundle. It keeps a signature of another file that the same key signs
// from being used as a bundle signature.
const CommentPrefix = "sandpit-org-policy"

// State is the state of the organisation policy.
type State string

// States. The values are the states of events.OrgPolicyEvent.
const (
	// StateNone: there is no organisation policy. The folder is missing
	// or has no part of a bundle.
	StateNone State = "none"
	// StateActive: the bundle is valid, and the daemon applies it.
	StateActive State = "active"
	// StateInvalid: a part of the bundle is there, but the bundle is not
	// valid. The daemon fails closed.
	StateInvalid State = "invalid"
	// StateExpired: the bundle is valid but expired. The daemon fails
	// closed.
	StateExpired State = "expired"
)

// Errors of VerifyBundle and Load. Each other error of a bundle that is
// not valid wraps ErrInvalid.
var (
	// ErrInvalid tells that the bundle is not valid.
	ErrInvalid = errors.New("the organisation policy is not valid")
	// ErrExpired tells that the bundle is valid, but expired.
	ErrExpired = errors.New("the organisation policy expired")
)

// Status tells the state of the organisation policy. It never holds a
// secret: a bundle has none.
type Status struct {
	State State `json:"state"`
	// Dir is the folder of the bundle.
	Dir string `json:"dir"`
	// Name, Serial, Issued, Expires and KeyID describe a verified
	// bundle (StateActive and StateExpired).
	Name    string    `json:"name,omitempty"`
	Serial  int64     `json:"serial,omitempty"`
	Issued  time.Time `json:"issued,omitzero"`
	Expires time.Time `json:"expires,omitzero"`
	// KeyID is the ID of the minisign key that signed the bundle, as 16
	// hex digits.
	KeyID string `json:"key_id,omitempty"`
	// Digest is the SHA-256 digest of the policy file:
	// "sha256:<64 hex digits>".
	Digest string `json:"digest,omitempty"`
	// Error tells why the bundle is not valid or why it is expired.
	Error string `json:"error,omitempty"`
}

// ExpiresSoon tells if the bundle is active and expires in less than
// ExpiryWarning (7 days) after now.
func (s Status) ExpiresSoon(now time.Time) bool {
	return s.State == StateActive && s.Expires.Sub(now) < ExpiryWarning
}

// FailClosed tells if the daemon must fail closed: the bundle is not valid
// or expired.
func (s Status) FailClosed() bool { return s.State == StateInvalid || s.State == StateExpired }

// Bundle is a verified organisation policy.
type Bundle struct {
	// Doc is the policy document.
	Doc Document
	// KeyID is the ID of the key that signed the bundle, as 16 hex
	// digits.
	KeyID string
	// Digest is the SHA-256 digest of the policy file:
	// "sha256:<64 hex digits>".
	Digest string
	// Comment is the trusted comment of the signature, cleaned.
	Comment string
}

// status returns the status of a verified bundle.
func (b *Bundle) status(dir string, state State) Status {
	m := b.Doc.Metadata
	return Status{
		State: state, Dir: dir, Name: m.Name, Serial: m.Serial,
		Issued: m.Issued, Expires: m.Expires, KeyID: b.KeyID, Digest: b.Digest,
	}
}

// PublicKey is a trusted minisign public key.
type PublicKey struct {
	key minisign.PublicKey
}

// ID returns the key ID as 16 upper case hex digits, the form that the
// minisign tool shows.
func (k PublicKey) ID() string { return keyID(k.key.ID()) }

// String returns the key in the base64 form of a minisign public key file.
func (k PublicKey) String() string { return k.key.String() }

// MarshalText returns the minisign public key file of the key.
func (k PublicKey) MarshalText() ([]byte, error) {
	b, err := k.key.MarshalText()
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// keyID formats a key ID.
func keyID(id uint64) string { return fmt.Sprintf("%016X", id) }

// keyLineLen is the length of the base64 line of a minisign public key:
// 2 bytes of algorithm, 8 bytes of key ID and 32 bytes of key.
var keyLineLen = base64.StdEncoding.EncodedLen(2 + 8 + 32)

// ParsePublicKey reads a minisign public key file: an optional line
// "untrusted comment: ..." and one line of base64. The key must be an
// Ed25519 key, as minisign makes.
func ParsePublicKey(data []byte) (PublicKey, error) {
	if len(data) > MaxKey {
		return PublicKey{}, fmt.Errorf("the key file has more than %d bytes", MaxKey)
	}
	lines, err := fileLines(data)
	if err != nil {
		return PublicKey{}, fmt.Errorf("the key file %w", err)
	}
	if len(lines) == 2 {
		if !strings.HasPrefix(lines[0], "untrusted comment: ") {
			return PublicKey{}, errors.New(`the first line of the key file must start with "untrusted comment: "`)
		}
		lines = lines[1:]
	}
	if len(lines) != 1 || len(lines[0]) != keyLineLen {
		return PublicKey{}, errors.New("the key file is not a minisign public key: it must have an untrusted comment line and one line of base64")
	}
	var k minisign.PublicKey
	if err := k.UnmarshalText([]byte(lines[0])); err != nil {
		return PublicKey{}, fmt.Errorf("the key file is not a minisign public key: %s", cleanText(strings.TrimPrefix(err.Error(), "minisign: "), 120))
	}
	return PublicKey{key: k}, nil
}

// fileLines splits a small text file into its lines. A last newline is
// allowed, and "\r\n" ends a line too. An empty line, a control character
// or bad UTF-8 is an error.
func fileLines(data []byte) ([]string, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("is not valid UTF-8")
	}
	s := strings.TrimSuffix(string(data), "\n")
	s = strings.TrimSuffix(s, "\r")
	if s == "" {
		return nil, errors.New("is empty")
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 4 {
		return nil, errors.New("has too many lines")
	}
	for i, l := range lines {
		l = strings.TrimSuffix(l, "\r")
		if l == "" {
			return nil, errors.New("has an empty line")
		}
		for _, r := range l {
			if unicode.IsControl(r) && r != '\t' {
				return nil, errors.New("has a control character")
			}
		}
		lines[i] = l
	}
	return lines, nil
}

// signature is a parsed minisign signature file.
type signature struct {
	sig     minisign.Signature
	comment string
}

// parseSignature reads a minisign signature file: the untrusted comment,
// the signature, the trusted comment and the signature of the trusted
// comment, each on one line.
func parseSignature(data []byte) (signature, error) {
	if len(data) > MaxSignature {
		return signature{}, fmt.Errorf("%s has more than %d bytes", SignatureFile, MaxSignature)
	}
	lines, err := fileLines(data)
	if err != nil {
		return signature{}, fmt.Errorf("%s %w", SignatureFile, err)
	}
	if len(lines) != 4 {
		return signature{}, fmt.Errorf("%s is not a minisign signature: it must have 4 lines", SignatureFile)
	}
	var s minisign.Signature
	if err := s.UnmarshalText([]byte(strings.Join(lines, "\n"))); err != nil {
		return signature{}, fmt.Errorf("%s is not a minisign signature: %s", SignatureFile, cleanText(strings.TrimPrefix(err.Error(), "minisign: "), 120))
	}
	return signature{sig: s, comment: s.TrustedComment}, nil
}

// VerifyBundle checks a bundle: the signature of doc with one of keys, the
// trusted comment, the document (ParseDocument) and the times against now.
// It does not check the owner of the files: Load does. It never parses doc
// before the signature check passes.
//
// For a bundle that is valid but expired, VerifyBundle returns the bundle
// and an error that wraps ErrExpired. Each other error wraps ErrInvalid.
func VerifyBundle(doc, sig []byte, keys []PublicKey, now time.Time) (*Bundle, error) {
	b, err := verifyBundle(doc, sig, keys, now)
	if err != nil && !errors.Is(err, ErrExpired) {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return b, err
}

func verifyBundle(doc, sig []byte, keys []PublicKey, now time.Time) (*Bundle, error) {
	if len(doc) > MaxDocument {
		return nil, fmt.Errorf("%s has more than %d bytes", PolicyFile, MaxDocument)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("there is no trusted key in %s", KeysDir)
	}
	if len(keys) > MaxKeys {
		return nil, fmt.Errorf("%s has %d keys; the limit is %d", KeysDir, len(keys), MaxKeys)
	}
	s, err := parseSignature(sig)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(keys, func(k PublicKey) bool { return k.key.ID() == s.sig.KeyID })
	if i < 0 {
		return nil, fmt.Errorf("the key that signed %s (key ID %s) is not a trusted key in %s", PolicyFile, keyID(s.sig.KeyID), KeysDir)
	}
	text, _ := s.sig.MarshalText()
	if !minisign.Verify(keys[i].key, doc, text) {
		return nil, fmt.Errorf("the signature in %s does not match %s", SignatureFile, PolicyFile)
	}
	if c := s.comment; c != CommentPrefix && !strings.HasPrefix(c, CommentPrefix+" ") {
		return nil, fmt.Errorf("the trusted comment of the signature must start with %q; sign the policy with: sandpit policy org sign", CommentPrefix)
	}
	d, err := ParseDocument(doc)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(doc)
	b := &Bundle{
		Doc:     *d,
		KeyID:   keys[i].ID(),
		Digest:  "sha256:" + hex.EncodeToString(sum[:]),
		Comment: cleanText(s.comment, 256),
	}
	m := d.Metadata
	if m.Issued.After(now.Add(ClockSkew)) {
		return nil, fmt.Errorf("the policy is issued at %s, which is in the future; check the clock of this computer", m.Issued.Format(time.RFC3339))
	}
	if now.After(m.Expires.Add(ClockSkew)) {
		return b, fmt.Errorf("%w on %s; ask your administrator for a new bundle", ErrExpired, m.Expires.Format(time.RFC3339))
	}
	return b, nil
}

// Load reads and checks the bundle in the folder dir, and returns the
// bundle and its status. It needs no other state:
//
//   - A folder that does not exist, or that has no part of a bundle,
//     gives StateNone and a nil bundle.
//   - A bundle that fails a check gives StateInvalid and a nil bundle.
//     The checks are the owner of the folders and files (CheckOwner),
//     the size limits, the parts that must be there, the signature, the
//     trusted comment and the document.
//   - A valid bundle that expired gives StateExpired and the bundle.
//   - A valid bundle gives StateActive and the bundle.
//
// Load does not compare the serial with an earlier bundle: the Watcher
// does.
func Load(dir string, now time.Time) (*Bundle, Status) {
	return load(dir, now, rootOnly)
}

func load(dir string, now time.Time, rule ownerRule) (*Bundle, Status) {
	st := Status{State: StateNone, Dir: dir}
	invalid := func(err error) (*Bundle, Status) {
		st.State = StateInvalid
		st.Error = cleanText(err.Error(), maxErrText)
		return nil, st
	}
	if !filepath.IsAbs(dir) {
		return invalid(fmt.Errorf("the organisation policy folder %q is not an absolute path", dir))
	}
	present, err := partsPresent(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, st
	case err != nil:
		return invalid(err)
	case !present:
		return nil, st
	}
	real, err := rule.checkDir(dir)
	if err != nil {
		return invalid(err)
	}
	keys, err := readKeys(real, rule)
	if err != nil {
		return invalid(err)
	}
	doc, err := readPart(real, PolicyFile, MaxDocument, rule)
	if err != nil {
		return invalid(err)
	}
	sig, err := readPart(real, SignatureFile, MaxSignature, rule)
	if err != nil {
		return invalid(err)
	}
	b, err := verifyBundle(doc, sig, keys, now)
	switch {
	case errors.Is(err, ErrExpired):
		st = b.status(dir, StateExpired)
		st.Error = cleanText(err.Error(), maxErrText)
		return b, st
	case err != nil:
		return invalid(err)
	}
	return b, b.status(dir, StateActive)
}

// partsPresent tells if the folder has a part of a bundle: the policy
// file, the signature file or a key file. It returns an error that wraps
// fs.ErrNotExist when the folder does not exist.
func partsPresent(dir string) (bool, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		return false, fmt.Errorf("read the organisation policy folder: %w", err)
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s is not a folder", cleanText(dir, 200))
	}
	names, err := readDirNames(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		return false, fmt.Errorf("read the organisation policy folder: %w", err)
	}
	// The case of a name does not matter here. A file system of macOS or
	// Windows can ignore the case, so a part with other letter case is a
	// part of the bundle there. On other systems, such a name makes the
	// bundle invalid, not absent.
	find := func(list []string, want string) (string, bool) {
		i := slices.IndexFunc(list, func(n string) bool { return strings.EqualFold(n, want) })
		if i < 0 {
			return "", false
		}
		return list[i], true
	}
	if _, ok := find(names, PolicyFile); ok {
		return true, nil
	}
	if _, ok := find(names, SignatureFile); ok {
		return true, nil
	}
	keys, ok := find(names, KeysDir)
	if !ok {
		return false, nil
	}
	keyNames, err := readDirNames(filepath.Join(dir, keys))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		// The keys folder is there, but the daemon cannot read it.
		return true, nil
	}
	return slices.ContainsFunc(keyNames, isKeyName), nil
}

// isKeyName tells if a file name is the name of a key file. The case of
// the extension does not matter, as on the file systems of macOS and
// Windows.
func isKeyName(name string) bool {
	n := len(name) - len(KeySuffix)
	return n > 0 && strings.EqualFold(name[n:], KeySuffix) && !strings.HasPrefix(name, ".")
}

// readDirNames returns the names in a folder, at most maxDirEntries.
func readDirNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(maxDirEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(names) > maxDirEntries {
		return nil, fmt.Errorf("the folder %s has more than %d entries", cleanText(dir, 200), maxDirEntries)
	}
	return names, nil
}

// readKeys reads the trusted keys in the keys folder.
func readKeys(dir string, rule ownerRule) ([]PublicKey, error) {
	kdir := filepath.Join(dir, KeysDir)
	if err := rule.checkSubdir(kdir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the folder %s of the trusted keys is missing", KeysDir)
		}
		return nil, err
	}
	names, err := readDirNames(kdir)
	if err != nil {
		return nil, fmt.Errorf("read the folder %s: %w", KeysDir, err)
	}
	names = slices.DeleteFunc(names, func(n string) bool { return !isKeyName(n) })
	slices.Sort(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("the folder %s has no key file (*%s)", KeysDir, KeySuffix)
	}
	if len(names) > MaxKeys {
		return nil, fmt.Errorf("the folder %s has %d key files; the limit is %d", KeysDir, len(names), MaxKeys)
	}
	keys := make([]PublicKey, 0, len(names))
	for _, n := range names {
		data, err := readPart(kdir, n, MaxKey, rule)
		if err != nil {
			return nil, err
		}
		k, err := ParsePublicKey(data)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", KeysDir, cleanText(n, 100), err)
		}
		if j := slices.IndexFunc(keys, func(o PublicKey) bool { return o.key.ID() == k.key.ID() }); j >= 0 && !keys[j].key.Equal(k.key) {
			return nil, fmt.Errorf("%s has two different keys with the key ID %s", KeysDir, k.ID())
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// readPart reads one file of the bundle, with its owner check and its size
// limit.
func readPart(dir, name string, limit int64, rule ownerRule) ([]byte, error) {
	f, err := rule.openFile(filepath.Join(dir, name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s is missing", cleanText(name, 100))
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", cleanText(name, 100), err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s has more than %d bytes", cleanText(name, 100), limit)
	}
	return data, nil
}

// cleanText makes text safe to show: it replaces control characters, bidi
// controls and bad UTF-8 with spaces. It cuts the text to at most max
// bytes and then adds "..." to show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
