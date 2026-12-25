package envfile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/hosttest"
)

func testDigest(n int) string { return fmt.Sprintf("sha256:%064x", n) }

func TestTrustStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")
	ts := NewTrustStore(filepath.Join(dir, "env-trust.json"))
	file := filepath.Join(t.TempDir(), "proj", FileName)

	check := func(digest string, want TrustState) {
		t.Helper()
		got, err := ts.Check(file, digest)
		if err != nil || got != want {
			t.Fatalf("Check = %v, %v; want %v", got, err, want)
		}
	}
	// A missing store file is an empty store.
	check(testDigest(1), TrustNew)
	if _, err := os.Stat(ts.Path()); !os.IsNotExist(err) {
		t.Fatalf("Check made the store file: %v", err)
	}
	if err := ts.Trust(file, testDigest(1)); err != nil {
		t.Fatal(err)
	}
	check(testDigest(1), TrustTrusted)
	check(testDigest(2), TrustChanged)
	// A path that is not clean is the same file.
	if got, err := ts.Check(filepath.Dir(file)+"/./"+FileName, testDigest(1)); err != nil || got != TrustTrusted {
		t.Fatalf("Check of an unclean path = %v, %v", got, err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(ts.Path())
		if err != nil {
			t.Fatal(err)
		}
		if m := fi.Mode().Perm(); m != 0o600 {
			t.Fatalf("store mode %o, want 600", m)
		}
		di, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if m := di.Mode().Perm(); m != 0o700 {
			t.Fatalf("folder mode %o, want 700", m)
		}
	}
	// A new store reads the same file.
	ts2 := NewTrustStore(ts.Path())
	if got, err := ts2.Check(file, testDigest(1)); err != nil || got != TrustTrusted {
		t.Fatalf("second store: %v, %v", got, err)
	}
	if err := ts.Trust(file, testDigest(2)); err != nil {
		t.Fatal(err)
	}
	check(testDigest(2), TrustTrusted)
	check(testDigest(1), TrustChanged)
	if err := ts.Forget(file); err != nil {
		t.Fatal(err)
	}
	check(testDigest(2), TrustNew)
	if err := ts.Forget(file); err != nil {
		t.Fatalf("second Forget: %v", err)
	}
	// No temporary files stay.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("folder has %d entries, want 1", len(entries))
	}
	for _, s := range []TrustState{TrustNew, TrustChanged, TrustTrusted, 7} {
		if s.String() == "" {
			t.Fatalf("no text for %d", int(s))
		}
	}
}

func TestTrustStoreArguments(t *testing.T) {
	ts := NewTrustStore(filepath.Join(t.TempDir(), "env-trust.json"))
	abs := filepath.Join(t.TempDir(), FileName)
	if _, err := ts.Check("rel/"+FileName, testDigest(1)); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative path: %v", err)
	}
	for _, d := range []string{"", "sha256:abc", "md5:" + strings.Repeat("0", 64), "sha256:" + strings.Repeat("G", 64)} {
		if err := ts.Trust(abs, d); err == nil {
			t.Fatalf("digest %q accepted", d)
		}
	}
	if err := ts.Forget("x"); err == nil {
		t.Fatal("Forget of a relative path")
	}
}

func TestTrustStoreBadFile(t *testing.T) {
	abs := filepath.Join(t.TempDir(), FileName)
	for _, tc := range []struct {
		name, data, want string
	}{
		{"not json", "{", "not valid"},
		{"unknown field", `{"version":1,"files":{},"extra":true}`, "not valid"},
		{"version", `{"version":2,"files":{}}`, "version 2"},
		{"two values", `{"version":1,"files":{}} {}`, "more than one"},
		{"relative key", `{"version":1,"files":{"a/sandpit.yaml":{"sha256":"` + testDigest(1) + `"}}}`, "not valid"},
		{"bad digest", `{"version":1,"files":{"/a/sandpit.yaml":{"sha256":"x"}}}`, "not valid"},
		{"too large", `{"version":1,"files":{}}` + strings.Repeat(" ", MaxTrustFile), "larger than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "env-trust.json")
			if err := os.WriteFile(p, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			ts := NewTrustStore(p)
			if _, err := ts.Check(abs, testDigest(1)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check: %v; want %q", err, tc.want)
			}
			// Trust does not replace a store that it cannot read.
			if err := ts.Trust(abs, testDigest(1)); err == nil {
				t.Fatal("Trust replaced a bad store")
			}
		})
	}
	t.Run("empty", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "env-trust.json")
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := NewTrustStore(p).Check(abs, testDigest(1)); err != nil || got != TrustNew {
			t.Fatalf("empty store: %v, %v", got, err)
		}
	})
	t.Run("folder", func(t *testing.T) {
		if _, err := NewTrustStore(t.TempDir()).Check(abs, testDigest(1)); err == nil {
			t.Fatal("a folder is a store")
		}
	})
	if runtime.GOOS != "windows" {
		t.Run("writable by others", func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "env-trust.json")
			if err := os.WriteFile(p, []byte(`{"version":1,"files":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0o666); err != nil {
				t.Fatal(err)
			}
			if _, err := NewTrustStore(p).Check(abs, testDigest(1)); err == nil || !strings.Contains(err.Error(), "other users") {
				t.Fatalf("Check: %v", err)
			}
		})
	}
}

func TestTrustStorePrune(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	files := map[string]trustRecord{}
	for i := range 5 {
		files[fmt.Sprintf("/p/%d/%s", i, FileName)] = trustRecord{SHA256: testDigest(i), TrustedAt: base.Add(time.Duration(i) * time.Minute)}
	}
	prune(files, 3)
	if len(files) != 3 {
		t.Fatalf("%d entries, want 3", len(files))
	}
	for i := range 2 {
		if _, ok := files[fmt.Sprintf("/p/%d/%s", i, FileName)]; ok {
			t.Fatalf("entry %d stays; the oldest entries must go", i)
		}
	}
	prune(files, 3)
	if len(files) != 3 {
		t.Fatal("prune removed an entry from a store that is not full")
	}

	// Trust removes the oldest entry of a full store.
	ts := NewTrustStore(filepath.Join(t.TempDir(), "env-trust.json"))
	now := base
	ts.now = func() time.Time { now = now.Add(time.Minute); return now }
	full := &trustFile{Version: trustVersion, Files: map[string]trustRecord{}}
	for i := range MaxTrusted {
		full.Files[hosttest.Path(fmt.Sprintf("/p/%d/%s", i, FileName))] = trustRecord{SHA256: testDigest(i), TrustedAt: base.Add(-time.Duration(MaxTrusted-i) * time.Minute)}
	}
	if err := ts.write(full); err != nil {
		t.Fatal(err)
	}
	added := hosttest.Path("/new/" + FileName)
	if err := ts.Trust(added, testDigest(9)); err != nil {
		t.Fatal(err)
	}
	tf, err := ts.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(tf.Files) != MaxTrusted {
		t.Fatalf("%d entries, want %d", len(tf.Files), MaxTrusted)
	}
	if _, ok := tf.Files[hosttest.Path("/p/0/"+FileName)]; ok {
		t.Fatal("the oldest entry stays")
	}
	if _, ok := tf.Files[added]; !ok {
		t.Fatal("the new entry is missing")
	}
}
