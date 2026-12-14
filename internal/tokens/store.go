package tokens

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits and the version of the token file.
const (
	// MaxFileSize is the largest token file that Open reads.
	MaxFileSize = 4 << 20
	// fileVersion is the version of the token file.
	fileVersion = 1
	// useInterval is the shortest time between two writes of the file
	// for a change of LastUsedAt only.
	useInterval = time.Minute
)

// Store keeps the API tokens. A Store is safe for use by more than one
// goroutine. Make a Store with Open.
//
// The Store keeps all the tokens in memory and reads the file only in
// Open. Each change (Create, Revoke) replaces the file atomically, with
// mode 0600. A revoked token stops at once. Verify records the last use of
// a token to the minute, and it writes the file for that at most once a
// minute. Flush writes the changes that are not in the file yet: call it
// before the process stops.
//
// Only one process must change the file. Two stores on one file lose
// changes.
type Store struct {
	path string
	now  func() time.Time

	// wmu makes the writes of the file one at a time, in order. Take wmu
	// before mu.
	wmu sync.Mutex

	mu     sync.RWMutex
	byID   map[string]*entry
	byName map[string]*entry
	// dirty is true when the memory has a change that the file does not
	// have.
	dirty bool
	// lastWrite is the time of the last write of the file.
	lastWrite time.Time
}

// entry is a token and the SHA-256 hash of its value.
type entry struct {
	tok  Token
	hash [sha256.Size]byte
}

// writeFile writes the token file. Tests replace it.
var writeFile = writeFileAtomic

// Open reads the tokens in the file at path, usually paths.TokensFile, and
// returns a Store for them. A missing file is an empty store: the Store
// makes the file at the first change. Open refuses a file that is not
// valid, a file that is larger than MaxFileSize, and, except on Windows, a
// file that other users can change.
//
// An empty path gives a Store that keeps all the tokens in memory only. now
// gives the current time; nil means time.Now.
func Open(path string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	s := &Store{
		path:   path,
		now:    now,
		byID:   map[string]*entry{},
		byName: map[string]*entry{},
	}
	if path == "" {
		return s, nil
	}
	entries, err := readFile(path)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		s.addLocked(e)
	}
	return s, nil
}

// Path returns the path of the token file. It is empty for a Store that
// keeps the tokens in memory only.
func (s *Store) Path() string { return s.path }

// Create makes a token with the options opts. It returns the token and
// its value. The Store does not keep the value: Create gives it only once. When the
// store has MaxTokens tokens, Create first removes the expired tokens.
//
// Create returns an error that wraps ErrInvalidOptions when opts is not
// valid, ErrNameTaken when another token has the name, and ErrLimit when
// the store is full. When it cannot write the file, it makes no token.
func (s *Store) Create(opts CreateOptions) (Token, string, error) {
	if err := checkName(opts.Name); err != nil {
		return Token{}, "", err
	}
	if !opts.Scope.Valid() {
		return Token{}, "", newError(ErrInvalidOptions, "%s", errScope.Error())
	}
	if err := checkDescription(opts.Description); err != nil {
		return Token{}, "", err
	}
	roots, err := cleanRoots(opts.Scope, opts.Roots)
	if err != nil {
		return Token{}, "", err
	}
	expiresIn := opts.ExpiresIn
	switch {
	case expiresIn == 0:
		expiresIn = DefaultExpiry
	case expiresIn == NoExpiry:
	case expiresIn < time.Second || expiresIn > MaxExpiry:
		return Token{}, "", newError(ErrInvalidOptions, "the expiry time of a token must be from 1 second to %d seconds", int64(MaxExpiry/time.Second))
	}

	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	now := s.now().UTC()
	if s.nameTakenLocked(opts.Name) {
		s.mu.Unlock()
		return Token{}, "", newError(ErrNameTaken, "another token has the name %q", opts.Name)
	}
	var pruned []*entry
	if len(s.byID) >= MaxTokens {
		pruned = s.pruneExpiredLocked(now)
		if len(s.byID) >= MaxTokens {
			s.restoreLocked(pruned)
			s.mu.Unlock()
			return Token{}, "", newError(ErrLimit, "the daemon has %d tokens, which is the maximum. Revoke the tokens that you do not use", MaxTokens)
		}
	}
	id, value, err := s.newValueLocked()
	if err != nil {
		s.restoreLocked(pruned)
		s.mu.Unlock()
		return Token{}, "", err
	}
	created := now.Truncate(time.Second)
	tok := Token{
		ID:          id,
		Name:        opts.Name,
		Scope:       opts.Scope,
		Description: opts.Description,
		Roots:       roots,
		Ephemeral:   opts.Ephemeral,
		CreatedAt:   created,
	}
	if expiresIn != NoExpiry {
		tok.ExpiresAt = created.Add(expiresIn)
	}
	e := &entry{tok: tok, hash: hashValue(value)}
	s.addLocked(e)

	write := s.path != "" && !opts.Ephemeral
	for _, p := range pruned {
		write = write || s.path != "" && !p.tok.Ephemeral
	}
	if !write {
		s.mu.Unlock()
		return tok.clone(), value, nil
	}
	data, err := s.marshalLocked(now)
	s.mu.Unlock()
	if err == nil {
		err = writeFile(s.path, data, 0o600)
	}
	if err != nil {
		s.mu.Lock()
		s.removeLocked(e)
		s.restoreLocked(pruned)
		s.dirty = true
		s.mu.Unlock()
		return Token{}, "", fmt.Errorf("save the token file: %w", err)
	}
	return tok.clone(), value, nil
}

