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
	"math"
	"net"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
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
//     guestproto.MaxAgentFileData bytes before or after the merge, does not
//     change. The guest agent reports an error.
//
// With AgentFile.Under, the merge keys go into the JSON object at that
// path of names, for example "mcpServers". The guest agent makes the
// objects of the path when they are missing. A value at the path that is
// not an object stops the merge with an error. The other keys of the file
// and of the object stay.
//
// With AgentFile.OwnedPrefix, each merge key is an entry that belongs to
// Sandpit when its value is a string that starts with the prefix, or an
// object with such a string as the value of a key. Sandpit replaces such
// an entry, and a null merge value removes it. An entry that does not
// belong to Sandpit stays with no change, and the log names it. The other
// merge keys still go into the file. KeepIfSet and Marker do not go with
// OwnedPrefix.
//
// A file of the format guestproto.AgentFileFormatTOMLTable is a TOML file,
// for example the configuration of Codex. The guest agent has no TOML
// library. It keeps a block between the lines tomlBlockBegin and
// tomlBlockEnd, and writes one table "[<Under>.<key>]" in the block for
// each merge key. The keys of the JSON object of a merge value become the
// keys of the table: a string, a number, a boolean, an array or an inline
// table. A null merge value removes the table. The block marks the tables
// of Sandpit, so a TOML file does not use AgentFile.OwnedPrefix. A file
// with no block gets the block at its end. The lines outside the block do not change. A line
// outside the block that defines the table of a merge key, or that makes
// Under a value or an array of tables, keeps that key out of the block,
// and the log names it. A file that the scanner cannot read, a broken
// block, or a key line after the block (it would belong to the last table
// of the block) stops the merge with an error.
//
// AgentFile.Rule gives the values that Sandpit writes only for a first
// start, for example the answers to the first questions of an agent:
//
//   - guestproto.AgentFileRuleDefaults: a value of the user stays. The guest
//     agent adds the keys that the file does not have, also in the objects
//     of the file, at each depth. It adds the missing items to an array,
//     but not an item that another array of the same object has: Claude
//     Code keeps its approved and its rejected API keys in two such arrays.
//     It replaces a text value of AgentFile.Owned, because Sandpit wrote
//     it. In a TOML file, it adds a table only when the file has no such
//     table, in the block or outside of it.
//   - guestproto.AgentFileRuleCreate: the guest agent writes a file that
//     does not exist, and does not read or change a file that exists.
//
// With AgentFile.Marker and AgentFile.Owned, the file belongs to Sandpit
// when a top-level key holds a value of AgentFile.Owned or a value with the
// marker. The guest agent then replaces all merge keys, for example when a
// login takes the place of an API key.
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

func init() {
	registerFeature(guestproto.FeatureAgentFiles)
	registerFeature(guestproto.FeatureAgentFiles2)
	registerFeature(guestproto.FeatureAgentFiles3)
}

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
		res, kept, err := writeAgentFileKeys(home, u.UID, u.GID, f)
		switch {
		case err != nil:
			a.log.printf("write the agent file ~/%s: %v", f.Path, err)
			errs = append(errs, fmt.Errorf("~/%s: %w", f.Path, err))
		case res == agentFileWritten:
			a.log.printf("wrote the agent file ~/%s", f.Path)
		case res == agentFileKept && len(kept) == 0:
			a.log.printf("kept the agent file ~/%s: a key holds a value that Sandpit did not write", f.Path)
		}
		if err == nil && len(kept) > 0 {
			a.log.printf("kept the entries %q of the agent file ~/%s: Sandpit did not write them", kept, f.Path)
		}
	}
	return errs
}

// Errors of the agent files. They do not quote the data of a file.
var (
	errAgentFileLink     = errors.New("the file is a symbolic link")
	errAgentFileNotReg   = errors.New("the file is not a regular file")
	errAgentFileOwner    = errors.New("the file belongs to another user")
	errAgentFileTooLarge = fmt.Errorf("the file has more than %d bytes", guestproto.MaxAgentFileData)
	errAgentFileNotJSON  = errors.New("the file is not a JSON object")
	errAgentFileMerged   = fmt.Errorf("the merged file has more than %d bytes", guestproto.MaxAgentFileData)
	errAgentFileUnder    = errors.New("the value at the merge location is not a valid JSON object")
	errAgentFileNotTOML  = errors.New("the file is not TOML that the guest agent can read")
	errAgentFileBlock    = errors.New("the Sandpit block of the file is not valid")
	errAgentFileTail     = errors.New("a key line follows the Sandpit block of the file, so it belongs to the last table of the block")
	errAgentFileTOMLVal  = errors.New("a merge value has no TOML form")
)

// writeAgentFile merges the agent file f into the file in the folder home
// (a real path). uid and gid are the agent user. f must be valid.
func writeAgentFile(home string, uid, gid int, f guestproto.AgentFile) (agentFileResult, error) {
	res, _, err := writeAgentFileKeys(home, uid, gid, f)
	return res, err
}

