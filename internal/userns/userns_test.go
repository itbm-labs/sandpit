package userns

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/opencontainers/runtime-spec/specs-go"
)

func m(c, h, s uint32) specs.LinuxIDMapping {
	return specs.LinuxIDMapping{ContainerID: c, HostID: h, Size: s}
}

func TestKeepID(t *testing.T) {
	tests := []struct {
		name string
		h, n int
		want []specs.LinuxIDMapping
	}{
		{"usual", 1000, 65536, []specs.LinuxIDMapping{m(0, 1, 1000), m(1000, 0, 1), m(1001, 1001, 64536)}},
		{"sandtest", 30033, 65536, []specs.LinuxIDMapping{m(0, 1, 30033), m(30033, 0, 1), m(30034, 30034, 35503)}},
		{"uid equals count", 65536, 65536, []specs.LinuxIDMapping{m(0, 1, 65536), m(65536, 0, 1)}},
		{"large uid", 1234567, 65536, []specs.LinuxIDMapping{m(0, 1, 65536), m(1234567, 0, 1)}},
		{"uid zero", 0, 65536, []specs.LinuxIDMapping{m(0, 0, 1), m(1, 1, 65536)}},
		{"large range", 1000, 1 << 20, []specs.LinuxIDMapping{m(0, 1, 1000), m(1000, 0, 1), m(1001, 1001, 1<<20-1000)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := keepID(tt.h, tt.n)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("keepID(%d, %d) = %v, want %v", tt.h, tt.n, got, tt.want)
			}
			checkMapping(t, got, tt.n)
		})
	}
}

// checkMapping checks that the guest ranges and the outer ranges do not
// overlap and that the outer IDs stay in 0..n.
func checkMapping(t *testing.T, ms []specs.LinuxIDMapping, n int) {
	t.Helper()
	for i, a := range ms {
		if int(a.HostID)+int(a.Size)-1 > n {
			t.Errorf("mapping %v uses outer IDs above %d", a, n)
		}
		for _, b := range ms[i+1:] {
			if overlap(a.ContainerID, a.Size, b.ContainerID, b.Size) {
				t.Errorf("guest ranges %v and %v overlap", a, b)
			}
			if overlap(a.HostID, a.Size, b.HostID, b.Size) {
				t.Errorf("outer ranges %v and %v overlap", a, b)
			}
		}
	}
}

func overlap(s1, n1, s2, n2 uint32) bool {
	return uint64(s1) < uint64(s2)+uint64(n2) && uint64(s2) < uint64(s1)+uint64(n1)
}

func TestPlanMaps(t *testing.T) {
	p := Plan{Rootless: true, HostUID: 30033, HostGID: 30034,
		SubUID: Range{Start: 100000, Count: 65536}, SubGID: Range{Start: 200000, Count: 65536}}
	if got, want := p.OuterUIDMap(), []string{"0", "30033", "1", "1", "100000", "65536"}; !reflect.DeepEqual(got, want) {
		t.Errorf("OuterUIDMap = %v, want %v", got, want)
	}
	if got, want := p.OuterGIDMap(), []string{"0", "30034", "1", "1", "200000", "65536"}; !reflect.DeepEqual(got, want) {
		t.Errorf("OuterGIDMap = %v, want %v", got, want)
	}
	uid, gid := p.InnerMappings()
	if uid[1] != m(30033, 0, 1) || gid[1] != m(30034, 0, 1) {
		t.Errorf("InnerMappings = %v, %v", uid, gid)
	}

	tests := []struct {
		guestUID, guestGID int
		hostUID, hostGID   int
		ok                 bool
	}{
		{0, 0, 1, 1, true},                 // guest root is the first subordinate ID
		{30033, 30034, 0, 0, true},         // the host user keeps its ID
		{1000, 1000, 1001, 1001, true},     // below the host ID: shifted by one
		{30034, 30035, 30034, 30035, true}, // above the host ID: same outer ID
		{65534, 65534, 65534, 65534, true}, // nobody
		{65536, 65536, 65536, 65536, true}, // the last mapped ID
		{65537, 0, 0, 0, false},            // above the range
		{-1, 0, 0, 0, false},               // negative
		{0, 1 << 33, 0, 0, false},          // out of range
		{30033, 70000, 0, 0, false},        // gid not mapped
		{4294967294, 0, 0, 0, false},       // largest ID, not mapped
		{4294967295, 0, 0, 0, false},       // (uid_t)-1
		{100, 30034, 101, 0, true},         // mixed
		{30032, 30033, 30033, 30034, true}, // just below the host IDs
	}
	for _, tt := range tests {
		hu, hg, ok := p.GuestToHost(tt.guestUID, tt.guestGID)
		if ok != tt.ok || (ok && (hu != tt.hostUID || hg != tt.hostGID)) {
			t.Errorf("GuestToHost(%d, %d) = %d, %d, %v; want %d, %d, %v",
				tt.guestUID, tt.guestGID, hu, hg, ok, tt.hostUID, tt.hostGID, tt.ok)
		}
	}
}

