package userns

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/opencontainers/runtime-spec/specs-go"
)

// MinRange is the smallest subordinate ID range that NewPlan accepts. It
// covers all IDs that common images use, nobody (65534) included.
const MinRange = 65536

// maxID is the largest valid user or group ID. (uid_t)-1 is not valid.
const maxID = 1<<32 - 2

// The subordinate ID files. Tests change them.
var (
	subUIDFile = "/etc/subuid"
	subGIDFile = "/etc/subgid"
)

// The places where WriteMappings looks for newuidmap and newgidmap before it
// looks in PATH. The setuid helpers are normally in /usr/bin.
var mapToolDirs = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

func newPlan() (Plan, error) {
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		return Plan{Rootless: false, HostUID: 0, HostGID: gid}, nil
	}
	name := ""
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		name = u.Username
	}
	return planFor(name, uid, gid, subUIDFile, subGIDFile)
}

// planFor builds a rootless plan for the user name (can be empty) and IDs
// from the two subordinate ID files.
func planFor(name string, uid, gid int, uidFile, gidFile string) (Plan, error) {
	p := Plan{Rootless: true, HostUID: uid, HostGID: gid}
	var err error
	if p.SubUID, err = pickRange(uidFile, name, uid, uid); err != nil {
		return Plan{}, err
	}
	// The subordinate group IDs are also keyed by the user name or UID.
	if p.SubGID, err = pickRange(gidFile, name, uid, gid); err != nil {
		return Plan{}, err
	}
	return p, nil
}

// pickRange returns the first range of the user in file with at least
// MinRange IDs. hostID is the ID that the range must not contain.
func pickRange(file, name string, uid, hostID int) (Range, error) {
	who := name
	if who == "" {
		who = strconv.Itoa(uid)
	}
	free := freeRange(uid)
	hint := fmt.Sprintf("add a range of %d IDs for %s to /etc/subuid and /etc/subgid, for example %q "+
		"(as root: %s)", MinRange, who, fmt.Sprintf("%s:%d:%d", who, free.Start, free.Count), AddCommand(who, free))
	f, err := os.Open(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Range{}, fmt.Errorf("%s does not exist; %s", file, hint)
		}
		return Range{}, fmt.Errorf("read %s: %w", file, err)
	}
	defer f.Close()
	return pickFrom(f, file, name, uid, hostID, hint)
}

// PickRange returns the range that NewPlan picks from the subordinate ID
// file data r, which is named file in errors: the first range of the user
// name or the decimal uid with at least MinRange IDs. A range of that size
// that contains hostID (the host UID for /etc/subuid, the host GID for
// /etc/subgid) is an error. sandpit doctor uses it, so that it checks the
// rule of the daemon.
func PickRange(r io.Reader, file, name string, uid, hostID int) (Range, error) {
	return pickFrom(r, file, name, uid, hostID, "")
}

// pickFrom is PickRange. A hint that is not empty follows the error when
// the file has no range that is large enough.
func pickFrom(r io.Reader, file, name string, uid, hostID int, hint string) (Range, error) {
	who := name
	if who == "" {
		who = strconv.Itoa(uid)
	}
	ranges, err := ParseSubIDs(r, name, uid)
	if err != nil {
		return Range{}, fmt.Errorf("read %s: %w", file, err)
	}
	if hint != "" {
		hint = "; " + hint
	}
	small := false
	var self *Range
	for _, r := range ranges {
		if r.Count < MinRange {
			small = true
			continue
		}
		if hostID >= r.Start && hostID-r.Start < r.Count {
			if self == nil {
				self = &r
			}
			continue
		}
		return r, nil
	}
	if self != nil {
		return Range{}, fmt.Errorf("%s: the range %d:%d of %s contains the ID %d of the user itself; "+
			"use a range that does not contain it", file, self.Start, self.Count, who, hostID)
	}
	if small {
		return Range{}, fmt.Errorf("%s has no range of at least %d IDs for %s%s", file, MinRange, who, hint)
	}
	return Range{}, fmt.Errorf("%s has no subordinate IDs for %s%s", file, who, hint)
}

// The bounds of the subordinate IDs that useradd gives (SUB_UID_MIN and
// SUB_UID_MAX of login.defs).
const (
	freeMin = 100000
	freeMax = 600100000
)

