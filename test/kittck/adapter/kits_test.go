package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/itbm-labs/sandpit/internal/kits"
)

func TestVersionTag(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"host-mount-version-v1", "host-mount-version-v2", "lonely-v1", "plain", "a-v1x"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{
		"host-mount-version-v1": kits.BuildRepository + "/host-mount-version:v1",
		"host-mount-version-v2": kits.BuildRepository + "/host-mount-version:v2",
		"lonely-v1":             "",
		"plain":                 "",
		"a-v1x":                 "",
	} {
		if got := versionTag(filepath.Join(root, dir)); got != want {
			t.Errorf("versionTag(%s) = %q, want %q", dir, got, want)
		}
	}
}

func TestSplitArgs(t *testing.T) {
	root := t.TempDir()
	work, err := kits.OpenFolder(writeKit(t, root, "hello", testWorkload))
	if err != nil {
		t.Fatal(err)
	}
	mixin, err := kits.OpenFolder(writeKit(t, root, "extra", testMixin))
	if err != nil {
		t.Fatal(err)
	}
	ops := []*kitOperand{{folder: work}, {folder: mixin}}
	per, dropped := splitArgs(ops, map[string]string{"colour": "c", "size": "s", "stray": "x"})
	if !reflect.DeepEqual(per, []map[string]string{{"colour": "c"}, {"size": "s"}}) || !reflect.DeepEqual(dropped, []string{"stray"}) {
		t.Fatalf("per kit %v, dropped %v", per, dropped)
	}
	ops = append(ops, &kitOperand{operand: "example.com/k:1"})
	per, dropped = splitArgs(ops, map[string]string{"stray": "x"})
	if per[2]["stray"] != "x" || per[0] != nil || dropped != nil {
		t.Fatalf("per kit %v, dropped %v", per, dropped)
	}
}

func TestOpenOperand(t *testing.T) {
	op, err := openOperand("example.com/kits/a:1")
	if err != nil || op.folder != nil || op.operand != "example.com/kits/a:1" {
		t.Fatalf("reference %+v %v", op, err)
	}
	if _, err := openOperand("/no/such/kit/folder"); err == nil {
		t.Fatal("a missing folder is not an error")
	}
	dir := writeKit(t, t.TempDir(), "hello", testWorkload)
	op, err = openOperand(dir)
	if err != nil || op.folder == nil || !op.declares("colour") || op.declares("size") {
		t.Fatalf("folder %+v %v", op, err)
	}
}

func TestClaimLimitAndMerge(t *testing.T) {
	got, err := claimLimit(func(string) string { return " sbx@1, ,com.docker.sandbox/volume@1" })
	want := map[string]bool{"com.docker.sandbox/sbx@1": true, "com.docker.sandbox/volume@1": true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("claimLimit %v %v", got, err)
	}
	if got, err := claimLimit(func(string) string { return "" }); got != nil || err != nil {
		t.Fatalf("an empty limit %v %v", got, err)
	}
	if m := mergeTypes([]string{"volume@1", "sbx@1"}, []string{"com.docker.sandbox/volume@1"}, nil); !reflect.DeepEqual(m, []string{"com.docker.sandbox/sbx@1", "com.docker.sandbox/volume@1"}) {
		t.Fatalf("mergeTypes %v", m)
	}
	if m := mergeTypes(); m != nil {
		t.Fatalf("mergeTypes of nothing %v", m)
	}
}

func TestLastLine(t *testing.T) {
	if got := lastLine([]byte("a\n b \n\n")); got != "b" {
		t.Fatalf("lastLine %q", got)
	}
	if got := lastLine(nil); got != "" {
		t.Fatalf("lastLine of nothing %q", got)
	}
}
