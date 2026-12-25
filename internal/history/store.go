// Package history keeps the conversations of the agents on the host.
//
// The disk of a sandbox has the conversations of its agent, so they go when
// the sandbox goes. The daemon copies them to a store before a sandbox stops
// and before a forced remove. A user can read a conversation later, and can
// give it to a new sandbox.
//
// # Trust
//
// The files come from a sandbox, so they are untrusted. The store applies
// these rules:
//
//   - It takes only regular files with the names of a fixed list for each
//     agent (layout.go). It ignores links and all other files.
//   - The files on the host have numbers as names. A name of the sandbox is
//     only data in entry.json.
//   - There are limits for the size of a file, for the files of one save, and
//     for the number and the size of all conversations of one sandbox. The
//     size is the space on the disk of the host, so small files count too. A
//     sandbox cannot push the conversations of the other sandboxes out of the
//     store by itself.
//   - A conversation belongs to the sandbox that it comes from. The same
//     conversation from another sandbox replaces it only when it has all of
//     its text at its start, for example after a restore.
//   - No agent on the host reads the store. A conversation goes to another
//     sandbox only when the user asks for it.
//
// # Files
//
// Each conversation has a folder with its ID. The folder has entry.json and
// one file for each file of the conversation. A save adds new files, then
// replaces entry.json, then removes the old files. A daemon that stops in
// between leaves files that no entry.json names, and Open removes them.
package history

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxName is the longest path of a file of a conversation.
	maxName = 1024
	// maxFile is the largest file of a conversation. A larger file does not
	// come to the store.
	maxFile = 128 << 20
	// maxFiles is the largest number of new files of one save.
	maxFiles = 10000
	// maxEntryFiles is the largest number of files of one conversation.
	maxEntryFiles = 1000
	// maxSandboxEntries and maxStoreEntries are the largest numbers of
	// conversations of one sandbox and of the store.
	maxSandboxEntries = 1000
	maxStoreEntries   = 10000
	// maxEntries is the largest number of tar entries of one save.
	maxEntries = 200000
	// sandboxShare is the part of the store that one sandbox can use: one
	// quarter.
	sandboxShare = 4
	// idLen is the length of an ID in hexadecimal digits.
	idLen = 12
	// minPrefix is the shortest start of an ID that Get accepts.
	minPrefix = 4

	// blockSize is the smallest space of a file on most file systems.
	blockSize = 4 << 10
	// entryCost is the space of a conversation with no files: its folder and
	// its entry.json. fileText is the space of one file in entry.json.
	entryCost = 2 * blockSize
	fileText  = 1 << 10

	entryFile    = "entry.json"
	entryVersion = 1
	spoolPrefix  = "tmp-"
	maxEntryFile = 8 << 20
)

var (
	// ErrNotFound tells that no conversation has the ID.
	ErrNotFound = errors.New("no conversation has this ID")
	// ErrAmbiguous tells that more than one ID starts with the text.
	ErrAmbiguous = errors.New("more than one conversation has an ID that starts with this text")
	// ErrWorkdir tells that the agent cannot find the conversation in the
	// working folder of the sandbox.
	ErrWorkdir = errors.New("the agent cannot use the conversation in the working folder of this sandbox")
)

// Entry is one conversation of the store.
type Entry struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	Agent   string `json:"agent"`
	// Session is the ID that the agent gave to the conversation.
	Session string `json:"session"`
	// Workspace is the host folder of the sandbox, or "".
	Workspace string `json:"workspace,omitempty"`
	// Workdir is the folder of the sandbox where the agent started.
	Workdir   string `json:"workdir,omitempty"`
	SandboxID string `json:"sandbox_id"`
	Sandbox   string `json:"sandbox"`
	// Info comes from the conversation itself.
	Info Info `json:"info"`
	// Updated is the time of the last change in the sandbox. It is not later
	// than Saved.
	Updated time.Time `json:"updated"`
	// Saved is the time when the store got the last change, by the clock of
	// the host.
	Saved time.Time `json:"saved"`
	Files []File    `json:"files"`
	// Next is the number of the next file on the host.
	Next int `json:"next"`
}

// File is one file of a conversation.
type File struct {
	// Path is relative to the root of the agent (Root).
	Path string `json:"path"`
	Main bool   `json:"main,omitempty"`
	// Name is the name of the file on the host.
	Name string `json:"name"`
	Size int64  `json:"size"`
	// GuestSize and Modified are the values in the sandbox. A file with the
	// same values did not change.
	GuestSize int64     `json:"guest_size"`
	Modified  time.Time `json:"modified"`
}

