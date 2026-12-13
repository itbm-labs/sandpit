package envfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"sync"
	"time"
)

// Limits of the trust store.
const (
	// MaxTrustFile is the largest trust store file that a TrustStore reads.
	MaxTrustFile = 4 << 20
	// MaxTrusted is the largest number of files in the trust store. When
	// Trust adds a file to a full store, it removes the file that the user
	// accepted first.
	MaxTrusted = 1024
	// trustVersion is the version of the trust store file.
	trustVersion = 1
)

// TrustState tells if the user accepted a file.
type TrustState int

// The trust states.
const (
	// TrustNew tells that the user did not accept the file before.
	TrustNew TrustState = iota
	// TrustChanged tells that the user accepted another version of the
	// file.
	TrustChanged
	// TrustTrusted tells that the user accepted this version of the file.
	TrustTrusted
)

// String returns the name of the state.
func (s TrustState) String() string {
	switch s {
	case TrustNew:
		return "new"
	case TrustChanged:
		return "changed"
	case TrustTrusted:
		return "trusted"
	}
	return fmt.Sprintf("TrustState(%d)", int(s))
}

// digestRE is the form of File.Digest and Plan.Digest.
var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// TrustStore keeps, for each absolute path of an environment file, the
// digest of the version that the user accepted. The store is a JSON file,
// usually paths.EnvTrustFile. A TrustStore is safe for use by more than one
// goroutine. Two processes that change the store at the same time can lose
// one change: then the user must accept that file again.
type TrustStore struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
}

// trustFile is the format of the store file.
type trustFile struct {
	Version int                    `json:"version"`
	Files   map[string]trustRecord `json:"files"`
}

// trustRecord is the entry of one environment file.
type trustRecord struct {
	SHA256    string    `json:"sha256"`
	TrustedAt time.Time `json:"trusted_at"`
}

// NewTrustStore returns the trust store in the file at path. The file is
// made at the first Trust.
func NewTrustStore(path string) *TrustStore {
	return &TrustStore{path: path, now: time.Now}
}

// Path returns the path of the store file.
func (t *TrustStore) Path() string { return t.path }

// Check tells if the user accepted the version of the environment file
// file that has the digest digest (Plan.Digest). The path must be
// absolute. A store file that is not valid gives an error: the caller must
// not trust the file then.
func (t *TrustStore) Check(file, digest string) (TrustState, error) {
	file, err := trustKey(file, digest, false)
	if err != nil {
		return TrustNew, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tf, err := t.read()
	if err != nil {
		return TrustNew, err
	}
	rec, ok := tf.Files[file]
	switch {
	case !ok:
		return TrustNew, nil
	case rec.SHA256 == digest:
		return TrustTrusted, nil
	}
	return TrustChanged, nil
}

// Trust records that the user accepted the version of file that has the
// digest digest. It replaces the store file atomically, with mode 0600.
func (t *TrustStore) Trust(file, digest string) error {
	file, err := trustKey(file, digest, false)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tf, err := t.read()
	if err != nil {
		return err
	}
	tf.Files[file] = trustRecord{SHA256: digest, TrustedAt: t.now().UTC().Truncate(time.Second)}
	prune(tf.Files, MaxTrusted)
	return t.write(tf)
}

// Forget removes file from the store. A file that is not in the store is
// not an error.
func (t *TrustStore) Forget(file string) error {
	file, err := trustKey(file, "", true)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tf, err := t.read()
	if err != nil {
		return err
	}
	if _, ok := tf.Files[file]; !ok {
		return nil
	}
	delete(tf.Files, file)
	return t.write(tf)
}

// trustKey checks the arguments and returns the clean path. Forget gives
// no digest.
func trustKey(file, digest string, forget bool) (string, error) {
	if !filepath.IsAbs(file) {
		return "", fmt.Errorf("the path of the environment file must be absolute: %s", quote(file, 256))
	}
	if !forget && !digestRE.MatchString(digest) {
		return "", errors.New("the digest of the environment file is not valid")
	}
	return filepath.Clean(file), nil
}

// prune removes the oldest entries until files has at most max entries.
func prune(files map[string]trustRecord, max int) {
	if len(files) <= max {
		return
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := files[keys[i]], files[keys[j]]
		if !a.TrustedAt.Equal(b.TrustedAt) {
			return a.TrustedAt.Before(b.TrustedAt)
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys[:len(keys)-max] {
		delete(files, k)
	}
}

// read reads the store file. A missing file is an empty store.
func (t *TrustStore) read() (*trustFile, error) {
	empty := &trustFile{Version: trustVersion, Files: map[string]trustRecord{}}
	f, err := os.Open(t.path)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the trust store %s is not a regular file", t.path)
	}
	// Other users must not be able to add a file to the store.
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("other users can write the trust store %s: set its mode to 0600", t.path)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxTrustFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxTrustFile {
		return nil, fmt.Errorf("the trust store %s is larger than %d bytes", t.path, MaxTrustFile)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return empty, nil
	}
	bad := func(msg string) error {
		return fmt.Errorf("the trust store %s is not valid: %s. Remove the file to accept the environment files again", t.path, msg)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var tf trustFile
	if err := dec.Decode(&tf); err != nil {
		return nil, bad(cleanText(err.Error(), 256))
	}
	if dec.More() {
		return nil, bad("more than one JSON value")
	}
	if tf.Version != trustVersion {
		return nil, bad(fmt.Sprintf("version %d is not supported", tf.Version))
	}
	if tf.Files == nil {
		tf.Files = map[string]trustRecord{}
	}
	for k, rec := range tf.Files {
		if !filepath.IsAbs(k) || filepath.Clean(k) != k || !digestRE.MatchString(rec.SHA256) {
			return nil, bad("an entry is not valid")
		}
	}
	return &tf, nil
}

// write replaces the store file atomically.
func (t *TrustStore) write(tf *trustFile) error {
	data, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(t.path, append(data, '\n'), 0o600)
}

// writeFileAtomic writes data to path through a temporary file in the same
// folder and a rename. It makes the folder with mode 0700 if necessary. The
// file gets the mode perm whatever the umask is.
func writeFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make folder %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	// Set the final mode before the data goes in, so that a wider mode
	// never shows the data.
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
