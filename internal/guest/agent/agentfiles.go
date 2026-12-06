//go:build linux

package agent

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The agent files of the guest.
//
// The agent files are JSON files in the home folder of the agent user, for
// example the credential file of an agent. The boot step writeAgentFiles
// writes the files of Config.Files before the agent starts.
// guestproto.OpAgentFiles writes the files of Request.Files in a running
// sandbox, for example after a login on the host.
//
// For each file, the guest agent merges the top-level keys of
// AgentFile.Merge into the file, and keeps the other keys and their
// sequence:
//
//   - A file that does not exist gets only the merge keys.
//   - A key with the value null counts as a key that is not set.
//   - With AgentFile.KeepIfSet, a key that the file has already keeps its
//     value.
//   - With AgentFile.Marker, a merge key that holds a value with no marker
//     key keeps the whole file with no change, because Sandpit did not
//     write that value. An example is a login that the user made in the
//     sandbox.
//   - When no value changes, the guest agent does not write the file.
//   - A file that is not a JSON object, or that has more than
//     guestproto.MaxAgentFileSize bytes before or after the merge, does not
//     change. The guest agent reports an error.
//
// The guest agent writes the files for the agent user. sandpit-init runs
// as root, so it does each step relative to an open folder and refuses
// symbolic links at each step (O_NOFOLLOW). Each folder on the path must
// belong to the agent user or to root, and an old file must be a regular
// file of the agent user. Thus a link or a file of another user cannot
// make sandpit-init read or write a file that the agent user cannot. New
// folders get mode 0700. The guest agent writes a temporary file in the
// same folder and renames it over the file, so that a reader never sees a
// part of the file. The new file belongs to the agent user. Its mode is
// AgentFile.Mode, else the mode of the old file, else 0600.
//
// The log lines and the errors give the path of a file, but never its
// data.

func init() { registerFeature(guestproto.FeatureAgentFiles) }

// agentFilesMu makes the writes of agent files one at a time.
var agentFilesMu sync.Mutex

// agentFileResult tells what writeAgentFile did with a file.
type agentFileResult int

const (
	// agentFileWritten: the file has the merged keys now.
	agentFileWritten agentFileResult = iota
	// agentFileUnchanged: the file had the values already.
	agentFileUnchanged
	// agentFileKept: a merge key holds a value with no marker, so the
	// file did not change.
	agentFileKept
)

// writeAgentFiles is the boot step of the agent files. It runs after the
// agent user is ready and before the agent session starts. It writes the
// files of Config.Files. An error goes to the log.
func (a *agent) writeAgentFiles() {
	if len(a.cfg.Files) == 0 {
		return
	}
	if err := guestproto.ValidateAgentFiles(a.cfg.Files); err != nil {
		a.log.printf("write the agent files: %v", err)
		return
	}
	_ = a.applyAgentFiles(a.cfg.Files)
}

// agentFiles handles guestproto.OpAgentFiles. It answers OK when each file
// has the merged keys, has them already, or must not change because of
// its marker. Otherwise the error names each file that failed.
func (a *agent) agentFiles(req guestproto.Request, st net.Conn) {
	if err := guestproto.ValidateAgentFiles(req.Files); err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	if errs := a.applyAgentFiles(req.Files); len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, err := range errs {
			msgs[i] = err.Error()
		}
		_ = guestproto.WriteJSON(st, errResp("write the agent files: %s", strings.Join(msgs, "; ")))
		return
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
}

// applyAgentFiles writes the files into the home folder of the agent
// user. The files must be valid. It logs the result of each file and
// returns the errors.
func (a *agent) applyAgentFiles(files []guestproto.AgentFile) []error {
	agentFilesMu.Lock()
	defer agentFilesMu.Unlock()
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err == nil && (!path.IsAbs(u.Home) || path.Clean(u.Home) == "/") {
		err = fmt.Errorf("the agent user %s has no home folder", u.Name)
	}
	if err != nil {
		a.log.printf("write the agent files: %v", err)
		return []error{err}
	}
	home := a.sys.path(path.Clean(u.Home))
	var errs []error
	for _, f := range files {
		res, err := writeAgentFile(home, u.UID, u.GID, f)
		switch {
		case err != nil:
			a.log.printf("write the agent file ~/%s: %v", f.Path, err)
			errs = append(errs, fmt.Errorf("~/%s: %w", f.Path, err))
		case res == agentFileWritten:
			a.log.printf("wrote the agent file ~/%s", f.Path)
		case res == agentFileKept:
			a.log.printf("kept the agent file ~/%s: a key holds a value that Sandpit did not write", f.Path)
		}
	}
	return errs
}

// Errors of the agent files. They do not quote the data of a file.
var (
	errAgentFileLink     = errors.New("the file is a symbolic link")
	errAgentFileNotReg   = errors.New("the file is not a regular file")
	errAgentFileOwner    = errors.New("the file belongs to another user")
	errAgentFileTooLarge = fmt.Errorf("the file has more than %d bytes", guestproto.MaxAgentFileSize)
	errAgentFileNotJSON  = errors.New("the file is not a JSON object")
	errAgentFileMerged   = fmt.Errorf("the merged file has more than %d bytes", guestproto.MaxAgentFileSize)
)