// Size returns the size of all files of the conversation.
func (e Entry) Size() int64 {
	var n int64
	for _, f := range e.Files {
		n += f.Size
	}
	return n
}

// fileCost returns the space on the disk that a file with the size needs.
func fileCost(size int64) int64 {
	return (size+blockSize-1)/blockSize*blockSize + fileText
}

// cost returns the space on the disk that the conversation needs. The limits
// use it: a conversation with some bytes needs much more than its size.
func (e *Entry) cost() int64 {
	n := int64(entryCost)
	for _, f := range e.Files {
		n += fileCost(f.Size)
	}
	return n
}

func (e Entry) main() File {
	for _, f := range e.Files {
		if f.Main {
			return f
		}
	}
	return File{}
}

// CanContinue tells if the agent opens the conversation as the last one of
// its working folder. That is not so for a conversation of another folder,
// and for one that the agent made with no terminal.
func (e Entry) CanContinue() bool {
	return !e.Info.Headless && e.CanContinuePrompt()
}

// CanContinuePrompt is CanContinue for an agent that gets a task and has no
// terminal. Such an agent also opens a conversation of an earlier task.
func (e Entry) CanContinuePrompt() bool {
	return e.Info.Workdir == "" || e.Info.Workdir == e.Workdir
}

// HasTranscript tells if Markdown can write the conversation.
func (e Entry) HasTranscript() bool { return HasTranscript(e.Agent) }

// Source tells where the files of a save come from.
type Source struct {
	Agent     string
	Workspace string
	Workdir   string
	SandboxID string
	Sandbox   string
}

// Limits are the limits of the store. Zero means no limit.
type Limits struct {
	MaxSize int64
	MaxAge  time.Duration
}

// Saved is the result of a save.
type Saved struct {
	// Entries is the number of conversations that are new or that changed.
	Entries int
	// TooLarge is the number of files above the size limit of one file.
	TooLarge int
	// Cut tells that a limit kept some files out of the store, or that the
	// stream ended early. The other files are in the store. When a sandbox has
	// too many conversations, the store has the newest ones.
	Cut error
}

// Store is the store of the conversations.
type Store struct {
	dir string
	now func() time.Time

	mu      sync.Mutex
	entries map[string]*Entry
}

// Open opens the store in the folder dir and removes the files that an
// interrupted save left. The folder does not need to exist. An entry that
// cannot be read is not in the store, and its error is in the result, but
// its files stay.
func Open(dir string) (*Store, []error) {
	s := &Store{dir: dir, now: time.Now, entries: map[string]*Entry{}}
	list, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, []error{err}
	}
	var errs []error
	for _, d := range list {
		p := filepath.Join(dir, d.Name())
		if strings.HasPrefix(d.Name(), spoolPrefix) {
			errs = append(errs, os.RemoveAll(p))
			continue
		}
		if !d.IsDir() || !validID(d.Name()) {
			continue
		}
		e, err := readEntry(p, d.Name())
		switch {
		case errors.Is(err, fs.ErrNotExist):
			errs = append(errs, os.RemoveAll(p))
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
		default:
			s.entries[e.ID] = e
			s.removeOld(e)
		}
	}
	return s, slices.DeleteFunc(errs, func(err error) bool { return err == nil })
}

func validID(s string) bool {
	return len(s) == idLen && strings.Trim(s, "0123456789abcdef") == ""
}

func readEntry(dir, id string) (*Entry, error) {
	f, err := os.Open(filepath.Join(dir, entryFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var e Entry
	if err := json.NewDecoder(io.LimitReader(f, maxEntryFile)).Decode(&e); err != nil {
		return nil, fmt.Errorf("bad %s: %w", entryFile, err)
	}
	if e.Version != entryVersion {
		return nil, fmt.Errorf("the version %d of %s is not supported", e.Version, entryFile)
	}
	l, ok := layouts[e.Agent]
	if e.ID != id || !ok {
		return nil, fmt.Errorf("bad %s: wrong ID or unknown agent", entryFile)
	}
	mains := 0
	for _, f := range e.Files {
		n, err := strconv.Atoi(f.Name)
		_, main, ok := l.match(f.Path)
		if err != nil || n < 0 || n >= e.Next || strconv.Itoa(n) != f.Name || !ok || main != f.Main {
			return nil, fmt.Errorf("bad %s: wrong file", entryFile)
		}
		if main {
			mains++
		}
	}
	if mains != 1 {
		return nil, fmt.Errorf("bad %s: no main file", entryFile)
	}
	return &e, nil
}

func (s *Store) entryDir(id string) string { return filepath.Join(s.dir, id) }

func (s *Store) writeEntry(e *Entry) error {
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	dir := s.entryDir(e.ID)
	tmp := filepath.Join(dir, entryFile+".new")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, entryFile))
}