// List returns all the tokens, sorted by name. The list includes the
// expired tokens and the ephemeral tokens.
func (s *Store) List() []Token {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Token, 0, len(s.byID))
	for _, e := range s.byID {
		out = append(out, e.tok.clone())
	}
	slices.SortFunc(out, func(a, b Token) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Get returns the token with the ID or the name idOrName. An ID has
// priority over a name. It returns an error that wraps ErrNotFound when no
// token has the ID or the name.
func (s *Store) Get(idOrName string) (Token, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e := s.findLocked(idOrName)
	if e == nil {
		return Token{}, notFound(idOrName)
	}
	return e.tok.clone(), nil
}

// Revoke removes the token with the ID or the name idOrName, and returns
// it. The token stops at once. It returns an error that wraps ErrNotFound
// when no token has the ID or the name.
//
// When Revoke cannot write the file, the token stays revoked in memory,
// and Revoke returns the token and the error. The next write of the file
// (a change, Flush, or the last-use record of Verify) tries again.
func (s *Store) Revoke(idOrName string) (Token, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	e := s.findLocked(idOrName)
	if e == nil {
		s.mu.Unlock()
		return Token{}, notFound(idOrName)
	}
	s.removeLocked(e)
	tok := e.tok.clone()
	if s.path == "" || tok.Ephemeral {
		s.mu.Unlock()
		return tok, nil
	}
	data, err := s.marshalLocked(s.now().UTC())
	s.mu.Unlock()
	if err == nil {
		err = writeFile(s.path, data, 0o600)
	}
	if err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return tok, fmt.Errorf("the token stops now, but Sandpit cannot save the token file: %w", err)
	}
	return tok, nil
}

// Verify checks the token value value and returns its token. It compares
// the hash of value with the hash in the store in constant time.
//
// Verify returns an error that wraps ErrInvalid when value does not have
// the form of a token, or when the store does not know it (for example, a
// revoked token). It returns an error that wraps ErrExpired when the token
// expired; then it also returns the token, so that the caller can name it.
// The errors contain no part of value.
//
// A successful Verify sets LastUsedAt to the current minute. The file gets
// the change at most once a minute; an error of that write is not
// returned, and a later write tries again.
func (s *Store) Verify(value string) (Token, error) {
	if _, _, err := Parse(value); err != nil {
		return Token{}, err
	}
	id := value[len(Prefix) : len(Prefix)+IDLength]
	h := hashValue(value)
	now := s.now().UTC()
	minute := now.Truncate(time.Minute)

	s.mu.RLock()
	e := s.byID[id]
	ok := e != nil && subtle.ConstantTimeCompare(h[:], e.hash[:]) == 1
	var tok Token
	if ok {
		tok = e.tok.clone()
	}
	due := s.dirty && now.Sub(s.lastWrite) >= useInterval
	s.mu.RUnlock()

	if !ok {
		return Token{}, newError(ErrInvalid, "the token is not valid or revoked")
	}
	if tok.Expired(now) {
		return tok, newError(ErrExpired, "the token %s (%q) expired", tok.ID, tok.Name)
	}
	if minute.After(tok.LastUsedAt) {
		s.mu.Lock()
		// A Revoke can remove the token after the read lock. Then Verify
		// does not record the last use.
		if s.byID[id] == e && minute.After(e.tok.LastUsedAt) {
			e.tok.LastUsedAt = minute
			if s.path != "" && !e.tok.Ephemeral {
				s.dirty = true
			}
		}
		due = s.dirty && now.Sub(s.lastWrite) >= useInterval
		s.mu.Unlock()
		tok.LastUsedAt = minute
	}
	if due {
		s.flushIfIdle()
	}
	return tok, nil
}