// writeAgentFileKeys is writeAgentFile. It also returns the merge keys
// whose entries stay, because Sandpit did not write them.
func writeAgentFileKeys(home string, uid, gid int, f guestproto.AgentFile) (agentFileResult, []string, error) {
	res, kept, err := writeAgentFileIn(home, uid, gid, f)
	if err != nil {
		return 0, nil, err
	}
	return res, kept, nil
}

// writeAgentFileIn does the work of writeAgentFileKeys.
func writeAgentFileIn(home string, uid, gid int, f guestproto.AgentFile) (agentFileResult, []string, error) {
	dirfd, err := openAgentHome(home, uid)
	if err != nil {
		return 0, nil, err
	}
	defer func() { unix.Close(dirfd) }()
	if dir := path.Dir(f.Path); dir != "." {
		names := strings.Split(dir, "/")
		for i, name := range names {
			next, err := openAgentDir(dirfd, name, uid, gid)
			if err != nil {
				return 0, nil, fmt.Errorf("~/%s: %w", strings.Join(names[:i+1], "/"), err)
			}
			unix.Close(dirfd)
			dirfd = next
		}
	}
	name := path.Base(f.Path)
	if f.Rule == guestproto.AgentFileRuleCreate {
		return createAgentFile(dirfd, name, uid, gid, f)
	}
	old, perm, exists, err := readAgentFile(dirfd, name, uid)
	if err != nil {
		return 0, nil, err
	}
	m, err := mergeAgentFileKeys(old, exists, f)
	if err != nil || m.res != agentFileWritten {
		return m.res, m.kept, err
	}
	switch {
	case f.Mode != 0:
		perm = f.Mode
	case !exists:
		perm = 0o600
	}
	if err := replaceAgentFile(dirfd, name, m.out, perm, uid, gid, false); err != nil {
		return 0, nil, err
	}
	return agentFileWritten, m.kept, nil
}

// createAgentFile writes the file name of the rule
// guestproto.AgentFileRuleCreate in the folder dirfd, when there is no such
// name. It does not open a file that exists.
func createAgentFile(dirfd int, name string, uid, gid int, f guestproto.AgentFile) (agentFileResult, []string, error) {
	var st unix.Stat_t
	switch err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		return agentFileUnchanged, nil, nil
	case !errors.Is(err, unix.ENOENT):
		return 0, nil, fmt.Errorf("examine the file: %w", err)
	}
	out, err := encodeJSONObject(sortedMembers(f.Merge))
	if err != nil {
		return 0, nil, err
	}
	perm := f.Mode
	if perm == 0 {
		perm = 0o600
	}
	switch err := replaceAgentFile(dirfd, name, out, perm, uid, gid, true); {
	case errors.Is(err, unix.EEXIST):
		// Another process made the file after the check.
		return agentFileUnchanged, nil, nil
	case err != nil:
		return 0, nil, err
	}
	return agentFileWritten, nil, nil
}

// sortedMembers returns the merge keys and values, sorted by key.
func sortedMembers(merge map[string]json.RawMessage) []jsonMember {
	out := make([]jsonMember, 0, len(merge))
	for k, v := range merge {
		out = append(out, jsonMember{key: k, value: v})
	}
	slices.SortFunc(out, func(a, b jsonMember) int { return strings.Compare(a.key, b.key) })
	return out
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
	fd, err := openOrMakeDir(dirfd, name, uid, gid)
	if err != nil {
		return -1, err
	}
	if err := checkAgentDirOwner(fd, uid); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// openOrMakeDir is openAgentDir with no check of the owner of the folder.
func openOrMakeDir(dirfd int, name string, uid, gid int) (int, error) {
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
// user than uid, and a file of more than guestproto.MaxAgentFileData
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
	data, err := io.ReadAll(io.LimitReader(file, guestproto.MaxAgentFileData+1))
	if err != nil {
		return nil, 0, false, fmt.Errorf("read the file: %w", err)
	}
	if len(data) > guestproto.MaxAgentFileData {
		return nil, 0, false, errAgentFileTooLarge
	}
	return data, st.Mode & 0o777, true, nil
}

// checkAgentFileStat refuses a symbolic link, a file that is not a
// regular file, a file of another user than uid, and a file of more than
// guestproto.MaxAgentFileData bytes.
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
	if st.Size > guestproto.MaxAgentFileData {
		return errAgentFileTooLarge
	}
	return nil
}

