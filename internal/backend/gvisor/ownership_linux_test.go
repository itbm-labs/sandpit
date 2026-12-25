package gvisor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/ownership"
	"github.com/itbm-labs/sandpit/internal/userns"
)

// TestGiveBackRootlessPlan gives files of guest root back through
// "sandpit-vmm give-back" in a new user namespace. As root, it uses its own
// subordinate ranges and writes the maps itself.
func TestGiveBackRootlessPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("this test builds sandpit-vmm")
	}
	if os.Geteuid() != 0 {
		t.Skip("this test makes files of other users")
	}
	// The host user must be the user of the test process, as in
	// TestExportChangesRootlessPlan.
	plan := userns.Plan{Rootless: true,
		SubUID: userns.Range{Start: 200000, Count: 65536}, SubGID: userns.Range{Start: 300000, Count: 65536}}
	old := writeMappings
	writeMappings = directMappings
	t.Cleanup(func() { writeMappings = old })
	vmm, _ := testBinaries(t)

	ws, err := os.MkdirTemp("", "sandpit-owner-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(ws) })
	file := func(name string, uid, gid int) string {
		p := filepath.Join(ws, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(p, uid, gid); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mine := file("mine", 0, 0)
	root := file("root", 200000, 300000)
	data := file("data", 200998, 300998)
	// The IDs of another host user are not in the namespace.
	host := file("host", 54321, 54321)
	group := file("group", 200000, 54321)

	run := func(o ownership.Options) ownership.Report {
		t.Helper()
		// Guest root is the first subordinate ID for a user that is not root.
		user := plan
		user.HostUID, user.HostGID = 1000, 1000
		args, err := ownership.Args(user, []string{ws}, o)
		if err != nil {
			t.Fatal(err)
		}
		out, err := runVMM(context.Background(), vmm, false, plan, args...)
		if err != nil {
			t.Fatal(err)
		}
		var rep ownership.Report
		if err := json.Unmarshal(out, &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	check := func(p string, uid, gid uint32) {
		t.Helper()
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil {
			t.Fatal(err)
		}
		if st.Uid != uid || st.Gid != gid {
			t.Errorf("%s belongs to %d:%d, want %d:%d", p, st.Uid, st.Gid, uid, gid)
		}
	}
	rep := run(ownership.Options{RootOnly: true})
	if rep.Given != 1 || rep.Root != 1 || rep.Other != 1 || rep.Failed != 1 || rep.Incomplete {
		t.Fatalf("report %+v", rep)
	}
	check(root, 0, 0)
	check(mine, 0, 0)
	check(data, 200998, 300998)
	check(host, 54321, 54321)
	// The kernel lets nobody in the namespace change a file of a foreign
	// group.
	check(group, 200000, 54321)
	if rep := run(ownership.Options{}); rep.Given != 1 || rep.Root != 0 {
		t.Fatalf("report %+v", rep)
	}
	check(data, 0, 0)
}