// removeOld removes the files of the folder of e that e does not name.
func (s *Store) removeOld(e *Entry) {
	dir := s.entryDir(e.ID)
	list, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, d := range list {
		if d.Name() == entryFile || slices.ContainsFunc(e.Files, func(f File) bool { return f.Name == d.Name() }) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, d.Name()))
	}
}

// entryID makes the ID of a conversation. The same conversation of the same
// sandbox always has the same ID.
func entryID(src Source, session string) string {
	h := sha256.New()
	for _, s := range []string{src.Agent, src.Workspace, src.SandboxID, session} {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}
	return hex.EncodeToString(h.Sum(nil))[:idLen]
}

// Errors of Saved.Cut.
var (
	errEarly        = errors.New("the sandbox did not send all files")
	errTooManyFiles = errors.New("the agent has too many files")
	errShare        = errors.New("the conversations of the sandbox are larger than its part of the history")
	errTooMany      = fmt.Errorf("the sandbox has more than %d conversations", maxSandboxEntries)
)

// spooled is a file of a save. When it did not change, path is empty and the
// store has it already.
type spooled struct {
	File
	path string
}

// session is one conversation of a save.
type session struct {
	id    string
	files []spooled
	// updated is the time of the last change of its files.
	updated time.Time
	cost    int64
}

func (c *session) hasMain() bool {
	return slices.ContainsFunc(c.files, func(f spooled) bool { return f.Main })
}

// Save reads the conversations from the tar stream r. The top folder of the
// stream is the root of the agent (Root). Save keeps what it read when the
// stream ends early or when a limit stops it: see Saved.Cut. An error tells
// that the store on the host does not work. The end of ctx stops Save after
// the conversation that it writes.
func (s *Store) Save(ctx context.Context, src Source, r io.Reader, lim Limits) (Saved, error) {
	var res Saved
	l, ok := layouts[src.Agent]
	if !ok {
		return res, fmt.Errorf("the agent %q has no history", src.Agent)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return res, err
	}
	dir, err := os.MkdirTemp(s.dir, spoolPrefix)
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(dir)

	sp := &spool{l: l, dir: dir, known: s.known(src), share: lim.share(), sessions: map[string]*session{}, res: &res}
	if err := sp.read(r); err != nil {
		return res, err
	}
	list := make([]*session, 0, len(sp.sessions))
	for _, c := range sp.sessions {
		if c.hasMain() {
			list = append(list, c)
		}
	}
	// The newest conversation comes first, because the time can end.
	slices.SortFunc(list, func(a, b *session) int {
		return cmp.Or(b.updated.Compare(a.updated), cmp.Compare(a.id, b.id))
	})
	now := s.now().UTC()
	for _, c := range list {
		if ctx.Err() != nil {
			res.Cut = cmp.Or(res.Cut, errors.New("the copy took too long"))
			break
		}
		changed, err := s.commit(src, c.id, c.files, now)
		if err != nil {
			return res, err
		}
		if changed {
			res.Entries++
		}
	}
	return res, s.Prune(lim)
}

// share returns the space that the conversations of one sandbox can use, or
// 0 for no limit.
func (l Limits) share() int64 {
	if l.MaxSize <= 0 {
		return 0
	}
	return max(l.MaxSize/sandboxShare, 1)
}

