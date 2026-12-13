package mirror

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Open keeps the good entries, and removes the files of a stopped write,
// files without a record and records that do not agree with their file.
func TestOpenReload(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	pull(t, f.guest(nil), "test/app:v1")
	manifest, blobs := imageDigests(t, img)
	usage := f.m.Usage()
	f.m.Close()
	dir := f.m.dir

	junk := map[string][]byte{
		"tmp/blob-123": []byte("partial"),
		"blobs/sha256/" + strings.Repeat("1", 64):   []byte("no record"),
		"blobs/sha256/not-a-digest":                 []byte("x"),
		"meta/" + strings.Repeat("2", 64) + ".json": []byte(`{"media_type":"application/octet-stream","size":1}`),
		"meta/" + strings.Repeat("3", 64) + ".json": []byte(`not json`),
		"meta/" + strings.Repeat("4", 64) + ".json": []byte(`{"media_type":"application/octet-stream","size":5}`),
		"blobs/sha256/" + strings.Repeat("4", 64):   []byte("size 6"),
		"meta/" + strings.Repeat("5", 64) + ".json": []byte(`{"media_type":"text/html","size":3}`),
		"blobs/sha256/" + strings.Repeat("5", 64):   []byte("abc"),
		"meta/other.json":                           []byte(`{}`),
		"meta/" + strings.Repeat("6", 64) + ".json": bytes.Repeat([]byte(" "), maxMetaBytes+1),
		"meta/" + strings.Repeat("7", 64) + ".json": []byte(`{"media_type":"application/vnd.oci.image.manifest.v1+json","size":5000000}`),
		"blobs/sha256/" + strings.Repeat("7", 64):   []byte("x"),
	}
	for p, b := range junk {
		if err := os.WriteFile(filepath.Join(dir, p), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A link in place of a blob file is dropped, and never followed.
	target := filepath.Join(t.TempDir(), "target")
	os.WriteFile(target, []byte("keep"), 0o600)
	lh := strings.Repeat("8", 64)
	os.WriteFile(filepath.Join(dir, "meta", lh+".json"), []byte(`{"media_type":"application/octet-stream","size":4}`), 0o600)
	if err := os.Symlink(target, filepath.Join(dir, "blobs", "sha256", lh)); err != nil {
		t.Fatal(err)
	}

	m := f.open(dir)
	if m.Usage() != usage {
		t.Errorf("usage %d after Open, want %d", m.Usage(), usage)
	}
	var want []string
	for _, d := range append(blobs, manifest) {
		want = append(want, d.Hex)
	}
	got := dirNames(t, m.blobDir)
	if len(got) != len(want) {
		t.Errorf("blob files %v, want %v", got, want)
	}
	if n := dirNames(t, m.metaDir); len(n) != len(want) {
		t.Errorf("records %v", n)
	}
	if n := dirNames(t, m.tmpDir); len(n) != 0 {
		t.Errorf("temporary files %v", n)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Errorf("the link target changed: %q %v", b, err)
	}
	// The entries keep their sources.
	for _, d := range blobs {
		if c, ok := m.lookup(Request{Registry: testHost, Repo: "test/app", Digest: d.String()}); !ok || !c.fresh {
			t.Errorf("entry %s after Open: %+v %v", d, c, ok)
		}
	}
}

// With too little free disk space, the mirror sends the data and keeps
// nothing.
func TestLowDiskSpace(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	f.m.freeBytes = func(string) (int64, error) { return MinFreeBytes, nil }
	f.m.minFree = MinFreeBytes
	content := make([]byte, 4096)
	rand.Read(content)
	d := f.reg.pushBlob("test/app", content)
	srv := f.guest(nil)
	resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("get: %d", resp.StatusCode)
	}
	if f.m.Usage() != 0 || len(f.blobFiles()) != 0 {
		t.Errorf("the mirror kept data with too little space")
	}
	// An unknown free space does not stop the cache.
	f.m.freeBytes = func(string) (int64, error) { return 0, errors.New("unknown") }
	mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d.String()+"?ns="+testHost, nil)
	if f.m.Usage() != int64(len(content)) {
		t.Errorf("usage %d with an unknown free space", f.m.Usage())
	}
}

// The tag cache, the policy checks and the connection setups have limits.
func TestStateLimits(t *testing.T) {
	c := newClock()
	s := newSandboxState()
	for i := 0; i < maxTags+10; i++ {
		s.setTag(strings.Repeat("k", i+1), desc{}, c.Now())
	}
	if len(s.tags) > maxTags {
		t.Errorf("%d tags", len(s.tags))
	}
	for i := 0; i < maxSeen+10; i++ {
		s.markSeen(Request{Registry: "r", Repo: strings.Repeat("a", i+1)}, c.Now())
	}
	if len(s.seen) > maxSeen {
		t.Errorf("%d seen", len(s.seen))
	}
	// A time in the future does not count.
	s.markSeen(Request{Registry: "r", Repo: "x"}, c.Now().Add(TagTTL))
	if s.seenRecently(Request{Registry: "r", Repo: "x"}, c.Now()) {
		t.Error("a future time counts")
	}
}

// The idle pass forgets sandboxes, and Forget removes one.
func TestPruneSandboxes(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	f.m.sandbox("a").touch(f.clock.Now())
	f.clock.Add(sandboxIdle / 2)
	f.m.sandbox("b").touch(f.clock.Now())
	f.clock.Add(sandboxIdle/2 + 1)
	f.m.pruneSandboxes()
	f.m.mu.Lock()
	_, a := f.m.sandboxes["a"]
	_, b := f.m.sandboxes["b"]
	f.m.mu.Unlock()
	if a || !b {
		t.Errorf("after the idle pass: a %v, b %v", a, b)
	}
	f.m.Forget("b")
	f.m.mu.Lock()
	n := len(f.m.sandboxes)
	f.m.mu.Unlock()
	if n != 0 {
		t.Errorf("%d sandboxes after Forget", n)
	}
}

func TestOpenErrors(t *testing.T) {
	if _, err := Open(Options{}); err == nil {
		t.Error("Open with no folder")
	}
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	if _, err := Open(Options{Dir: file}); err == nil {
		t.Error("Open on a file")
	}
}

// A cache write that started before a Clear does not add its entry.
func TestClearDuringWrite(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	content := []byte("data of a download that runs during a Clear")
	sum := sha256.Sum256(content)
	req, err := ParseRequest(http.MethodGet, "/v2/test/app/blobs/sha256:"+hex.EncodeToString(sum[:]), "ns="+testHost)
	if err != nil {
		t.Fatal(err)
	}
	w := f.m.newWriter(int64(len(content)))
	if w == nil {
		t.Fatal("no cache writer")
	}
	w.Write(content)
	if _, err := f.m.Clear(); err != nil {
		t.Fatal(err)
	}
	w.commit(req, blobMediaType, int64(len(content)))
	if f.m.Usage() != 0 || len(f.blobFiles()) != 0 {
		t.Error("a write from before the Clear went into the cache")
	}
	if n := len(dirNames(t, f.m.tmpDir)); n != 0 {
		t.Errorf("%d temporary files after the write", n)
	}

	w = f.m.newWriter(int64(len(content)))
	w.Write(content)
	w.commit(req, blobMediaType, int64(len(content)))
	if f.m.Usage() != int64(len(content)) {
		t.Errorf("usage %d after a write that started after the Clear", f.m.Usage())
	}
}