// TestHostToGuest checks that HostToGuest is the inverse of GuestToHost,
// for a host user below and above the size of the subordinate range.
func TestHostToGuest(t *testing.T) {
	for _, p := range []Plan{
		{Rootless: true, HostUID: 30033, HostGID: 30034,
			SubUID: Range{Start: 100000, Count: 65536}, SubGID: Range{Start: 200000, Count: 65536}},
		{Rootless: true, HostUID: 1000, HostGID: 1000,
			SubUID: Range{Start: 100000, Count: 65536}, SubGID: Range{Start: 100000, Count: 65536}},
		{Rootless: true, HostUID: 70000, HostGID: 70001,
			SubUID: Range{Start: 100000, Count: 65536}, SubGID: Range{Start: 100000, Count: 65536}},
		{HostUID: 0, HostGID: 0},
	} {
		for _, guest := range []int{0, 1, 999, 1000, 1001, 30032, 30033, 30034, 65534, 65535, 70000, 70001} {
			hu, hg, ok := p.GuestToHost(guest, guest)
			if !ok {
				continue
			}
			gu, gg, ok := p.HostToGuest(hu, hg)
			if !ok || gu != guest || gg != guest {
				t.Errorf("plan %+v: HostToGuest(%d, %d) = %d, %d, %v; want %d", p, hu, hg, gu, gg, ok, guest)
			}
		}
	}
	p := Plan{Rootless: true, HostUID: 30033, HostGID: 30034,
		SubUID: Range{Start: 100000, Count: 65536}, SubGID: Range{Start: 200000, Count: 65536}}
	tests := []struct {
		outerUID, outerGID int
		guestUID, guestGID int
		ok                 bool
	}{
		{0, 0, 30033, 30034, true},         // the host user
		{1, 1, 0, 0, true},                 // the first subordinate ID is guest root
		{1001, 1001, 1000, 1000, true},     // below the host ID: shifted by one
		{30034, 30035, 30034, 30035, true}, // above the host ID: same guest ID
		{65536, 65536, 65536, 65536, true}, // the last mapped ID
		{65537, 0, 0, 0, false},            // above the range
		{0, 70000, 0, 0, false},            // gid not mapped
		{-1, 0, 0, 0, false},               // negative
		{0, 1 << 33, 0, 0, false},          // out of range
	}
	for _, tt := range tests {
		gu, gg, ok := p.HostToGuest(tt.outerUID, tt.outerGID)
		if ok != tt.ok || (ok && (gu != tt.guestUID || gg != tt.guestGID)) {
			t.Errorf("HostToGuest(%d, %d) = %d, %d, %v; want %d, %d, %v",
				tt.outerUID, tt.outerGID, gu, gg, ok, tt.guestUID, tt.guestGID, tt.ok)
		}
	}
	// A host user above the range: the outer IDs above the range have no
	// guest ID.
	big := Plan{Rootless: true, HostUID: 70000, HostGID: 70000,
		SubUID: Range{Start: 100000, Count: 65536}, SubGID: Range{Start: 100000, Count: 65536}}
	if gu, gg, ok := big.HostToGuest(0, 0); !ok || gu != 70000 || gg != 70000 {
		t.Errorf("HostToGuest(0, 0) = %d, %d, %v; want the host user", gu, gg, ok)
	}
	if _, _, ok := big.HostToGuest(65537, 65537); ok {
		t.Error("HostToGuest mapped an ID above the range")
	}
}

func TestRootPlan(t *testing.T) {
	p := Plan{HostUID: 0, HostGID: 0}
	if p.OuterUIDMap() != nil || p.OuterGIDMap() != nil {
		t.Error("root plan has outer maps")
	}
	if u, g := p.InnerMappings(); u != nil || g != nil {
		t.Error("root plan has inner mappings")
	}
	if hu, hg, ok := p.GuestToHost(1000, 1001); !ok || hu != 1000 || hg != 1001 {
		t.Errorf("GuestToHost = %d, %d, %v", hu, hg, ok)
	}
	if _, _, ok := p.GuestToHost(-5, 0); ok {
		t.Error("negative ID mapped")
	}
	if gu, gg, ok := p.HostToGuest(1000, 1001); !ok || gu != 1000 || gg != 1001 {
		t.Errorf("HostToGuest = %d, %d, %v", gu, gg, ok)
	}
	if _, _, ok := p.HostToGuest(0, -5); ok {
		t.Error("negative ID mapped back")
	}
	if err := p.WriteMappings(1); err == nil {
		t.Error("WriteMappings of a root plan did not fail")
	}
}