// known returns the files of the store that come from src, by conversation
// and path.
func (s *Store) known(src Source) map[string]File {
	out := map[string]File{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.entries {
		if e.SandboxID == src.SandboxID && e.Agent == src.Agent && e.Workspace == src.Workspace {
			for _, f := range e.Files {
				out[e.Session+"/"+f.Path] = f
			}
		}
	}
	return out
}

// spool holds the files of one save before they go to the store. When the
// conversations are too large or too many, it keeps the newest ones.
type spool struct {
	l     layout
	dir   string
	known map[string]File
	share int64

	sessions map[string]*session
	dropped  map[string]bool // conversations that had no space
	cost     int64
	next     int // the name of the next file
	files    int // the number of files in dir
	res      *Saved
}

// read reads the tar stream r and writes the files that changed to the
// folder of the spool.
func (sp *spool) read(r io.Reader) error {
	sp.dropped = map[string]bool{}
	seen := map[string]bool{}
	end := &endReader{r: r}
	tr := tar.NewReader(end)
	for n := 0; ; n++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if end.zeros < tarEnd {
				sp.res.Cut = errEarly
			}
			return nil
		}
		if err != nil {
			sp.res.Cut = err
			return nil
		}
		if n >= maxEntries {
			sp.res.Cut = errTooManyFiles
			return nil
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		_, rel, _ := strings.Cut(hdr.Name, "/")
		id, main, ok := sp.l.match(rel)
		// A conversation has one main file: the first one of the stream.
		key := rel
		if main {
			key = id
		}
		if !ok || seen[key] || hdr.Size == 0 {
			continue
		}
		seen[key] = true
		if hdr.Size > maxFile {
			sp.res.TooLarge++
			continue
		}
		f := File{Path: rel, Main: main, GuestSize: hdr.Size, Modified: hdr.ModTime.UTC().Truncate(time.Second)}
		old, ok := sp.known[id+"/"+rel]
		if ok && old.GuestSize == f.GuestSize && old.Modified.Equal(f.Modified) {
			if sp.fit(id, old) {
				sp.add(id, spooled{File: old})
			}
			continue
		}
		f.Size = hdr.Size
		if !sp.fit(id, f) {
			continue
		}
		if sp.files >= maxFiles {
			sp.res.Cut = errTooManyFiles
			continue
		}
		p := filepath.Join(sp.dir, strconv.Itoa(sp.next))
		sp.next++
		size, rerr, werr := copyFile(p, tr, isJSONLines(rel))
		if werr != nil {
			return werr
		}
		if rerr != nil {
			sp.res.Cut = rerr
			return nil
		}
		if size == 0 {
			_ = os.Remove(p)
			continue
		}
		f.Size = size
		sp.files++
		sp.add(id, spooled{File: f, path: p})
	}
}

// tarEnd is the number of zero bytes at the end of a tar stream.
const tarEnd = 1024

// endReader counts the zero bytes at the end of what it read. The tar
// reader does not tell if a stream that ends has its end mark.
type endReader struct {
	r     io.Reader
	zeros int
}

func (e *endReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if rest := bytes.TrimRight(p[:n], "\x00"); len(rest) > 0 {
		e.zeros = n - len(rest)
	} else {
		e.zeros = min(e.zeros+n, tarEnd)
	}
	return n, err
}

func (sp *spool) add(id string, f spooled) {
	c := sp.sessions[id]
	if c == nil {
		c = &session{id: id, cost: entryCost}
		sp.sessions[id] = c
		sp.cost += entryCost
	}
	c.files = append(c.files, f)
	if f.Modified.After(c.updated) {
		c.updated = f.Modified
	}
	n := fileCost(f.Size)
	c.cost += n
	sp.cost += n
}

// fit makes space for the file f of the conversation id. It drops older
// conversations when it must. It returns false when f has no space.
func (sp *spool) fit(id string, f File) bool {
	if sp.dropped[id] {
		return false
	}
	c := sp.sessions[id]
	if c != nil && len(c.files) >= maxEntryFiles && !f.Main {
		sp.res.Cut = errTooManyFiles
		return false
	}
	need, more := fileCost(f.Size), 0
	updated := f.Modified
	if c == nil {
		need, more = need+entryCost, 1
	} else if c.updated.After(updated) {
		updated = c.updated
	}
	for {
		large := sp.share > 0 && sp.cost+need > sp.share
		if !large && len(sp.sessions)+more <= maxSandboxEntries {
			return true
		}
		sp.res.Cut = errTooMany
		if large {
			sp.res.Cut = errShare
		}
		var oldest *session
		for _, o := range sp.sessions {
			if o.id != id && o.updated.Before(updated) && (oldest == nil || o.updated.Before(oldest.updated)) {
				oldest = o
			}
		}
		if oldest == nil {
			if f.Main {
				// Without its main file, the conversation has no use.
				if c != nil {
					sp.drop(c)
				}
				sp.dropped[id] = true
			}
			return false
		}
		sp.drop(oldest)
	}
}