// replaceAgentFile writes data to a temporary file in the folder dirfd,
// gives it to uid and gid with the mode perm, and renames it to name. With
// noReplace, a file with the name stays, and the error is unix.EEXIST.
func replaceAgentFile(dirfd int, name string, data []byte, perm uint32, uid, gid int, noReplace bool) error {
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
	switch {
	case werr != nil:
	case noReplace:
		// A link never replaces a file, and each file system of a guest
		// has it. The temporary name goes in both cases.
		werr = unix.Linkat(dirfd, tmp, dirfd, name, 0)
		_ = unix.Unlinkat(dirfd, tmp, 0)
	default:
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

// agentFileMerge is the result of mergeAgentFileKeys.
type agentFileMerge struct {
	// out is the new data of the file when res is agentFileWritten.
	out []byte
	res agentFileResult
	// kept holds the merge keys whose entries stay because Sandpit did
	// not write them (AgentFile.OwnedPrefix and TOML files).
	kept []string
}

// mergeAgentFile merges the keys of f into the data of a file. exists
// tells that the file exists. It returns the new data when the result is
// agentFileWritten. The errors do not quote the data.
func mergeAgentFile(old []byte, exists bool, f guestproto.AgentFile) ([]byte, agentFileResult, error) {
	m, err := mergeAgentFileKeys(old, exists, f)
	if err != nil {
		return nil, 0, err
	}
	return m.out, m.res, nil
}

// mergeAgentFileKeys is mergeAgentFile. It also returns the merge keys
// whose entries stay.
func mergeAgentFileKeys(old []byte, exists bool, f guestproto.AgentFile) (agentFileMerge, error) {
	if exists && len(old) > guestproto.MaxAgentFileData {
		return agentFileMerge{}, errAgentFileTooLarge
	}
	var (
		m   agentFileMerge
		err error
	)
	if f.Format == guestproto.AgentFileFormatTOMLTable {
		m, err = mergeTOMLFile(old, exists, f)
	} else {
		m, err = mergeJSONFile(old, exists, f)
	}
	if err != nil {
		return agentFileMerge{}, err
	}
	if m.res == agentFileWritten && len(m.out) > guestproto.MaxAgentFileData {
		return agentFileMerge{}, errAgentFileMerged
	}
	return m, nil
}

// jsonMergeState tells what a merge did with a JSON object.
type jsonMergeState struct {
	changed bool
	// keptFile: a merge key holds a value with no marker, so the whole
	// file stays.
	keptFile bool
	kept     []string
}

// mergeJSONFile merges the keys of f into a JSON file.
func mergeJSONFile(old []byte, exists bool, f guestproto.AgentFile) (agentFileMerge, error) {
	var members []jsonMember
	if exists {
		m, err := decodeJSONObject(old)
		if err != nil {
			return agentFileMerge{}, errAgentFileNotJSON
		}
		members = m
	}
	members, st, err := mergeJSONAt(members, f.UnderPath(), f)
	switch {
	case err != nil:
		return agentFileMerge{}, err
	case st.keptFile:
		return agentFileMerge{res: agentFileKept}, nil
	case !st.changed && len(st.kept) > 0:
		return agentFileMerge{res: agentFileKept, kept: st.kept}, nil
	case !st.changed:
		return agentFileMerge{res: agentFileUnchanged}, nil
	}
	out, err := encodeJSONObject(members)
	if err != nil {
		return agentFileMerge{}, err
	}
	return agentFileMerge{out: out, res: agentFileWritten, kept: st.kept}, nil
}

// mergeJSONAt merges the keys of f into the object at the path under of
// the object members. It makes the objects of the path when they are
// missing or null.
func mergeJSONAt(members []jsonMember, under []string, f guestproto.AgentFile) ([]jsonMember, jsonMergeState, error) {
	if len(under) == 0 {
		return mergeJSONEntries(members, f)
	}
	i := slices.IndexFunc(members, func(m jsonMember) bool { return m.key == under[0] })
	var inner []jsonMember
	if i >= 0 && !isJSONNull(members[i].value) {
		if !isJSONObject(members[i].value) {
			return nil, jsonMergeState{}, errAgentFileUnder
		}
		m, err := decodeJSONObject(members[i].value)
		if err != nil {
			return nil, jsonMergeState{}, errAgentFileUnder
		}
		inner = m
	}
	inner, st, err := mergeJSONAt(inner, under[1:], f)
	if err != nil || st.keptFile || !st.changed {
		return members, st, err
	}
	value, err := compactJSONObject(inner)
	if err != nil {
		return nil, jsonMergeState{}, err
	}
	if i >= 0 {
		members[i].value = value
	} else {
		members = append(members, jsonMember{key: under[0], value: value})
	}
	return members, st, nil
}

// mergeJSONEntries merges the keys of f into the object members. With no
// AgentFile.OwnedPrefix, it uses the rules of KeepIfSet and Marker. With
// an owned prefix, it changes only the entries of Sandpit.
func mergeJSONEntries(members []jsonMember, f guestproto.AgentFile) ([]jsonMember, jsonMergeState, error) {
	var st jsonMergeState
	if f.Rule == guestproto.AgentFileRuleDefaults {
		out, changed, err := mergeJSONDefaults(members, sortedMembers(f.Merge), f.Owned)
		return out, jsonMergeState{changed: changed}, err
	}
	ownFile := ownedJSONFile(members, f)
	index := make(map[string]int, len(members))
	for i, m := range members {
		index[m.key] = i
	}
	keys := make([]string, 0, len(f.Merge))
	for k := range f.Merge {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	removed := map[int]bool{}
	for _, k := range keys {
		v := f.Merge[k]
		i, has := index[k]
		if f.OwnedPrefix == "" {
			switch {
			case !has:
				members = append(members, jsonMember{key: k, value: v})
				st.changed = true
			case jsonEqual(members[i].value, v):
				// The file has the value already.
			case isJSONNull(members[i].value):
				members[i].value = v
				st.changed = true
			case f.KeepIfSet:
				// Keep the value that the file has.
			case f.Marker != "" && !ownFile && !hasJSONMarker(members[i].value, f.Marker):
				return members, jsonMergeState{keptFile: true}, nil
			default:
				members[i].value = v
				st.changed = true
			}
			continue
		}
		switch {
		case !has:
			if !isJSONNull(v) {
				members = append(members, jsonMember{key: k, value: v})
				st.changed = true
			}
		case jsonEqual(members[i].value, v):
			// The file has the value already.
		case isJSONNull(members[i].value) || ownedJSONValue(members[i].value, f.OwnedPrefix):
			if isJSONNull(v) {
				removed[i] = true
			} else {
				members[i].value = v
			}
			st.changed = true
		default:
			if !isJSONNull(v) {
				st.kept = append(st.kept, k)
			}
		}
	}
	if len(removed) > 0 {
		kept := members[:0:0]
		for i, m := range members {
			if !removed[i] {
				kept = append(kept, m)
			}
		}
		members = kept
	}
	return members, st, nil
}

// mergeJSONDefaults adds the values of add to the object members when the
// object does not have them (see guestproto.AgentFileRuleDefaults). owned
// holds the text values that it replaces. It tells if it changed a value.
func mergeJSONDefaults(members, add []jsonMember, owned []string) ([]jsonMember, bool, error) {
	changed := false
	for _, a := range add {
		i := slices.IndexFunc(members, func(m jsonMember) bool { return m.key == a.key })
		has := i >= 0 && !isJSONNull(members[i].value)
		value := a.value
		switch {
		case isJSONArray(a.value) && (!has || isJSONArray(members[i].value)):
			var old json.RawMessage
			if has {
				old = members[i].value
			}
			out, more, err := addJSONItems(members, a.key, old, a.value)
			if err != nil {
				return nil, false, err
			}
			if !more {
				continue
			}
			value = out
		case !has:
		case isJSONObject(a.value) && isJSONObject(members[i].value):
			old, err := decodeJSONObject(members[i].value)
			if err != nil {
				return nil, false, err
			}
			inner, err := decodeJSONObject(a.value)
			if err != nil {
				return nil, false, err
			}
			old, more, err := mergeJSONDefaults(old, inner, owned)
			if err != nil {
				return nil, false, err
			}
			if !more {
				continue
			}
			if value, err = compactJSONObject(old); err != nil {
				return nil, false, err
			}
		case ownedJSONText(members[i].value, owned) && !jsonEqual(members[i].value, a.value):
		default:
			// The value of the user stays.
			continue
		}
		if i >= 0 {
			members[i].value = value
		} else {
			members = append(members, jsonMember{key: a.key, value: value})
		}
		changed = true
	}
	return members, changed, nil
}

// addJSONItems adds the items of the array add to the array old (nil for
// no array) of the key key of an object. It leaves out an item that old or
// another array of the object has. It tells if it added an item, or if it
// makes a new array for an empty add.
func addJSONItems(members []jsonMember, key string, old, add json.RawMessage) (json.RawMessage, bool, error) {
	var items, more []json.RawMessage
	if old != nil && json.Unmarshal(old, &items) != nil {
		return nil, false, errAgentFileNotJSON
	}
	if json.Unmarshal(add, &more) != nil {
		return nil, false, errAgentFileNotJSON
	}
	others := slices.Clone(items)
	for _, m := range members {
		if m.key == key || !isJSONArray(m.value) {
			continue
		}
		var list []json.RawMessage
		if json.Unmarshal(m.value, &list) != nil {
			return nil, false, errAgentFileNotJSON
		}
		others = append(others, list...)
	}
	added := false
	for _, v := range more {
		if slices.ContainsFunc(others, func(o json.RawMessage) bool { return jsonEqual(o, v) }) {
			continue
		}
		items, others, added = append(items, v), append(others, v), true
	}
	if !added && (old != nil || len(more) > 0) {
		return nil, false, nil
	}
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, v := range items {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(v)
	}
	buf.WriteByte(']')
	return buf.Bytes(), true, nil
}

// ownedJSONFile tells if the file with the top-level keys members belongs
// to Sandpit: f has Owned values and a Marker, and a key of the file holds
// one of the values or a value with the marker.
func ownedJSONFile(members []jsonMember, f guestproto.AgentFile) bool {
	if len(f.Owned) == 0 || f.Marker == "" {
		return false
	}
	return slices.ContainsFunc(members, func(m jsonMember) bool {
		return hasJSONMarker(m.value, f.Marker) || ownedJSONText(m.value, f.Owned)
	})
}

// ownedJSONText tells if the raw value is one of the texts of owned.
func ownedJSONText(v json.RawMessage, owned []string) bool {
	var s string
	if len(owned) == 0 || json.Unmarshal(v, &s) != nil || isJSONNull(v) {
		return false
	}
	return slices.Contains(owned, s)
}

// ownedJSONValue tells if the raw value belongs to Sandpit: a string that
// starts with prefix, or an object with such a string as the value of a
// key.
func ownedJSONValue(v json.RawMessage, prefix string) bool {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return strings.HasPrefix(s, prefix)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(v, &obj) != nil {
		return false
	}
	for _, m := range obj {
		if json.Unmarshal(m, &s) == nil && strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// isJSONObject tells if the raw value starts as a JSON object.
func isJSONObject(v json.RawMessage) bool {
	t := bytes.TrimSpace(v)
	return len(t) > 0 && t[0] == '{'
}

// isJSONArray tells if the raw value starts as a JSON array.
func isJSONArray(v json.RawMessage) bool {
	t := bytes.TrimSpace(v)
	return len(t) > 0 && t[0] == '['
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
	obj, err := buildJSONObject(members)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, obj, "", "  "); err != nil {
		return nil, errAgentFileNotJSON
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// compactJSONObject writes the members as a JSON object with no white
// space.
func compactJSONObject(members []jsonMember) (json.RawMessage, error) {
	obj, err := buildJSONObject(members)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Compact(&out, obj); err != nil {
		return nil, errAgentFileNotJSON
	}
	return out.Bytes(), nil
}

// buildJSONObject writes the members as a JSON object. The values stay
// as they are.
func buildJSONObject(members []jsonMember) ([]byte, error) {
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
	return buf.Bytes(), nil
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

// The lines around the block of Sandpit in a TOML file.
const (
	tomlBlockBegin = "# BEGIN sandpit (managed)"
	tomlBlockEnd   = "# END sandpit (managed)"
)

// maxTOMLDepth is the deepest nesting of arrays and inline tables that
// the guest agent writes in a TOML value.
const maxTOMLDepth = 64

// tomlLineKind is the kind of a line of a TOML file.
type tomlLineKind int

const (
	// tomlBlank: a line with only white space or a comment.
	tomlBlank tomlLineKind = iota
	// tomlTable: a table header "[a.b]".
	tomlTable
	// tomlArray: an array of tables header "[[a.b]]".
	tomlArray
	// tomlKey: a line that starts with "key = value".
	tomlKey
	// tomlMore: a line in a value of more than one line.
	tomlMore
	// tomlBegin and tomlEnd: the lines around the block of Sandpit.
	tomlBegin
	tomlEnd
)

// tomlLine is one line of a TOML file.
type tomlLine struct {
	// text is the line with no line feed.
	text string
	kind tomlLineKind
	// path is the name of a table header, or the full name of a key: the
	// names of the table and the names of the key.
	path []string
}

// tomlScanner reads the lines of a TOML file. It finds the kind of each
// line, the names of the tables and the keys, and the values of more than
// one line. It does not check the values. It is enough to find the
// tables and the keys, but it is not a full TOML parser.
type tomlScanner struct {
	// multi is the delimiter of the open string of more than one line, or
	// empty.
	multi string
	// depth is the number of open arrays and inline tables.
	depth int
	// table is the name of the last table header.
	table []string
}

// scanTOML splits the text into lines and reads them. It also tells if
// the text ends with a line feed. It refuses text that it cannot read.
func scanTOML(text string) ([]tomlLine, bool, error) {
	if !utf8.ValidString(text) {
		return nil, false, errAgentFileNotTOML
	}
	if text == "" {
		return nil, false, nil
	}
	parts := strings.Split(text, "\n")
	endsNL := parts[len(parts)-1] == ""
	if endsNL {
		parts = parts[:len(parts)-1]
	}
	var sc tomlScanner
	lines := make([]tomlLine, len(parts))
	for i, p := range parts {
		l, err := sc.line(p)
		if err != nil {
			return nil, false, err
		}
		lines[i] = l
	}
	if sc.multi != "" || sc.depth != 0 {
		return nil, false, errAgentFileNotTOML
	}
	return lines, endsNL, nil
}

// line reads one line.
func (sc *tomlScanner) line(text string) (tomlLine, error) {
	l := tomlLine{text: text}
	s := strings.TrimSuffix(text, "\r")
	if sc.multi != "" || sc.depth > 0 {
		l.kind = tomlMore
		return l, sc.value(s, 0)
	}
	i := skipTOMLSpace(s, 0)
	switch {
	case i == len(s) || s[i] == '#':
		switch strings.TrimSpace(s) {
		case tomlBlockBegin:
			l.kind = tomlBegin
		case tomlBlockEnd:
			l.kind = tomlEnd
		default:
			l.kind = tomlBlank
		}
		return l, checkTOMLComment(s[i:])
	case s[i] == '[':
		return sc.header(l, s, i)
	}
	key, j, ok := parseTOMLKey(s, i)
	if !ok {
		return l, errAgentFileNotTOML
	}
	j = skipTOMLSpace(s, j)
	if j == len(s) || s[j] != '=' {
		return l, errAgentFileNotTOML
	}
	l.kind = tomlKey
	l.path = append(slices.Clip(sc.table), key...)
	return l, sc.value(s, j+1)
}

// header reads a table header that starts at s[i].
func (sc *tomlScanner) header(l tomlLine, s string, i int) (tomlLine, error) {
	l.kind = tomlTable
	i++
	if i < len(s) && s[i] == '[' {
		l.kind = tomlArray
		i++
	}
	key, j, ok := parseTOMLKey(s, i)
	if !ok {
		return l, errAgentFileNotTOML
	}
	j = skipTOMLSpace(s, j)
	end := "]"
	if l.kind == tomlArray {
		end = "]]"
	}
	if !strings.HasPrefix(s[j:], end) {
		return l, errAgentFileNotTOML
	}
	j = skipTOMLSpace(s, j+len(end))
	if j < len(s) && s[j] != '#' {
		return l, errAgentFileNotTOML
	}
	if err := checkTOMLComment(s[j:]); err != nil {
		return l, err
	}
	l.path = key
	sc.table = key
	return l, nil
}

// value reads the rest of a line from s[i] in a value. It follows the
// strings, the arrays, the inline tables and the comments.
func (sc *tomlScanner) value(s string, i int) error {
	for i < len(s) {
		if sc.multi != "" {
			q := sc.multi[0]
			switch {
			case s[i] == '\\' && q == '"':
				i += 2
			case s[i] == q:
				n := 0
				for i < len(s) && s[i] == q {
					n++
					i++
				}
				if n > 5 {
					return errAgentFileNotTOML
				}
				if n >= 3 {
					sc.multi = ""
				}
			default:
				i++
			}
			continue
		}
		switch c := s[i]; c {
		case '#':
			return checkTOMLComment(s[i:])
		case '"', '\'':
			if strings.HasPrefix(s[i:], strings.Repeat(string(c), 3)) {
				sc.multi = strings.Repeat(string(c), 3)
				i += 3
				continue
			}
			end := scanTOMLString(s, i)
			if end < 0 {
				return errAgentFileNotTOML
			}
			i = end
		case '[', '{':
			sc.depth++
			i++
		case ']', '}':
			sc.depth--
			if sc.depth < 0 {
				return errAgentFileNotTOML
			}
			i++
		default:
			i++
		}
	}
	return nil
}

// checkTOMLComment refuses a comment with a control character other than
// a tab.
func checkTOMLComment(s string) error {
	for _, r := range s {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return errAgentFileNotTOML
		}
	}
	return nil
}

// skipTOMLSpace returns the index of the first byte from s[i] that is not
// a space or a tab.
func skipTOMLSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// scanTOMLString returns the index after the string of one line that
// starts at s[i] with a quote, or -1 when the string does not end on the
// line.
func scanTOMLString(s string, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '\\' && q == '"':
			j++
		case s[j] == q:
			return j + 1
		}
	}
	return -1
}

// parseTOMLKey reads a key from s[i]: names with a dot between two names.
// A name is a bare key, a basic string or a literal string. It returns
// the names and the index after the key.
func parseTOMLKey(s string, i int) ([]string, int, bool) {
	var key []string
	for {
		i = skipTOMLSpace(s, i)
		if i == len(s) {
			return nil, 0, false
		}
		var (
			name string
			ok   bool
		)
		switch s[i] {
		case '"':
			end := scanTOMLString(s, i)
			if end < 0 {
				return nil, 0, false
			}
			name, ok = unquoteTOMLBasic(s[i+1 : end-1])
			i = end
		case '\'':
			end := scanTOMLString(s, i)
			if end < 0 {
				return nil, 0, false
			}
			name, ok = s[i+1:end-1], true
			i = end
		default:
			j := i
			for j < len(s) && isTOMLBareByte(s[j]) {
				j++
			}
			name, ok = s[i:j], j > i
			i = j
		}
		if !ok {
			return nil, 0, false
		}
		key = append(key, name)
		j := skipTOMLSpace(s, i)
		if j == len(s) || s[j] != '.' {
			return key, i, true
		}
		i = j + 1
	}
}

// isTOMLBareByte tells if c can be in a bare key.
func isTOMLBareByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// unquoteTOMLBasic decodes the escapes of a basic string with no quotes.
func unquoteTOMLBasic(s string) (string, bool) {
	if !strings.Contains(s, `\`) {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		i++
		if i == len(s) {
			return "", false
		}
		n := 0
		switch s[i] {
		case 'b':
			b.WriteByte('\b')
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'f':
			b.WriteByte('\f')
		case 'r':
			b.WriteByte('\r')
		case 'e':
			b.WriteByte(0x1b)
		case '"':
			b.WriteByte('"')
		case '\\':
			b.WriteByte('\\')
		case 'x':
			n = 2
		case 'u':
			n = 4
		case 'U':
			n = 8
		default:
			return "", false
		}
		if n == 0 {
			continue
		}
		if i+n >= len(s) {
			return "", false
		}
		v, err := strconv.ParseUint(s[i+1:i+1+n], 16, 32)
		if err != nil || !utf8.ValidRune(rune(v)) {
			return "", false
		}
		b.WriteRune(rune(v))
		i += n
	}
	return b.String(), true
}

// tomlEntry is a table of the block: its header and the lines after it.
type tomlEntry struct {
	path  []string
	lines []string
}

// mergeTOMLFile merges the keys of f into a TOML file. See the comment at
// the top of the file.
func mergeTOMLFile(old []byte, exists bool, f guestproto.AgentFile) (agentFileMerge, error) {
	text := ""
	if exists {
		text = string(old)
	}
	lines, endsNL, err := scanTOML(text)
	if err != nil {
		return agentFileMerge{}, err
	}
	begin, end, err := findTOMLBlock(lines)
	if err != nil {
		return agentFileMerge{}, err
	}
	under := f.UnderPath()
	defaults := f.Rule == guestproto.AgentFileRuleDefaults
	from, to := begin, end
	if defaults {
		// A table of the user can be in the block too: Codex puts its own
		// tables next to the tables that it finds.
		from, to = -1, -1
	}
	all, conflict := tomlConflicts(lines, from, to, under)
	var pre []string
	var entries []tomlEntry
	if begin >= 0 {
		for _, l := range lines[end+1:] {
			if l.kind == tomlTable || l.kind == tomlArray {
				break
			}
			if l.kind != tomlBlank {
				return agentFileMerge{}, errAgentFileTail
			}
		}
		for _, l := range lines[begin+1 : end] {
			switch {
			case l.kind == tomlTable || l.kind == tomlArray:
				entries = append(entries, tomlEntry{path: l.path, lines: []string{l.text}})
			case len(entries) > 0:
				entries[len(entries)-1].lines = append(entries[len(entries)-1].lines, l.text)
			case l.kind == tomlBlank:
				pre = append(pre, l.text)
			default:
				return agentFileMerge{}, errAgentFileBlock
			}
		}
	}
	keys := make([]string, 0, len(f.Merge))
	for k := range f.Merge {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var kept []string
	for _, k := range keys {
		v := f.Merge[k]
		table := append(slices.Clip(under), k)
		if defaults && (all || conflict[k]) {
			continue
		}
		at := -1
		next := entries[:0:0]
		for _, e := range entries {
			if hasTOMLPrefix(e.path, table) {
				if at < 0 {
					at = len(next)
				}
				continue
			}
			next = append(next, e)
		}
		entries = next
		if isJSONNull(v) {
			continue
		}
		if all || conflict[k] {
			kept = append(kept, k)
			continue
		}
		body, err := renderTOMLTable(table, v)
		if err != nil {
			return agentFileMerge{}, err
		}
		e := tomlEntry{path: table, lines: body}
		if at < 0 {
			entries = append(entries, e)
		} else {
			entries = slices.Insert(entries, at, e)
		}
	}
	var block []string
	if len(entries) > 0 {
		block = append(block, tomlBlockBegin)
		block = append(block, pre...)
		for _, e := range entries {
			block = append(block, e.lines...)
		}
		block = append(block, tomlBlockEnd)
	}
	out := make([]string, 0, len(lines)+len(block)+1)
	tail := false
	switch {
	case begin >= 0:
		head := lines[:begin]
		if len(block) == 0 && end == len(lines)-1 && begin > 0 && strings.TrimSpace(lines[begin-1].text) == "" {
			// Remove the empty line that came with the block.
			head = head[:len(head)-1]
		}
		for _, l := range head {
			out = append(out, l.text)
		}
		out = append(out, block...)
		for _, l := range lines[end+1:] {
			out = append(out, l.text)
		}
		tail = len(block) > 0 && end == len(lines)-1
	case len(block) > 0:
		for _, l := range lines {
			out = append(out, l.text)
		}
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1].text) != "" {
			out = append(out, "")
		}
		out = append(out, block...)
		tail = true
	default:
		for _, l := range lines {
			out = append(out, l.text)
		}
	}
	newText := strings.Join(out, "\n")
	if len(out) > 0 && (endsNL || tail) {
		newText += "\n"
	}
	switch {
	case newText == text && len(kept) > 0:
		return agentFileMerge{res: agentFileKept, kept: kept}, nil
	case newText == text, !exists && newText == "":
		return agentFileMerge{res: agentFileUnchanged}, nil
	}
	return agentFileMerge{out: []byte(newText), res: agentFileWritten, kept: kept}, nil
}

// findTOMLBlock returns the index of the lines around the block, or -1
// and -1 when the file has no block. It refuses a block with no end, an
// end with no block, and more than one block.
func findTOMLBlock(lines []tomlLine) (int, int, error) {
	begin, end := -1, -1
	for i, l := range lines {
		switch l.kind {
		case tomlBegin:
			if begin >= 0 {
				return 0, 0, errAgentFileBlock
			}
			begin = i
		case tomlEnd:
			if begin < 0 || end >= 0 {
				return 0, 0, errAgentFileBlock
			}
			end = i
		}
	}
	if begin >= 0 && end < 0 {
		return 0, 0, errAgentFileBlock
	}
	return begin, end, nil
}

// tomlConflicts finds the lines outside the block that stop a table
// "[<under>.<key>]" in the block. all tells that no such table can be in
// the block: a line makes under, or a table of its names, a value or an
// array of tables. conflict holds the keys whose table, or a key of it,
// a line outside the block defines.
func tomlConflicts(lines []tomlLine, begin, end int, under []string) (bool, map[string]bool) {
	all := false
	conflict := map[string]bool{}
	for i, l := range lines {
		if begin >= 0 && i >= begin && i <= end {
			continue
		}
		switch l.kind {
		case tomlArray, tomlKey:
			if hasTOMLPrefix(under, l.path) {
				all = true
				continue
			}
			fallthrough
		case tomlTable:
			if len(l.path) > len(under) && hasTOMLPrefix(l.path, under) {
				conflict[l.path[len(under)]] = true
			}
		}
	}
	return all, conflict
}

// hasTOMLPrefix tells if the names of path start with the names of
// prefix.
func hasTOMLPrefix(path, prefix []string) bool {
	return len(path) >= len(prefix) && slices.Equal(path[:len(prefix)], prefix)
}

// renderTOMLTable writes the table header of the names table and one
// line for each key of the JSON object v.
func renderTOMLTable(table []string, v json.RawMessage) ([]string, error) {
	members, err := decodeJSONObject(v)
	if err != nil || !isJSONObject(v) {
		return nil, errAgentFileTOMLVal
	}
	names := make([]string, len(table))
	for i, n := range table {
		names[i] = tomlKeyText(n)
	}
	lines := []string{"[" + strings.Join(names, ".") + "]"}
	for _, m := range members {
		var b strings.Builder
		b.WriteString(tomlKeyText(m.key))
		b.WriteString(" = ")
		if err := writeTOMLValue(&b, m.value, 0); err != nil {
			return nil, err
		}
		lines = append(lines, b.String())
	}
	return lines, nil
}

// tomlKeyText writes a key name: a bare key when it can be one, else a
// basic string.
func tomlKeyText(name string) string {
	if name != "" && strings.IndexFunc(name, func(r rune) bool { return r >= utf8.RuneSelf || !isTOMLBareByte(byte(r)) }) < 0 {
		return name
	}
	return tomlString(name)
}

// writeTOMLValue writes the JSON value v as a TOML value. TOML has no
// null, so a null value is an error.
func writeTOMLValue(b *strings.Builder, v json.RawMessage, depth int) error {
	if depth > maxTOMLDepth {
		return errAgentFileTOMLVal
	}
	v = bytes.TrimSpace(v)
	if len(v) == 0 {
		return errAgentFileTOMLVal
	}
	switch v[0] {
	case '{':
		members, err := decodeJSONObject(v)
		if err != nil {
			return errAgentFileTOMLVal
		}
		if len(members) == 0 {
			b.WriteString("{}")
			return nil
		}
		b.WriteString("{ ")
		for i, m := range members {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(tomlKeyText(m.key))
			b.WriteString(" = ")
			if err := writeTOMLValue(b, m.value, depth+1); err != nil {
				return err
			}
		}
		b.WriteString(" }")
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(v, &items); err != nil {
			return errAgentFileTOMLVal
		}
		b.WriteByte('[')
		for i, item := range items {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := writeTOMLValue(b, item, depth+1); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case '"':
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return errAgentFileTOMLVal
		}
		b.WriteString(tomlString(s))
	case 't', 'f':
		var t bool
		if err := json.Unmarshal(v, &t); err != nil {
			return errAgentFileTOMLVal
		}
		b.WriteString(strconv.FormatBool(t))
	case 'n':
		return errAgentFileTOMLVal
	default:
		s := string(v)
		if !strings.ContainsAny(s, ".eE") {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return errAgentFileTOMLVal
			}
			b.WriteString(strconv.FormatInt(n, 10))
			return nil
		}
		x, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsInf(x, 0) || math.IsNaN(x) {
			return errAgentFileTOMLVal
		}
		t := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(t, ".e") {
			t += ".0"
		}
		b.WriteString(t)
	}
	return nil
}

// tomlString writes s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