// writeAgentFile merges the agent file f into the file in the folder home
// (a real path). uid and gid are the agent user. f must be valid.
func writeAgentFile(home string, uid, gid int, f guestproto.AgentFile) (agentFileResult, error) {
	dirfd, err := openAgentHome(home, uid)
	if err != nil {
		return 0, err
	}
	defer func() { unix.Close(dirfd) }()
	if dir := path.Dir(f.Path); dir != "." {
		names := strings.Split(dir, "/")
		for i, name := range names {
			next, err := openAgentDir(dirfd, name, uid, gid)
			if err != nil {
				return 0, fmt.Errorf("~/%s: %w", strings.Join(names[:i+1], "/"), err)
			}
			unix.Close(dirfd)
			dirfd = next
		}
	}
	name := path.Base(f.Path)
	old, perm, exists, err := readAgentFile(dirfd, name, uid)
	if err != nil {
		return 0, err
	}
	out, res, err := mergeAgentFile(old, exists, f)
	if err != nil || res != agentFileWritten {
		return res, err
	}
	switch {
	case f.Mode != 0:
		perm = f.Mode
	case !exists:
		perm = 0o600
	}
	if err := replaceAgentFile(dirfd, name, out, perm, uid, gid); err != nil {
		return 0, err
	}
	return agentFileWritten, nil
}

// openAgentHome opens the home folder. It refuses a symbolic link and a
// folder of another user than uid or root.
func openAgentHome(home string, uid int) (int, error) {
	fd, err := unix.Open(home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return -1, errors.New("the home folder does not exist")
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return -1, errors.New("the home folder is a symbolic link or not a folder")
	case err != nil:
		return -1, fmt.Errorf("open the home folder: %w", err)
	}
	if err := checkAgentDirOwner(fd, uid); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("the home folder: %w", err)
	}
	return fd, nil
}

// openAgentDir opens the folder name in the folder dirfd. When the folder
// does not exist, it makes it with mode 0700 for uid and gid. It refuses
// a symbolic link and a folder of another user than uid or root.
func openAgentDir(dirfd int, name string, uid, gid int) (int, error) {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(dirfd, name, flags, 0)
	made := false
	if errors.Is(err, unix.ENOENT) {
		if err := unix.Mkdirat(dirfd, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return -1, fmt.Errorf("make the folder: %w", err)
		} else if err == nil {
			made = true
		}
		fd, err = unix.Openat(dirfd, name, flags, 0)
	}
	switch {
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return -1, errors.New("a symbolic link or not a folder")
	case err != nil:
		return -1, fmt.Errorf("open the folder: %w", err)
	}
	if made {
		// Another process can put its own folder in the place of the new
		// folder before the open. Change only a folder of root.
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err == nil && st.Uid == 0 && os.Geteuid() == 0 && uid != 0 {
			if err := unix.Fchown(fd, uid, gid); err != nil {
				unix.Close(fd)
				return -1, fmt.Errorf("set the owner of the folder: %w", err)
			}
		}
	}
	if err := checkAgentDirOwner(fd, uid); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// checkAgentDirOwner refuses a folder of another user than uid or root.
func checkAgentDirOwner(fd, uid int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("examine the folder: %w", err)
	}
	if int(st.Uid) != uid && st.Uid != 0 {
		return errors.New("the folder belongs to another user")
	}
	return nil
}

// readAgentFile reads the file name in the folder dirfd. It returns the
// data, the permission bits and whether the file exists. It refuses a
// symbolic link, a file that is not a regular file, a file of another
// user than uid, and a file of more than guestproto.MaxAgentFileSize
// bytes.
func readAgentFile(dirfd int, name string, uid int) ([]byte, uint32, bool, error) {
	var st unix.Stat_t
	switch err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case errors.Is(err, unix.ENOENT):
		return nil, 0, false, nil
	case err != nil:
		return nil, 0, false, fmt.Errorf("examine the file: %w", err)
	}
	if err := checkAgentFileStat(&st, uid); err != nil {
		return nil, 0, false, err
	}
	// O_NONBLOCK: a FIFO in the place of the file must not stop the open.
	// O_NOCTTY: a terminal in the place of the file must not become the
	// terminal of sandpit-init.
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ELOOP):
		return nil, 0, false, errAgentFileLink
	case err != nil:
		return nil, 0, false, fmt.Errorf("open the file: %w", err)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	// The file can change between the two checks, so check the open file
	// again.
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, 0, false, fmt.Errorf("examine the file: %w", err)
	}
	if err := checkAgentFileStat(&st, uid); err != nil {
		return nil, 0, false, err
	}
	data, err := io.ReadAll(io.LimitReader(file, guestproto.MaxAgentFileSize+1))
	if err != nil {
		return nil, 0, false, fmt.Errorf("read the file: %w", err)
	}
	if len(data) > guestproto.MaxAgentFileSize {
		return nil, 0, false, errAgentFileTooLarge
	}
	return data, st.Mode & 0o777, true, nil
}