func (sp *spool) drop(c *session) {
	sp.dropped[c.id] = true
	sp.cost -= c.cost
	delete(sp.sessions, c.id)
	for _, f := range c.files {
		if f.path != "" {
			_ = os.Remove(f.path)
			sp.files--
		}
	}
}

// copyFile writes r to the new file name and returns its size. With lines,
// it cuts the file after its last complete line: the agent can write while
// the guest reads the file, and the guest fills a file that got shorter with
// zero bytes.
func copyFile(name string, r io.Reader, lines bool) (size int64, rerr, werr error) {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, nil, err
	}
	defer func() {
		if err := f.Close(); werr == nil {
			werr = err
		}
	}()
	buf := make([]byte, 64<<10)
	var end int64
	for {
		n, err := r.Read(buf)
		b := buf[:n]
		if i := bytes.IndexByte(b, 0); lines && i >= 0 {
			b = b[:i]
		}
		if len(b) > 0 {
			if _, err := f.Write(b); err != nil {
				return 0, nil, err
			}
			if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
				end = size + int64(i) + 1
			}
			size += int64(len(b))
		}
		if len(b) < n || errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err, nil
		}
	}
	if lines && end < size {
		size = end
		if err := f.Truncate(end); err != nil {
			return 0, nil, err
		}
	}
	return size, nil, nil
}

// commit puts one conversation in the store. now is the time of the save.
// changed is false when the store has it already.
func (s *Store) commit(src Source, session string, files []spooled, now time.Time) (changed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := entryID(src, session)
	old := s.entries[id]
	fresh := slices.ContainsFunc(files, func(f spooled) bool { return f.path != "" })
	if !fresh {
		return false, nil
	}
	// A file that did not change can only be missing when the user removed
	// the conversation during the save.
	if old == nil && slices.ContainsFunc(files, func(f spooled) bool { return f.path == "" }) {
		return false, nil
	}
	pathOf := func(f spooled) string {
		if f.path != "" {
			return f.path
		}
		return filepath.Join(s.entryDir(id), f.Name)
	}
	// The same conversation of another sandbox, for example before a
	// restore.
	var replaced []*Entry
	if old == nil {
		for _, e := range s.entries {
			if e.Agent != src.Agent || e.Workspace != src.Workspace || e.Session != session {
				continue
			}
			same, longer := s.compare(e, files, pathOf)
			if same {
				return false, nil
			}
			if longer {
				replaced = append(replaced, e)
			}
		}
	}

	e := &Entry{
		Version: entryVersion, ID: id, Agent: src.Agent, Session: session,
		Workspace: src.Workspace, Workdir: src.Workdir, SandboxID: src.SandboxID, Sandbox: src.Sandbox,
		Saved: now,
	}
	if old != nil {
		e.Next = old.Next
	}
	dir := s.entryDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	for _, f := range files {
		if f.path != "" {
			f.Name = strconv.Itoa(e.Next)
			e.Next++
			if err := os.Rename(f.path, filepath.Join(dir, f.Name)); err != nil {
				return false, err
			}
		}
		e.Files = append(e.Files, f.File)
		if f.Modified.After(e.Updated) {
			e.Updated = f.Modified
		}
	}
	if e.Updated.After(now) {
		e.Updated = now
	}
	if m, err := os.Open(filepath.Join(dir, e.main().Name)); err == nil {
		e.Info, _ = Parse(e.Agent, m, nil)
		m.Close()
	}
	if err := s.writeEntry(e); err != nil {
		return false, err
	}
	s.entries[id] = e
	s.removeOld(e)
	for _, r := range replaced {
		if err := s.removeLocked(r.ID); err != nil {
			return true, err
		}
	}
	return true, nil
}

// compare tells if files has the same text as the files of e (same), or if
// each file of e is the start of a file of files (longer).
func (s *Store) compare(e *Entry, files []spooled, pathOf func(spooled) string) (same, longer bool) {
	same = len(files) == len(e.Files)
	for _, old := range e.Files {
		i := slices.IndexFunc(files, func(f spooled) bool { return f.Main && old.Main || f.Path == old.Path })
		if i < 0 || files[i].Size < old.Size || !startsWith(pathOf(files[i]), filepath.Join(s.entryDir(e.ID), old.Name)) {
			return false, false
		}
		same = same && files[i].Size == old.Size
	}
	return same, true
}