// Flush writes the changes that are not in the file yet: the last-use
// times, and a revocation that Revoke could not write. It does nothing
// when the file has all the changes.
func (s *Store) Flush() error {
	if s.path == "" {
		return nil
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	data, err := s.marshalLocked(s.now().UTC())
	s.mu.Unlock()
	if err == nil {
		err = writeFile(s.path, data, 0o600)
	}
	if err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return fmt.Errorf("save the token file: %w", err)
	}
	return nil
}

// flushIfIdle writes the file when it does not have all the changes and
// the last write was at least useInterval ago. It does nothing when
// another write is in progress, so that Verify does not wait for it.
func (s *Store) flushIfIdle() {
	if s.path == "" || !s.wmu.TryLock() {
		return
	}
	defer s.wmu.Unlock()
	s.mu.Lock()
	now := s.now().UTC()
	if !s.dirty || now.Sub(s.lastWrite) < useInterval {
		s.mu.Unlock()
		return
	}
	data, err := s.marshalLocked(now)
	s.mu.Unlock()
	if err == nil {
		err = writeFile(s.path, data, 0o600)
	}
	if err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
	}
}

// nameTakenLocked tells if name is the name or the ID of a token.
func (s *Store) nameTakenLocked(name string) bool {
	return s.byName[name] != nil || s.byID[name] != nil
}

// newValueLocked makes a token value with an ID that is not the ID or
// the name of another token.
func (s *Store) newValueLocked() (id, value string, err error) {
	for range 8 {
		id, value, err = newValue()
		if err != nil {
			return "", "", err
		}
		if !s.nameTakenLocked(id) {
			return id, value, nil
		}
	}
	return "", "", errors.New("make a random token: the IDs are not unique")
}

// findLocked returns the entry with the ID or the name idOrName, or nil.
func (s *Store) findLocked(idOrName string) *entry {
	if e := s.byID[idOrName]; e != nil {
		return e
	}
	return s.byName[idOrName]
}

func (s *Store) addLocked(e *entry) {
	s.byID[e.tok.ID] = e
	s.byName[e.tok.Name] = e
}

func (s *Store) removeLocked(e *entry) {
	delete(s.byID, e.tok.ID)
	delete(s.byName, e.tok.Name)
}

// restoreLocked adds the entries again that pruneExpiredLocked removed.
func (s *Store) restoreLocked(entries []*entry) {
	for _, e := range entries {
		s.addLocked(e)
	}
}

// pruneExpiredLocked removes the tokens that expired at the time now and
// returns them.
func (s *Store) pruneExpiredLocked(now time.Time) []*entry {
	var out []*entry
	for _, e := range s.byID {
		if e.tok.Expired(now) {
			out = append(out, e)
		}
	}
	for _, e := range out {
		s.removeLocked(e)
	}
	return out
}

// marshalLocked returns the content of the token file for the tokens that
// are not ephemeral. It records a write at the time now.
func (s *Store) marshalLocked(now time.Time) ([]byte, error) {
	var entries []*entry
	for _, e := range s.byID {
		if !e.tok.Ephemeral {
			entries = append(entries, e)
		}
	}
	data, err := formatFile(entries)
	if err != nil {
		return nil, err
	}
	s.dirty = false
	s.lastWrite = now
	return data, nil
}

// notFound returns the error of Get and Revoke for idOrName. The text
// shows idOrName only when it has the form of a name or an ID and does not
// start with Prefix, so that a token value (or a part of one) that a user
// gives by mistake does not go into a log.
func notFound(idOrName string) error {
	if validName(idOrName) && !strings.HasPrefix(idOrName, Prefix) {
		return newError(ErrNotFound, "no token has the ID or name %q", idOrName)
	}
	return ErrNotFound
}

// tokenFile is the format of the token file.
type tokenFile struct {
	Version int          `json:"version"`
	Tokens  []fileRecord `json:"tokens"`
}

// fileRecord is one token in the file.
type fileRecord struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Scope       Scope     `json:"scope"`
	Description string    `json:"description,omitempty"`
	Roots       []string  `json:"roots,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at,omitzero"`
	LastUsedAt  time.Time `json:"last_used_at,omitzero"`
	// SHA256 is the SHA-256 hash of the token value, in lower-case hex.
	SHA256 string `json:"sha256"`
}

// formatFile returns the content of the token file for entries, sorted by
// name.
func formatFile(entries []*entry) ([]byte, error) {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b *entry) int { return strings.Compare(a.tok.Name, b.tok.Name) })
	tf := tokenFile{Version: fileVersion, Tokens: make([]fileRecord, 0, len(sorted))}
	for _, e := range sorted {
		t := e.tok
		tf.Tokens = append(tf.Tokens, fileRecord{
			ID:          t.ID,
			Name:        t.Name,
			Scope:       t.Scope,
			Description: t.Description,
			Roots:       t.Roots,
			CreatedAt:   t.CreatedAt,
			ExpiresAt:   t.ExpiresAt,
			LastUsedAt:  t.LastUsedAt,
			SHA256:      hex.EncodeToString(e.hash[:]),
		})
	}
	data, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("format the token file: %w", err)
	}
	return append(data, '\n'), nil
}