// checkAgentFileStat refuses a symbolic link, a file that is not a
// regular file, a file of another user than uid, and a file of more than
// guestproto.MaxAgentFileSize bytes.
func checkAgentFileStat(st *unix.Stat_t, uid int) error {
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFLNK:
		return errAgentFileLink
	default:
		return errAgentFileNotReg
	}
	if int(st.Uid) != uid {
		return errAgentFileOwner
	}
	if st.Size > guestproto.MaxAgentFileSize {
		return errAgentFileTooLarge
	}
	return nil
}

// replaceAgentFile writes data to a temporary file in the folder dirfd,
// gives it to uid and gid with the mode perm, and renames it to name.
func replaceAgentFile(dirfd int, name string, data []byte, perm uint32, uid, gid int) error {
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmp := ".sandpit-agent-file-" + hex.EncodeToString(rnd[:])
	fd, err := unix.Openat(dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("make a temporary file: %w", err)
	}
	file := os.NewFile(uintptr(fd), tmp)
	_, werr := file.Write(data)
	if werr == nil && os.Geteuid() == 0 {
		werr = file.Chown(uid, gid)
	}
	if werr == nil {
		werr = file.Chmod(os.FileMode(perm))
	}
	if werr == nil {
		werr = file.Sync()
	}
	if cerr := file.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = unix.Renameat(dirfd, tmp, dirfd, name)
	}
	if werr != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return fmt.Errorf("write the file: %w", werr)
	}
	return nil
}

// jsonMember is one key of a JSON object with its raw value.
type jsonMember struct {
	key   string
	value json.RawMessage
}

// mergeAgentFile merges the keys of f into the data of a file. exists
// tells that the file exists. It returns the new data when the result is
// agentFileWritten. The errors do not quote the data.
func mergeAgentFile(old []byte, exists bool, f guestproto.AgentFile) ([]byte, agentFileResult, error) {
	var members []jsonMember
	if exists {
		if len(old) > guestproto.MaxAgentFileSize {
			return nil, 0, errAgentFileTooLarge
		}
		m, err := decodeJSONObject(old)
		if err != nil {
			return nil, 0, errAgentFileNotJSON
		}
		members = m
	}
	index := make(map[string]int, len(members))
	for i, m := range members {
		index[m.key] = i
	}
	keys := make([]string, 0, len(f.Merge))
	for k := range f.Merge {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	changed := !exists
	for _, k := range keys {
		v := f.Merge[k]
		i, has := index[k]
		switch {
		case !has:
			members = append(members, jsonMember{key: k, value: v})
			changed = true
		case jsonEqual(members[i].value, v):
			// The file has the value already.
		case isJSONNull(members[i].value):
			members[i].value = v
			changed = true
		case f.KeepIfSet:
			// Keep the value that the file has.
		case f.Marker != "" && !hasJSONMarker(members[i].value, f.Marker):
			return nil, agentFileKept, nil
		default:
			members[i].value = v
			changed = true
		}
	}
	if !changed {
		return nil, agentFileUnchanged, nil
	}
	out, err := encodeJSONObject(members)
	if err != nil {
		return nil, 0, err
	}
	if len(out) > guestproto.MaxAgentFileSize {
		return nil, 0, errAgentFileMerged
	}
	return out, agentFileWritten, nil
}

// decodeJSONObject decodes the top-level keys of a JSON object in their
// sequence. Data with only white space is an empty object. It refuses a
// key that comes two times and data after the object.
func decodeJSONObject(data []byte) ([]jsonMember, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errAgentFileNotJSON
	}
	var members []jsonMember
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, errAgentFileNotJSON
		}
		key, ok := tok.(string)
		if !ok || seen[key] {
			return nil, errAgentFileNotJSON
		}
		seen[key] = true
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, errAgentFileNotJSON
		}
		members = append(members, jsonMember{key: key, value: v})
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, errAgentFileNotJSON
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errAgentFileNotJSON
	}
	return members, nil
}

// encodeJSONObject writes the members as a JSON object with an indent of
// two spaces and a new line at the end.
func encodeJSONObject(members []jsonMember) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			buf.WriteByte(',')
		}
		var key bytes.Buffer
		enc := json.NewEncoder(&key)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(m.key); err != nil {
			return nil, errAgentFileNotJSON
		}
		buf.Write(bytes.TrimSuffix(key.Bytes(), []byte("\n")))
		buf.WriteByte(':')
		buf.Write(m.value)
	}
	buf.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, buf.Bytes(), "", "  "); err != nil {
		return nil, errAgentFileNotJSON
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// isJSONNull tells if the raw value is null.
func isJSONNull(v json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

// hasJSONMarker tells if the raw value is a JSON object with the key
// marker.
func hasJSONMarker(v json.RawMessage, marker string) bool {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(v, &obj); err != nil || obj == nil {
		return false
	}
	_, ok := obj[marker]
	return ok
}

// jsonEqual tells if two raw values are the same JSON text, with no
// regard to white space.
func jsonEqual(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}