// startsWith tells if the file name starts with the text of the file start.
func startsWith(name, start string) bool {
	a, err := os.Open(name)
	if err != nil {
		return false
	}
	defer a.Close()
	b, err := os.Open(start)
	if err != nil {
		return false
	}
	defer b.Close()
	ra, rb := bufio.NewReaderSize(a, 64<<10), make([]byte, 64<<10)
	ba := make([]byte, len(rb))
	for {
		n, err := io.ReadFull(b, rb)
		if n > 0 {
			if _, err := io.ReadFull(ra, ba[:n]); err != nil || !bytes.Equal(ba[:n], rb[:n]) {
				return false
			}
		}
		if err != nil {
			return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		}
	}
}

// Filter selects conversations. An empty field selects all.
type Filter struct {
	Agent     string
	Workspace string
	// Sandbox is the name or the ID of a sandbox.
	Sandbox string
}

// List returns the conversations, the last one first.
func (s *Store) List(f Filter) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Entry{}
	for _, e := range s.entries {
		if f.Agent != "" && f.Agent != e.Agent || f.Workspace != "" && f.Workspace != e.Workspace ||
			f.Sandbox != "" && f.Sandbox != e.Sandbox && f.Sandbox != e.SandboxID {
			continue
		}
		out = append(out, e.clone())
	}
	slices.SortFunc(out, func(a, b Entry) int {
		return cmp.Or(b.Updated.Compare(a.Updated), b.Saved.Compare(a.Saved), cmp.Compare(a.ID, b.ID))
	})
	return out
}

func (e *Entry) clone() Entry {
	c := *e
	c.Files = slices.Clone(e.Files)
	return c
}

// Get returns the conversation with the ID. The start of an ID is enough
// when it has minPrefix characters and only one ID starts with it.
func (s *Store) Get(id string) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.find(id)
	if err != nil {
		return Entry{}, err
	}
	return e.clone(), nil
}

func (s *Store) find(id string) (*Entry, error) {
	if e, ok := s.entries[id]; ok {
		return e, nil
	}
	if len(id) < minPrefix {
		return nil, ErrNotFound
	}
	var found *Entry
	for _, e := range s.entries {
		if strings.HasPrefix(e.ID, id) {
			if found != nil {
				return nil, ErrAmbiguous
			}
			found = e
		}
	}
	if found == nil {
		return nil, ErrNotFound
	}
	return found, nil
}

// Remove removes the conversation with the ID (see Get).
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.find(id)
	if err != nil {
		return err
	}
	return s.removeLocked(e.ID)
}

