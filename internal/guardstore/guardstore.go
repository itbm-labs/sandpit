// Package guardstore keeps the alerts of the workspace guards and a copy of
// each file that a guard took away.
//
// A guard takes a Git hook or a Git config value away when a sandbox can have
// written it. The user can have written it too, for example with
// "pre-commit install". So the guard gives the content to the store first,
// and the user can put it back later. The store is a folder:
//
//	index.json          the alerts, written with a rename
//	<alert ID>/copy     the copy that a restore writes
//	<alert ID>/new      for a file that changed: its content at the alert
//
// The copies have the mode 0600, so that nothing runs them. The names and the
// content come from the sandbox: they are untrusted. The store never uses
// them in a path. The copies stay when the user removes the sandbox.
package guardstore

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// States of an alert.
const (
	// StateOpen waits for the user.
	StateOpen = "open"
	// StateAccepted: the user accepted the files as they are now.
	StateAccepted = "accepted"
	// StateRestored: the user put the copy back.
	StateRestored = "restored"
)

// Writers of a file.
const (
	// WriterSandbox: only a sandbox can have written the file.
	WriterSandbox = "sandbox"
	// WriterHost: a program of the host wrote the file.
	WriterHost = "host"
)

// Limits of the store. A sandbox can make alerts as fast as it wants.
const (
	// MaxAlerts limits the alerts of one sandbox, and maxTotal the alerts of
	// the store.
	MaxAlerts = 200
	maxTotal  = 2000
	// maxBytes limits the copies of one sandbox, and maxTotalBytes the copies
	// of the store.
	maxBytes      = 64 << 20
	maxTotalBytes = 512 << 20
	// closedAge is the time that an alert stays after the user closed it.
	closedAge = 30 * 24 * time.Hour
	// saveInterval is the time between two writes of the index for alerts
	// that only repeat.
	saveInterval = 10 * time.Second
	// maxIndex limits the index file that Open reads.
	maxIndex = 64 << 20
	// maxText limits each text of an alert.
	maxText = 8 << 10
	// maxName limits a path in an alert. Linux limits a path to 4 KiB.
	maxName = 4 << 10
)

const (
	indexFile = "index.json"
	oldFile   = "copy"
	newFile   = "new"
	idPrefix  = "g-"
)

// Errors of the store.
var (
	// ErrNotFound tells that no alert has the ID.
	ErrNotFound = errors.New("no such guard alert")
	// ErrFull tells that the copies or the alerts of a sandbox are at their
	// limit.
	ErrFull = errors.New("the guard has too many copies for this sandbox")
)

// Sandbox names the sandbox of an alert.
type Sandbox struct{ ID, Name string }