// freeRange is FreeRange for the subordinate ID files of this host. A file
// that it cannot read counts as empty.
func freeRange(uid int) Range {
	uids, _ := os.ReadFile(subUIDFile)
	gids, _ := os.ReadFile(subGIDFile)
	return FreeRange(uids, gids, uid, os.Getgid())
}

// FreeRange returns the first range of MinRange IDs that no line of the
// subordinate ID files with the content uids and gids uses, and that does
// not hold an ID of own. A command can thus give the user the same range in
// the two files. When two users have the same IDs, the sandboxes of one user
// can use the files of the other user. When no range is free, FreeRange
// returns the first range after all others.
func FreeRange(uids, gids []byte, own ...int) Range {
	used := append(allRanges(uids), allRanges(gids)...)
	for _, id := range own {
		used = append(used, Range{Start: id, Count: 1})
	}
	slices.SortFunc(used, func(a, b Range) int { return cmp.Compare(a.Start, b.Start) })
	start := freeMin
	for _, r := range used {
		if r.Start-start >= MinRange || start > freeMax {
			break
		}
		start = max(start, r.Start+r.Count)
	}
	return Range{Start: start, Count: MinRange}
}

// allRanges returns the ranges of all users in the data of a subordinate ID
// file. It skips the lines that it cannot read.
func allRanges(data []byte) []Range {
	var out []Range
	for line := range strings.Lines(string(data)) {
		parts := strings.Split(strings.TrimSpace(line), ":")
		if len(parts) != 3 || strings.HasPrefix(parts[0], "#") {
			continue
		}
		if r, ok := parseRange(parts[1], parts[2]); ok {
			out = append(out, r)
		}
	}
	return out
}

// parseRange reads the first ID and the number of IDs of a line of a
// subordinate ID file. ok is false when the range is empty or has an ID that
// is not valid. Sandpit runs only on 64-bit systems, so an int has space for
// each valid ID and for the sum of two of them.
func parseRange(first, number string) (r Range, ok bool) {
	start, err1 := strconv.Atoi(first)
	count, err2 := strconv.Atoi(number)
	if err1 != nil || err2 != nil || start < 0 || start > maxID || count <= 0 || count > maxID+1 || start+count > maxID+1 {
		return Range{}, false
	}
	return Range{Start: start, Count: count}, true
}

// AddCommand returns the command that gives the range r to the user who in
// the two subordinate ID files. Root runs it.
func AddCommand(who string, r Range) string {
	ids := fmt.Sprintf("%d-%d", r.Start, r.Start+r.Count-1)
	return "usermod --add-subuids " + ids + " --add-subgids " + ids + " " + who
}