func (s *Store) removeLocked(id string) error {
	// Without its entry.json, Open removes the rest of the folder.
	if err := os.Remove(filepath.Join(s.entryDir(id), entryFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	delete(s.entries, id)
	return os.RemoveAll(s.entryDir(id))
}

// Prune removes the conversations that are older than the limits allow, and
// the oldest ones while the store or the part of a sandbox is too large.
func (s *Store) Prune(lim Limits) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	var total, count int64
	drop := func(e *Entry) {
		if err := s.removeLocked(e.ID); err != nil {
			errs = append(errs, err)
		}
	}
	now := s.now()
	boxes := map[string][]*Entry{}
	for _, e := range s.entries {
		if lim.MaxAge > 0 && now.Sub(e.Saved) > lim.MaxAge {
			drop(e)
			continue
		}
		boxes[e.SandboxID] = append(boxes[e.SandboxID], e)
	}
	// In the part of one sandbox, the last change in the sandbox decides.
	list := make([]*Entry, 0, len(s.entries))
	for _, box := range boxes {
		slices.SortFunc(box, func(a, b *Entry) int {
			return cmp.Or(b.Updated.Compare(a.Updated), b.Saved.Compare(a.Saved), cmp.Compare(a.ID, b.ID))
		})
		var used int64
		for i, e := range box {
			used += e.cost()
			if i >= maxSandboxEntries || lim.MaxSize > 0 && used > lim.share() {
				drop(e)
				used -= e.cost()
				continue
			}
			list = append(list, e)
			total += e.cost()
			count++
		}
	}
	// Between the sandboxes, the time of the host decides, not a time of a
	// sandbox. The conversations of one save have the same time.
	slices.SortFunc(list, func(a, b *Entry) int {
		return cmp.Or(a.Saved.Compare(b.Saved), a.Updated.Compare(b.Updated), cmp.Compare(a.ID, b.ID))
	})
	for _, e := range list {
		if count <= maxStoreEntries && (lim.MaxSize <= 0 || total <= lim.MaxSize) {
			break
		}
		drop(e)
		total -= e.cost()
		count--
	}
	return errors.Join(errs...)
}

// OpenMain opens the main file of the conversation, for Markdown.
func (s *Store) OpenMain(e Entry) (io.ReadCloser, error) {
	return s.openFile(e, e.main())
}

func (s *Store) openFile(e Entry, f File) (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.entries[e.ID]
	if !ok {
		return nil, ErrNotFound
	}
	// A save can have replaced the file: take its present version.
	for _, c := range cur.Files {
		if c.Path == f.Path {
			return os.Open(filepath.Join(s.entryDir(e.ID), c.Name))
		}
	}
	return nil, ErrNotFound
}

// Export writes the files of the conversation as a tar stream, with their
// paths in the home folder of the agent user.
func (s *Store) Export(e Entry, w io.Writer) error {
	return s.write(e, w, func(rel string) string { return rel }, "", time.Time{})
}

// RestorePaths returns the paths that the files of the conversation get in
// the home folder of the agent user of a sandbox with the working folder
// workdir. The first one is the main file.
func (e Entry) RestorePaths(workdir string) ([]string, error) {
	l := layouts[e.Agent]
	var out []string
	for _, f := range e.Files {
		rel := f.Path
		if l.restore != nil && workdir != e.Workdir {
			var ok bool
			if rel, ok = l.restore(rel, workdir); !ok {
				return nil, ErrWorkdir
			}
		}
		p := path.Join(l.root, rel)
		if f.Main {
			out = slices.Insert(out, 0, p)
		} else {
			out = append(out, p)
		}
	}
	return out, nil
}

// Marker returns the path of the file in the home folder of the agent user
// that tells the agent the working folder of the conversation, or "" for an
// agent with no such file.
func (e Entry) Marker() string {
	l := layouts[e.Agent]
	if l.marker == nil {
		return ""
	}
	return path.Join(l.root, l.marker(e.main().Path))
}

// Restore writes the tar stream that puts the conversation in the home
// folder of the agent user of a sandbox with the working folder workdir. The
// files get the present time, so that the agent sees the conversation as its
// last one. With marker, the stream has the file of Marker too.
func (s *Store) Restore(e Entry, workdir string, marker bool, w io.Writer) error {
	if _, err := e.RestorePaths(workdir); err != nil {
		return err
	}
	l := layouts[e.Agent]
	name := func(rel string) string {
		if l.restore != nil && workdir != e.Workdir {
			rel, _ = l.restore(rel, workdir)
		}
		return rel
	}
	text := ""
	if marker {
		text = workdir
	}
	return s.write(e, w, name, text, s.now())
}

// write writes the files of e, and the file of Marker with the text marker
// when that is not empty.
func (s *Store) write(e Entry, w io.Writer, name func(string) string, marker string, mod time.Time) error {
	root := layouts[e.Agent].root
	tw := tar.NewWriter(w)
	header := func(name string, size int64, t time.Time) error {
		if !mod.IsZero() {
			t = mod
		}
		return tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: size, ModTime: t.Truncate(time.Second),
		})
	}
	for _, f := range e.Files {
		if err := s.writeFile(tw, e, f, func(size int64) error { return header(path.Join(root, name(f.Path)), size, f.Modified) }); err != nil {
			return err
		}
	}
	if m := e.Marker(); m != "" && marker != "" {
		if err := header(m, int64(len(marker)), mod); err != nil {
			return err
		}
		if _, err := io.WriteString(tw, marker); err != nil {
			return err
		}
	}
	return tw.Close()
}

func (s *Store) writeFile(w io.Writer, e Entry, f File, header func(size int64) error) error {
	r, err := s.openFile(e, f)
	if err != nil {
		return err
	}
	defer r.Close()
	fi, err := r.Stat()
	if err != nil {
		return err
	}
	if err := header(fi.Size()); err != nil {
		return err
	}
	_, err = io.CopyN(w, r, fi.Size())
	return err
}