func TestParseSubIDs(t *testing.T) {
	data := `# comment
alice:100000:65536

bob:165536:65536
30033:300000:1000
30033:400000:70000
broken line
alice:x:1
`
	got, err := ParseSubIDs(strings.NewReader(data), "bob", 30033)
	if err != nil {
		t.Fatal(err)
	}
	want := []Range{{165536, 65536}, {300000, 1000}, {400000, 70000}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := ParseSubIDs(strings.NewReader(data), "alice", 1); err == nil {
		t.Fatal("malformed line of the user is not an error")
	}
	got, err = ParseSubIDs(strings.NewReader("carol:-1:5\n"), "dave", 7)
	if err != nil || len(got) != 0 {
		t.Fatalf("lines of other users must be skipped: %v %v", got, err)
	}
	for _, bad := range []string{"u:1:0", "u:-1:10", "u:4294967290:100", "u:1:99999999999"} {
		if _, err := ParseSubIDs(strings.NewReader(bad), "u", 1); err == nil {
			t.Errorf("%q is not an error", bad)
		}
	}
}

// TestParseRangeLimits checks the limits of the IDs in the two readers of a
// subordinate ID file.
func TestParseRangeLimits(t *testing.T) {
	for _, c := range []struct {
		ids  string
		want Range // the zero value for a range that is not valid
	}{
		{"0:1", Range{0, 1}},
		{"0:4294967295", Range{0, 4294967295}},
		{"1:4294967294", Range{1, 4294967294}},
		{"4294967294:1", Range{4294967294, 1}},
		{"0:4294967296", Range{}},
		{"1:4294967295", Range{}},
		{"4294967294:2", Range{}},
		{"4294967295:1", Range{}},
		{"1:9223372036854775807", Range{}},
		{"9223372036854775807:1", Range{}},
		{"1:9223372036854775808", Range{}},
		{"-9223372036854775808:1", Range{}},
		{"1:-1", Range{}},
		{":1", Range{}},
		{"1:", Range{}},
	} {
		var want []Range
		if c.want != (Range{}) {
			want = []Range{c.want}
		}
		line := "u:" + c.ids + "\n"
		got, err := ParseSubIDs(strings.NewReader(line), "u", 1)
		if !reflect.DeepEqual(got, want) || (err == nil) != (want != nil) {
			t.Errorf("ParseSubIDs of %q: %v, %v, want %v", c.ids, got, err, want)
		}
		if got := allRanges([]byte(line)); !reflect.DeepEqual(got, want) {
			t.Errorf("allRanges of %q: %v, want %v", c.ids, got, want)
		}
	}
}

func TestPlanFor(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	uidf := write("subuid", "sandtest:100:100\nsandtest:100000:65536\n")
	gidf := write("subgid", "30033:200000:65536\n")
	p, err := planFor("sandtest", 30033, 30033, uidf, gidf)
	if err != nil {
		t.Fatal(err)
	}
	want := Plan{Rootless: true, HostUID: 30033, HostGID: 30033, SubUID: Range{100000, 65536}, SubGID: Range{200000, 65536}}
	if p != want {
		t.Fatalf("plan = %+v, want %+v", p, want)
	}

	small := write("small", "sandtest:100000:1000\n")
	if _, err := planFor("sandtest", 30033, 30033, small, gidf); err == nil || !strings.Contains(err.Error(), "at least 65536") {
		t.Fatalf("small range: %v", err)
	}
	none := write("none", "other:100000:65536\n")
	if _, err := planFor("sandtest", 30033, 30033, none, gidf); err == nil || !strings.Contains(err.Error(), "usermod") {
		t.Fatalf("no range: %v", err)
	}
	if _, err := planFor("sandtest", 30033, 30033, filepath.Join(dir, "missing"), gidf); err == nil {
		t.Fatal("missing file is not an error")
	}
	self := write("self", "sandtest:30000:65536\n")
	if _, err := planFor("sandtest", 30033, 30033, self, gidf); err == nil || !strings.Contains(err.Error(), "contains the ID") {
		t.Fatalf("range with the own ID: %v", err)
	}
}

func TestPickRange(t *testing.T) {
	for _, c := range []struct {
		name, data string
		hostID     int
		want       Range
		err        string
	}{
		{"one range", "user:100000:65536\n", 1000, Range{100000, 65536}, ""},
		{"by UID", "1000:100000:65536\n", 1000, Range{100000, 65536}, ""},
		{"first large range", "user:100:100\nuser:200000:70000\n", 1000, Range{200000, 70000}, ""},
		{"split ranges", "user:100000:32768\nuser:200000:32768\n", 1000, Range{}, "has no range of at least 65536 IDs for user"},
		{"small", "user:100000:10000\n", 1000, Range{}, "has no range of at least 65536 IDs"},
		{"own ID", "user:0:65536\n", 1000, Range{}, "contains the ID 1000 of the user itself"},
		{"own ID, then a good range", "user:0:65536\nuser:200000:65536\n", 1000, Range{200000, 65536}, ""},
		{"none", "other:100000:65536\n", 1000, Range{}, "has no subordinate IDs for user"},
		{"bad line", "user:x:65536\n", 1000, Range{}, "bad range"},
	} {
		got, err := PickRange(strings.NewReader(c.data), "/etc/subuid", "user", 1000, c.hostID)
		if c.err == "" {
			if err != nil || got != c.want {
				t.Errorf("%s: %+v, %v, want %+v", c.name, got, err, c.want)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.err) || strings.Contains(err.Error(), "usermod") {
			t.Errorf("%s: %+v, %v, want an error with %q and no hint", c.name, got, err, c.err)
		}
	}
}

func TestFindToolMissing(t *testing.T) {
	old := mapToolDirs
	mapToolDirs = []string{t.TempDir()}
	defer func() { mapToolDirs = old }()
	t.Setenv("PATH", t.TempDir())
	if _, err := FindTool("newuidmap"); err == nil || !strings.Contains(err.Error(), "uidmap") {
		t.Fatalf("err = %v", err)
	}
}

func TestFreeRange(t *testing.T) {
	for _, c := range []struct {
		name, uids, gids string
		own              []int
		want             int
	}{
		{"empty files", "", "", []int{1000}, 100000},
		{"another user", "other:100000:65536\n", "", []int{1000}, 165536},
		{"only in subgid", "", "other:100000:65536\n", []int{1000}, 165536},
		{"out of order", "b:165536:65536\na:100000:65536\n", "a:100000:65536\nb:165536:65536\nc:231072:65536\n", nil, 296608},
		{"a gap", "a:100000:65536\nb:231072:65536\n", "", nil, 165536},
		{"a gap that is too small", "a:100000:65536\nb:200000:65536\n", "", nil, 265536},
		{"one range in another", "a:100000:500000\nb:200000:10\n", "", nil, 600000},
		{"low ranges", "a:0:10\nb:1000:65536\n", "", nil, 100000},
		{"the ID of the user", "", "", []int{120000}, 120001},
		{"lines that are not valid", "x\na:b:c\na:-1:5\n#a:100000:65536\na:100000:0\na:1:99999999999999999999\n", "", nil, 100000},
	} {
		got := FreeRange([]byte(c.uids), []byte(c.gids), c.own...)
		if want := (Range{Start: c.want, Count: MinRange}); got != want {
			t.Errorf("%s: %+v, want %+v", c.name, got, want)
		}
	}
	if got, want := AddCommand("me", Range{Start: 165536, Count: 65536}), "usermod --add-subuids 165536-231071 --add-subgids 165536-231071 me"; got != want {
		t.Errorf("AddCommand = %q, want %q", got, want)
	}
}

func FuzzFreeRange(f *testing.F) {
	f.Add("a:100000:65536\n", "b:165536:65536\n")
	f.Add("a:1:4294967294\n", "")
	f.Fuzz(func(t *testing.T, uids, gids string) {
		got := FreeRange([]byte(uids), []byte(gids))
		if got.Start < freeMin || got.Count != MinRange {
			t.Fatalf("bad range %+v", got)
		}
		for _, r := range append(allRanges([]byte(uids)), allRanges([]byte(gids))...) {
			if got.Start < r.Start+r.Count && r.Start < got.Start+got.Count {
				t.Fatalf("%+v uses IDs of %+v", got, r)
			}
		}
	})
}

func FuzzParseSubIDs(f *testing.F) {
	f.Add("alice:100000:65536\n", "alice", 1000)
	f.Add("1000:1:2\n#x\n\n", "", 1000)
	f.Add("a:4294967294:1", "a", 0)
	f.Fuzz(func(t *testing.T, data, name string, uid int) {
		rs, err := ParseSubIDs(strings.NewReader(data), name, uid)
		if err != nil {
			return
		}
		for _, r := range rs {
			if r.Start < 0 || r.Count <= 0 || r.Start+r.Count-1 > maxID {
				t.Fatalf("bad range %+v", r)
			}
		}
	})
}