// Alert is one alert. Its texts are untrusted.
type Alert struct {
	ID        string `json:"id"`
	SandboxID string `json:"sandbox_id"`
	Sandbox   string `json:"sandbox"`
	// Kind is the alert kind of the event (events.AlertGitConfig), and Action
	// what the guard did: removed, restored, lost, moved, found or failed.
	Kind   string `json:"kind"`
	Action string `json:"action"`
	// Path is the path of the file on the host. GitDir is its Git directory,
	// and File the path in it; or File is the path in the workspace, and Root
	// the folder of the workspace. Key is a Git config key.
	Path   string `json:"path,omitempty"`
	GitDir string `json:"git_dir,omitempty"`
	Root   string `json:"root,omitempty"`
	File   string `json:"file,omitempty"`
	Key    string `json:"key,omitempty"`
	// Message tells what happened.
	Message string `json:"message"`
	// Details are the parts of the file that changed, one text each.
	Details []string `json:"details,omitempty"`
	// Writer is WriterSandbox, WriterHost, or empty when the guard does not
	// know who wrote the file.
	Writer string `json:"writer,omitempty"`
	// Old is the copy that a restore writes, and New the content of the file
	// at the alert when the guard left the file in its place.
	Old *Copy `json:"old,omitempty"`
	New *Copy `json:"new,omitempty"`
	// Moved is the path in the Git directory where the guard moved the file
	// because it could not make a copy.
	Moved   string    `json:"moved,omitempty"`
	State   string    `json:"state"`
	Seen    bool      `json:"seen,omitempty"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	// Count is how often the same alert came.
	Count int `json:"count"`
}

// Copy describes a copy of a file.
type Copy struct {
	// Missing tells that there was no file.
	Missing bool   `json:"missing,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256,omitempty"`
	// Target is the target of a symbolic link, which has no content.
	Target string `json:"target,omitempty"`
	// Partial tells that the content was too large, and that the store has no
	// copy of it.
	Partial bool `json:"partial,omitempty"`
}

// Symlink tells if the copy is a symbolic link.
func (c *Copy) Symlink() bool { return c != nil && fs.FileMode(c.Mode)&fs.ModeSymlink != 0 }

func (c *Copy) stored() bool { return c != nil && !c.Missing && !c.Partial && !c.Symlink() }

// same tells if two copies have the same content.
func (c *Copy) same(o *Copy) bool {
	if c == nil || o == nil {
		return c == o
	}
	return *c == *o
}

// clone returns a copy of a that shares no memory with it.
func (a *Alert) clone() Alert {
	out := *a
	out.Details = slices.Clone(a.Details)
	for _, c := range []**Copy{&out.Old, &out.New} {
		if *c != nil {
			v := **c
			*c = &v
		}
	}
	return out
}

// Store is safe for concurrent use. The alerts that it returns are copies.
type Store struct {
	dir string
	now func() time.Time

	mu     sync.Mutex
	alerts []*Alert
	saved  time.Time
	dirty  bool
}

type index struct {
	Version int      `json:"version"`
	Alerts  []*Alert `json:"alerts"`
}

// Open reads the store in the folder dir. A folder that does not exist is an
// empty store. When Open cannot read the index, it moves the file to
// index.json.bad and returns the store with an error: the copies stay in the
// folder.
func Open(dir string) (*Store, error) {
	s := &Store{dir: dir, now: time.Now}
	f, err := os.Open(filepath.Join(dir, indexFile))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer f.Close()
	var ix index
	fi, err := f.Stat()
	if err == nil && fi.Size() > maxIndex {
		err = errors.New("the file is too large")
	}
	if err == nil {
		err = json.NewDecoder(f).Decode(&ix)
	}
	if err != nil {
		f.Close()
		bad := filepath.Join(dir, indexFile+".bad")
		return s, errors.Join(fmt.Errorf("read %s: %w", filepath.Join(dir, indexFile), err), os.Rename(filepath.Join(dir, indexFile), bad))
	}
	for _, a := range ix.Alerts {
		if a != nil && validID(a.ID) {
			s.alerts = append(s.alerts, a)
		}
	}
	return s, nil
}

func validID(id string) bool {
	h, ok := strings.CutPrefix(id, idPrefix)
	if !ok || len(h) != 8 {
		return false
	}
	return !strings.ContainsFunc(h, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
}

func (s *Store) newID() string {
	for {
		var b [4]byte
		_, _ = rand.Read(b[:])
		id := idPrefix + hex.EncodeToString(b[:])
		if s.find(id) == nil {
			return id
		}
	}
}

func (s *Store) find(id string) *Alert {
	for _, a := range s.alerts {
		if a.ID == id {
			return a
		}
	}
	return nil
}

// Contents are the contents of the copies of an alert. A nil slice has no
// content: the Copy then has a Target, or is Missing or Partial.
type Contents struct{ Old, New []byte }

// Keep adds an alert and its copies. A guard calls it before it removes the
// file: when Keep returns no error, the copies and the index are on the disk.
//
// Keep sets ID, the times and Count, and State when it is empty. When the
// sandbox has an open alert for the same file with the same copies, Keep only
// counts it again.
func (s *Store) Keep(sb Sandbox, a Alert, c Contents) (Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	a = a.clone()
	a.SandboxID, a.Sandbox = sb.ID, sb.Name
	clampAlert(&a)
	if a.State == "" {
		a.State = StateOpen
	}
	if old := s.same(&a); old != nil {
		old.Count++
		old.LastAt, old.Seen = now, false
		if a.Message != "" {
			old.Message = a.Message
		}
		return old.clone(), s.saveLazy(now)
	}
	n := size(a.Old, c.Old) + size(a.New, c.New)
	if err := s.room(sb.ID, n); err != nil {
		return Alert{}, err
	}
	a.ID, a.Seen, a.FirstAt, a.LastAt, a.Count = s.newID(), false, now, now, 1
	dir := filepath.Join(s.dir, a.ID)
	if err := s.write(dir, &a, c); err != nil {
		_ = os.RemoveAll(dir)
		return Alert{}, err
	}
	s.alerts = append(s.alerts, &a)
	if err := s.save(); err != nil {
		s.alerts = s.alerts[:len(s.alerts)-1]
		_ = os.RemoveAll(dir)
		return Alert{}, err
	}
	return a.clone(), nil
}

func size(c *Copy, b []byte) int64 {
	if !c.stored() {
		return 0
	}
	return int64(len(b))
}

func (s *Store) write(dir string, a *Alert, c Contents) error {
	if !a.Old.stored() && !a.New.stored() {
		return s.mkdir()
	}
	if err := s.mkdir(); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		c    *Copy
		b    []byte
	}{{oldFile, a.Old, c.Old}, {newFile, a.New, c.New}} {
		if !f.c.stored() {
			continue
		}
		if err := writeSync(filepath.Join(dir, f.name), f.b); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) mkdir() error { return os.MkdirAll(s.dir, 0o700) }

func writeSync(name string, b []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// same returns the open alert that a repeats, or nil.
func (s *Store) same(a *Alert) *Alert {
	for _, o := range s.alerts {
		if o.State == StateOpen && a.State == StateOpen && o.SandboxID == a.SandboxID && o.Kind == a.Kind && o.Path == a.Path && o.Key == a.Key &&
			(o.Action == a.Action || a.Action == "") && o.Moved == a.Moved && o.Old.same(a.Old) && o.New.same(a.New) && slices.Equal(o.Details, a.Details) {
			return o
		}
	}
	return nil
}

// room makes place for an alert with n bytes of copies. It drops the oldest
// alerts that the user closed. It never drops an open alert.
func (s *Store) room(sandboxID string, n int64) error {
	for {
		count, bytes, total := 0, int64(0), int64(0)
		for _, a := range s.alerts {
			b := a.bytes()
			total += b
			if a.SandboxID == sandboxID {
				count++
				bytes += b
			}
		}
		own := count >= MaxAlerts || bytes+n > maxBytes
		if !own && len(s.alerts) < maxTotal && total+n <= maxTotalBytes {
			return nil
		}
		i := slices.IndexFunc(s.alerts, func(a *Alert) bool {
			return a.State != StateOpen && (!own || a.SandboxID == sandboxID)
		})
		if i < 0 {
			return ErrFull
		}
		s.drop(i)
	}
}

func (a *Alert) bytes() int64 {
	n := int64(0)
	for _, c := range []*Copy{a.Old, a.New} {
		if c.stored() {
			n += c.Size
		}
	}
	return n
}

func (s *Store) drop(i int) {
	id := s.alerts[i].ID
	s.alerts = slices.Delete(s.alerts, i, i+1)
	_ = os.RemoveAll(filepath.Join(s.dir, id))
	s.dirty = true
}

// Update changes the alert id with f and writes the index. f must not keep
// the pointer.
func (s *Store) Update(id string, f func(*Alert)) (Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.find(id)
	if a == nil {
		return Alert{}, ErrNotFound
	}
	f(a)
	a.ID = id
	clampAlert(a)
	return a.clone(), s.save()
}

// Get returns the alert id.
func (s *Store) Get(id string) (Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.find(id); a != nil {
		return a.clone(), nil
	}
	return Alert{}, ErrNotFound
}

// Contents reads the copies of the alert id.
func (s *Store) Contents(id string) (Alert, Contents, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.find(id)
	if a == nil {
		return Alert{}, Contents{}, ErrNotFound
	}
	var c Contents
	var err error
	if a.Old.stored() {
		if c.Old, err = os.ReadFile(s.path(id, oldFile)); err != nil {
			return a.clone(), c, err
		}
	}
	if a.New.stored() {
		if c.New, err = os.ReadFile(s.path(id, newFile)); err != nil {
			return a.clone(), c, err
		}
	}
	return a.clone(), c, nil
}

func (s *Store) path(id, name string) string { return filepath.Join(s.dir, id, name) }

// CopyPath returns the path of the copy that a restore writes, or "" when the
// alert has no such file.
func (s *Store) CopyPath(a Alert) string {
	if !a.Old.stored() {
		return ""
	}
	return s.path(a.ID, oldFile)
}

// List returns the alerts, the newest last. sandboxID selects one sandbox, or
// all when it is empty. With closed, it also returns the closed alerts.
func (s *Store) List(sandboxID string, closed bool) []Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Alert{}
	for _, a := range s.alerts {
		if (sandboxID == "" || a.SandboxID == sandboxID) && (closed || a.State == StateOpen) {
			out = append(out, a.clone())
		}
	}
	slices.SortStableFunc(out, func(a, b Alert) int { return cmp.Compare(a.LastAt.UnixNano(), b.LastAt.UnixNano()) })
	return out
}

// TakeUnseen returns the open alerts of a sandbox that no one has seen, and
// marks them as seen.
func (s *Store) TakeUnseen(sandboxID string) []Alert {
	out := []Alert{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.alerts {
		if a.SandboxID == sandboxID && a.State == StateOpen && !a.Seen {
			a.Seen = true
			out = append(out, a.clone())
		}
	}
	if len(out) > 0 {
		_ = s.save()
	}
	return out
}

// Remove deletes the alert id and its copies.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.alerts, func(a *Alert) bool { return a.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	s.drop(i)
	return s.save()
}

// SandboxRemoved deletes the alerts of a removed sandbox that have no copy.
// The others stay until the user closes them.
func (s *Store) SandboxRemoved(sandboxID string) {
	s.prune(func(a *Alert) bool {
		return a.SandboxID == sandboxID && !a.Old.stored() && !a.New.stored() && !a.Old.Symlink() && a.Moved == ""
	})
}

// Prune deletes the alerts that the user closed some time ago.
func (s *Store) Prune() {
	limit := s.now().Add(-closedAge)
	s.prune(func(a *Alert) bool { return a.State != StateOpen && a.LastAt.Before(limit) })
}

func (s *Store) prune(f func(*Alert) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.alerts) - 1; i >= 0; i-- {
		if f(s.alerts[i]) {
			s.drop(i)
		}
	}
	if s.dirty {
		_ = s.save()
	}
}

// Flush writes the changes that are only in memory.
func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	return s.save()
}

func (s *Store) saveLazy(now time.Time) error {
	s.dirty = true
	if now.Sub(s.saved) < saveInterval {
		return nil
	}
	return s.save()
}

func (s *Store) save() error {
	s.dirty = true
	b, err := json.Marshal(index{Version: 1, Alerts: s.alerts})
	if err != nil {
		return err
	}
	if err := s.mkdir(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, "."+indexFile+".tmp-*")
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, indexFile)); err != nil {
		return err
	}
	done, s.dirty, s.saved = true, false, s.now().UTC()
	return nil
}

func clampAlert(a *Alert) {
	for _, p := range []*string{&a.Path, &a.GitDir, &a.Root, &a.File, &a.Key, &a.Moved} {
		*p = clamp(*p, maxName)
	}
	a.Message = clamp(a.Message, maxText)
	if len(a.Details) > 50 {
		a.Details = a.Details[:50]
	}
	for i, d := range a.Details {
		a.Details[i] = clamp(d, 512)
	}
	if a.Old != nil {
		a.Old.Target = clamp(a.Old.Target, maxName)
	}
	if a.New != nil {
		a.New.Target = clamp(a.New.Target, maxName)
	}
}

// clamp cuts a text at n bytes, on the border of a character.
func clamp(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