// readFile reads and checks the token file at path. A missing file gives
// no entries.
func readFile(path string) ([]*entry, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open the token file: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("open the token file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the token file %s is not a regular file", path)
	}
	// Other users must not be able to add a token.
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("other users can change the token file %s. Set its mode to 0600", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("read the token file: %w", err)
	}
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("the token file %s is larger than %d bytes", path, MaxFileSize)
	}
	entries, err := parseFile(data)
	if err != nil {
		return nil, fmt.Errorf("the token file %s is not valid: %w. Correct or remove the file. When you remove it, all the tokens stop", path, err)
	}
	return entries, nil
}

// parseFile parses and checks the content of a token file. Empty content
// gives no entries.
func parseFile(data []byte) ([]*entry, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var tf tokenFile
	if err := dec.Decode(&tf); err != nil {
		return nil, errors.New(cleanText(err.Error(), 256))
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("the file has data after the JSON object")
	}
	if tf.Version != fileVersion {
		return nil, fmt.Errorf("this version of Sandpit cannot read version %d", tf.Version)
	}
	if len(tf.Tokens) > MaxTokens {
		return nil, fmt.Errorf("the file has more than %d tokens", MaxTokens)
	}
	entries := make([]*entry, 0, len(tf.Tokens))
	ids := make(map[string]int, len(tf.Tokens))
	names := make(map[string]int, len(tf.Tokens))
	for i, r := range tf.Tokens {
		e, err := r.entry()
		if err != nil {
			return nil, fmt.Errorf("token %d: %w", i+1, err)
		}
		if _, dup := ids[r.ID]; dup {
			return nil, fmt.Errorf("token %d: another token has the same ID", i+1)
		}
		if _, dup := names[r.Name]; dup {
			return nil, fmt.Errorf("token %d: another token has the same name", i+1)
		}
		ids[r.ID] = i
		names[r.Name] = i
		entries = append(entries, e)
	}
	// A name must not be the ID of another token, because Get and Revoke
	// look for an ID first.
	for name, i := range names {
		if j, ok := ids[name]; ok && j != i {
			return nil, fmt.Errorf("token %d: the name is the ID of another token", i+1)
		}
	}
	return entries, nil
}

// entry checks a record of the file and returns its entry.
func (r fileRecord) entry() (*entry, error) {
	if !validID(r.ID) {
		return nil, errors.New("the ID is not valid")
	}
	if !validName(r.Name) {
		return nil, errors.New("the name is not valid")
	}
	if !r.Scope.Valid() {
		return nil, errScope
	}
	if err := checkDescription(r.Description); err != nil {
		return nil, err
	}
	roots, err := cleanRoots(r.Scope, r.Roots)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(roots, r.Roots) {
		return nil, errors.New("the roots are not clean, or a root is there two times")
	}
	if r.CreatedAt.IsZero() {
		return nil, errors.New("the creation time is missing")
	}
	// A time that JSON cannot hold after the change to UTC would stop each
	// later write of the file.
	for _, tm := range []time.Time{r.CreatedAt, r.ExpiresAt, r.LastUsedAt} {
		if y := tm.UTC().Year(); !tm.IsZero() && (y < 1 || y > 9999) {
			return nil, errors.New("a time is not in the years 1 to 9999")
		}
	}
	sum, err := hex.DecodeString(r.SHA256)
	if err != nil || len(sum) != sha256.Size || r.SHA256 != strings.ToLower(r.SHA256) {
		return nil, errors.New("the hash is not 64 lower-case hex digits")
	}
	e := &entry{tok: Token{
		ID:          r.ID,
		Name:        r.Name,
		Scope:       r.Scope,
		Description: r.Description,
		Roots:       roots,
		CreatedAt:   r.CreatedAt.UTC(),
		ExpiresAt:   utcOrZero(r.ExpiresAt),
		LastUsedAt:  utcOrZero(r.LastUsedAt),
	}}
	copy(e.hash[:], sum)
	return e, nil
}

// utcOrZero returns t in UTC, or the zero time when t is zero.
func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

// cleanText returns s with each control character, bidi control, line or
// paragraph separator and bad UTF-8 byte changed to a space, cut to at
// most max bytes.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == 0x2028 || r == 0x2029 ||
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