// ParseSubIDs reads a subordinate ID file (lines "name:start:count") and
// returns the ranges for the user name or the decimal uid, in file order. It
// skips blank lines and comments, and refuses malformed lines of the user.
func ParseSubIDs(r io.Reader, name string, uid int) ([]Range, error) {
	var out []Range
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	uidStr := strconv.Itoa(uid)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		parts := strings.Split(text, ":")
		if len(parts) != 3 {
			continue // Not a line for us to judge; newuidmap skips it too.
		}
		owner := parts[0]
		if owner == "" || (owner != uidStr && (name == "" || owner != name)) {
			continue
		}
		ids, ok := parseRange(parts[1], parts[2])
		if !ok {
			return nil, fmt.Errorf("line %d: bad range %q", line, text)
		}
		out = append(out, ids)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// size returns the number of subordinate IDs that the outer namespace maps
// as IDs 1 to size. It is limited so that the namespace IDs stay valid.
func (r Range) size() int {
	return min(r.Count, maxID)
}

func (p Plan) outerUIDMap() []string { return outerMap(p.Rootless, p.HostUID, p.SubUID) }
func (p Plan) outerGIDMap() []string { return outerMap(p.Rootless, p.HostGID, p.SubGID) }

func outerMap(rootless bool, host int, sub Range) []string {
	if !rootless {
		return nil
	}
	return []string{"0", strconv.Itoa(host), "1", "1", strconv.Itoa(sub.Start), strconv.Itoa(sub.size())}
}

func (p Plan) innerMappings() (uid, gid []specs.LinuxIDMapping) {
	if !p.Rootless {
		return nil, nil
	}
	return keepID(p.HostUID, p.SubUID.size()), keepID(p.HostGID, p.SubGID.size())
}

// keepID returns the inner mapping that shows outer ID 0 (the host user) as
// guest ID h, and the outer IDs 1..n (the subordinate IDs) as the other
// guest IDs, in order. Host IDs in the result are outer namespace IDs.
//
// When h < n, the guest IDs are 0..n: guest IDs below h are outer IDs 1..h,
// and guest IDs above h are the same outer IDs. When h >= n, the guest IDs
// 0..n-1 are outer IDs 1..n, and guest ID h is outer ID 0; the guest IDs
// between n and h are not mapped.
func keepID(h, n int) []specs.LinuxIDMapping {
	var m []specs.LinuxIDMapping
	add := func(guest, outer, size int) {
		if size > 0 {
			m = append(m, specs.LinuxIDMapping{ContainerID: uint32(guest), HostID: uint32(outer), Size: uint32(size)})
		}
	}
	if h < n {
		add(0, 1, h)
		add(h, 0, 1)
		add(h+1, h+1, n-h)
	} else {
		add(0, 1, n)
		add(h, 0, 1)
	}
	return m
}

func (p Plan) guestToHost(uid, gid int) (int, int, bool) {
	if uid < 0 || gid < 0 || uid > maxID || gid > maxID {
		return 0, 0, false
	}
	if !p.Rootless {
		return uid, gid, true
	}
	um, gm := p.innerMappings()
	hu, ok1 := mapID(um, uid)
	hg, ok2 := mapID(gm, gid)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return hu, hg, true
}

func (p Plan) hostToGuest(uid, gid int) (int, int, bool) {
	if uid < 0 || gid < 0 || uid > maxID || gid > maxID {
		return 0, 0, false
	}
	if !p.Rootless {
		return uid, gid, true
	}
	um, gm := p.innerMappings()
	gu, ok1 := unmapID(um, uid)
	gg, ok2 := unmapID(gm, gid)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return gu, gg, true
}

// unmapID maps an outer namespace ID back to the guest ID through
// mappings.
func unmapID(m []specs.LinuxIDMapping, id int) (int, bool) {
	for _, e := range m {
		start := int(e.HostID)
		if id >= start && id-start < int(e.Size) {
			return int(e.ContainerID) + id - start, true
		}
	}
	return 0, false
}

// mapID maps a guest ID through mappings.
func mapID(m []specs.LinuxIDMapping, id int) (int, bool) {
	for _, e := range m {
		start := int(e.ContainerID)
		if id >= start && id-start < int(e.Size) {
			return int(e.HostID) + id - start, true
		}
	}
	return 0, false
}

func (p Plan) writeMappings(pid int) error {
	if !p.Rootless {
		return errors.New("the plan is not rootless: there are no maps to write")
	}
	if pid <= 0 {
		return fmt.Errorf("bad process ID %d", pid)
	}
	uidTool, err := findTool("newuidmap")
	if err != nil {
		return err
	}
	gidTool, err := findTool("newgidmap")
	if err != nil {
		return err
	}
	ps := strconv.Itoa(pid)
	if err := runTool(uidTool, append([]string{ps}, p.outerUIDMap()...)); err != nil {
		return err
	}
	return runTool(gidTool, append([]string{ps}, p.outerGIDMap()...))
}

// FindTool returns the path of newuidmap or newgidmap, or an error that tells
// the user what to install.
func FindTool(name string) (string, error) { return findTool(name) }

func findTool(name string) (string, error) {
	for _, d := range mapToolDirs {
		p := d + "/" + name
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("%s is not installed; install the uidmap package (Debian, Ubuntu) "+
		"or shadow-utils (Fedora, RHEL)", name)
}

func runTool(tool string, args []string) error {
	cmd := exec.Command(tool, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if len(msg) > 512 {
			msg = msg[:512]
		}
		if msg != "" {
			return fmt.Errorf("%s %s: %w: %s", tool, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", tool, strings.Join(args, " "), err)
	}
	return nil
}
