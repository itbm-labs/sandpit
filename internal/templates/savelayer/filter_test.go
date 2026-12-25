package savelayer

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// ent is one tar entry of a test.
type ent struct {
	hdr  tar.Header
	body string
}

var testTime = time.Date(2026, 5, 4, 3, 2, 1, 500_000_000, time.UTC)

func reg(name, body string) ent {
	return ent{hdr: tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(body)), ModTime: testTime}, body: body}
}

func dir(name string) ent {
	return ent{hdr: tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755, ModTime: testTime}}
}

func symlink(name, target string) ent {
	return ent{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777, ModTime: testTime}}
}

func hardlink(name, target string) ent {
	return ent{hdr: tar.Header{Typeflag: tar.TypeLink, Name: name, Linkname: target, Mode: 0o644, ModTime: testTime}}
}

func whiteout(name string) ent { return reg(name, "") }

// mkTar writes the entries as a tar stream.
func mkTar(t testing.TB, entries ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.hdr
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatalf("write header %q: %v", h.Name, err)
		}
		if e.body != "" {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// readTar reads a tar stream. It fails the test when the stream is not
// valid.
func readTar(t testing.TB, b []byte) []ent {
	t.Helper()
	var out []ent
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("read the output: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ent{hdr: *h, body: string(body)})
	}
}

// rawEntry makes a tar stream with one entry and no data. It writes the
// header block itself, because the tar writer refuses some names.
func rawEntry(name string, typ byte) []byte {
	b := make([]byte, 512*3)
	copy(b, name)
	copy(b[100:], "0000644\x00")
	copy(b[108:], "0000000\x00")
	copy(b[116:], "0000000\x00")
	copy(b[124:], "00000000000\x00")
	copy(b[136:], "00000000000\x00")
	b[156] = typ
	copy(b[157:], "target")
	copy(b[257:], "ustar\x0000")
	copy(b[148:], "        ")
	var sum int
	for _, c := range b[:512] {
		sum += int(c)
	}
	copy(b[148:], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

// names gives "type name" for each entry, with the link target.
func names(es []ent) []string {
	var out []string
	for _, e := range es {
		s := string(e.hdr.Typeflag) + " " + e.hdr.Name
		if e.hdr.Linkname != "" {
			s += " -> " + e.hdr.Linkname
		}
		out = append(out, s)
	}
	return out
}

func filterBytes(t testing.TB, in []byte, o Options) ([]byte, Result, error) {
	t.Helper()
	var out bytes.Buffer
	res, err := Filter(context.Background(), bytes.NewReader(in), &out, o)
	return out.Bytes(), res, err
}

// capability gives a version 2 file capability.
func capability() string {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b, 0x02000000)
	binary.LittleEndian.PutUint32(b[4:], 1<<10) // CAP_NET_BIND_SERVICE
	return string(b)
}

func TestFilterKeeps(t *testing.T) {
	file := reg("usr/bin/tool", "binary")
	file.hdr.Mode = 0o104755 // setuid, and a type bit that goes
	file.hdr.Uid, file.hdr.Gid = 1000, 1001
	file.hdr.Uname, file.hdr.Gname = "agent", "agent"
	file.hdr.PAXRecords = map[string]string{
		paxCapability:                "",
		"SCHILY.xattr.user.comment":  "guest data",
		"LIBARCHIVE.creationtime":    "1",
		"SCHILY.xattr.trusted.thing": "x",
	}
	file.hdr.PAXRecords[paxCapability] = capability()
	bad := reg("usr/bin/bad", "x")
	bad.hdr.PAXRecords = map[string]string{paxCapability: "short"}
	fifo := ent{hdr: tar.Header{Typeflag: tar.TypeFifo, Name: "run/pipe", Mode: 0o600}}
	d := dir("usr/bin")
	d.hdr.Name = "usr/bin" // no slash
	in := mkTar(t, dir("usr/"), d, file, bad, symlink("usr/bin/link", "../../etc/passwd"), fifo,
		hardlink("usr/bin/tool2", "usr/bin/tool"))
	out, res, err := filterBytes(t, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := readTar(t, out)
	want := []string{"5 usr/", "5 usr/bin/", "0 usr/bin/tool", "0 usr/bin/bad", "2 usr/bin/link -> ../../etc/passwd",
		"6 run/pipe", "1 usr/bin/tool2 -> usr/bin/tool"}
	if !slices.Equal(names(got), want) {
		t.Fatalf("entries:\n%q\nwant\n%q", names(got), want)
	}
	if res.Entries != int64(len(want)) || res.Bytes != int64(len(out)) || res.DroppedCount != 0 {
		t.Errorf("result = %+v", res)
	}
	h := got[2].hdr
	if h.Mode != 0o4755 || h.Uid != 1000 || h.Gid != 1001 || h.Uname != "" || h.Gname != "" || got[2].body != "binary" {
		t.Errorf("tool header = %+v", h)
	}
	// The tar writer of the test rounds the time to whole seconds.
	if !h.ModTime.Equal(testTime.Round(time.Second)) {
		t.Errorf("tool time = %v", h.ModTime)
	}
	if len(h.PAXRecords) != 1 || h.PAXRecords[paxCapability] != capability() {
		t.Errorf("tool PAX records = %q", h.PAXRecords)
	}
	if len(got[3].hdr.PAXRecords) != 0 {
		t.Errorf("bad capability kept: %q", got[3].hdr.PAXRecords)
	}
}

func TestFilterDrops(t *testing.T) {
	dev := ent{hdr: tar.Header{Typeflag: tar.TypeChar, Name: "dev/null", Devmajor: 1, Devminor: 3}}
	blk := ent{hdr: tar.Header{Typeflag: tar.TypeBlock, Name: "dev/sda"}}
	cont := ent{hdr: tar.Header{Typeflag: tar.TypeCont, Name: "cont"}}
	whFile := reg(".wh.withdata", "data")
	whDir := dir("d/.wh.sub/")
	global := ent{hdr: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "global", PAXRecords: map[string]string{"comment": "x"}}}
	in := mkTar(t, global, dir("./"), dir("d/"), dev, blk, cont, whFile, whDir, whiteout(".wh..wh..opq"),
		whiteout("d/.wh..wh.plnk"), whiteout("d/.wh.."), whiteout("d/.wh.gone"), whiteout("d/.wh..wh..opq"),
		reg("kept", "k"), hardlink("link-later", "later"), reg("later", "l"), hardlink("self", "self"),
		dir("adir/"), hardlink("link-dir", "adir"), symlink("sym", "kept"), hardlink("link-sym", "sym"))
	out, res, err := filterBytes(t, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"5 d/", "0 d/.wh.gone", "0 d/.wh..wh..opq", "0 kept", "0 later", "5 adir/", "2 sym -> kept"}
	if got := readTar(t, out); !slices.Equal(names(got), want) {
		t.Errorf("entries:\n%q\nwant\n%q", names(got), want)
	}
	wantDropped := []string{"/dev/null", "/dev/sda", "/cont", "/.wh.withdata", "/d/.wh.sub", "/.wh..wh..opq",
		"/d/.wh..wh.plnk", "/d/.wh..", "/link-later", "/self", "/link-dir", "/link-sym"}
	if !slices.Equal(res.Dropped, wantDropped) || res.DroppedCount != int64(len(wantDropped)) {
		t.Errorf("dropped = %q (%d), want %q", res.Dropped, res.DroppedCount, wantDropped)
	}
}

func TestFilterWhiteoutShape(t *testing.T) {
	wh := whiteout("etc/.wh.motd")
	wh.hdr.Mode, wh.hdr.Uid, wh.hdr.Gid, wh.hdr.Uname = 0o644, 5, 6, "x"
	out, _, err := filterBytes(t, mkTar(t, dir("etc/"), wh), Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := readTar(t, out)
	h := got[1].hdr
	if h.Typeflag != tar.TypeReg || h.Mode != 0 || h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Size != 0 {
		t.Errorf("whiteout header = %+v", h)
	}
}

func TestFilterInvalid(t *testing.T) {
	long := strings.Repeat("a/", MaxPath/2) + "x"
	bigID := reg("big-id", "")
	bigID.hdr.Uid = 1 << 33
	emptyLink := symlink("s", "")
	tests := []struct {
		name    string
		entries []ent
	}{
		{"absolute", []ent{reg("/etc/passwd", "x")}},
		{"dot dot", []ent{reg("../x", "x")}},
		{"dot dot inside", []ent{reg("a/../b", "x")}},
		{"double slash", []ent{reg("a//b", "x")}},
		{"dot first", []ent{reg("./a", "x")}},
		{"dot inside", []ent{reg("a/./b", "x")}},
		{"too long", []ent{reg(long, "x")}},
		{"big owner ID", []ent{bigID}},
		{"empty link target", []ent{emptyLink}},
		{"bad hard link target", []ent{reg("a", "x"), hardlink("b", "../a")}},
		{"absolute hard link target", []ent{reg("a", "x"), hardlink("b", "/a")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := filterBytes(t, mkTar(t, tc.entries...), Options{})
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
		})
	}
	// Broken streams.
	good := mkTar(t, reg("a", strings.Repeat("x", 3000)))
	for name, in := range map[string][]byte{
		"root as file":    rawEntry("./", tar.TypeReg),
		"file with slash": rawEntry("file/", tar.TypeReg),
		"link with slash": rawEntry("link/", tar.TypeSymlink),
		"truncated":       good[:1024],
		"not a tar":       bytes.Repeat([]byte("garbage!"), 200),
		"bad header":      append(bytes.Repeat([]byte{0xff}, 512), make([]byte, 1024)...),
	} {
		if _, _, err := filterBytes(t, in, Options{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	// Data after the end of the archive is read and ignored.
	out, _, err := filterBytes(t, append(good, "trailing data"...), Options{})
	if err != nil || len(readTar(t, out)) != 1 {
		t.Errorf("trailing data: err = %v", err)
	}
	// An empty stream is an empty layer.
	out, res, err := filterBytes(t, nil, Options{})
	if err != nil || res.Entries != 0 || len(readTar(t, out)) != 0 {
		t.Errorf("empty stream: %+v, %v", res, err)
	}
}

// TestFilterWriteErr checks that an error of the tar writer, which can
// quote a name of the sandbox, does not go into the error of Filter.
func TestFilterWriteErr(t *testing.T) {
	f := &filter{seen: 7}
	err := f.writeErr(errors.New(`archive/tar: cannot encode header: PAX cannot encode Name="sk-ant-sandpit-` + alnum32 + `"`))
	if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), alnum32) || !strings.Contains(err.Error(), "number 7") {
		t.Errorf("tar writer error = %v", err)
	}
	if err := f.writeErr(io.ErrClosedPipe); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("pipe error = %v", err)
	}
	limit := fmt.Errorf("x: %w", ErrLimit)
	if err := f.writeErr(limit); err != limit {
		t.Errorf("limit error = %v", err)
	}
}

func TestFilterExclude(t *testing.T) {
	in := mkTar(t, dir("tmp/"), reg("tmp/x", "x"), whiteout(".wh.tmp"), whiteout("tmp/.wh..wh..opq"), reg("tmpx", "y"),
		dir("home/"), dir("home/agent/"), reg("home/agent/.bash_history", "ls"), whiteout("home/agent/.wh..bash_history"),
		reg("home/agent/.bashrc", "rc"), dir("home/agent/.agentcfg/"), dir("home/agent/.agentcfg/projects/"),
		reg("home/agent/.agentcfg/projects/p.json", "{}"), reg("home/agent/.agentcfg/settings.json", "{}"),
		hardlink("home/agent/h2", "home/agent/.bash_history"))
	out, res, err := filterBytes(t, in, Options{Exclude: []string{"/tmp", "home/agent/.bash_history", "/home/agent/.agentcfg/projects"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"0 tmpx", "5 home/", "5 home/agent/", "0 home/agent/.bashrc", "5 home/agent/.agentcfg/",
		"0 home/agent/.agentcfg/settings.json"}
	if got := readTar(t, out); !slices.Equal(names(got), want) {
		t.Errorf("entries:\n%q\nwant\n%q", names(got), want)
	}
	// The hard link to an excluded file has no data in the output.
	if !slices.Equal(res.Dropped, []string{"/home/agent/h2"}) {
		t.Errorf("dropped = %q", res.Dropped)
	}
	for _, bad := range []string{"", "/", ".", "..", "/../x", "a//b", "a/./b", "a\x00b"} {
		if _, _, err := filterBytes(t, in, Options{Exclude: []string{bad}}); err == nil || errors.Is(err, ErrInvalid) {
			t.Errorf("exclusion %q: err = %v", bad, err)
		}
	}
}

func TestFilterLimits(t *testing.T) {
	in := mkTar(t, reg("a", "1"), reg("b", "2"), reg("c", "3"), reg("d", strings.Repeat("x", 10000)))
	if _, _, err := filterBytes(t, in, Options{MaxEntries: 3}); !errors.Is(err, ErrLimit) {
		t.Errorf("entries: err = %v, want ErrLimit", err)
	}
	if _, _, err := filterBytes(t, in, Options{MaxEntries: 4}); err != nil {
		t.Errorf("4 entries: err = %v", err)
	}
	if _, _, err := filterBytes(t, in, Options{MaxBytes: 8000}); !errors.Is(err, ErrLimit) {
		t.Errorf("bytes: err = %v, want ErrLimit", err)
	}
	if _, _, err := filterBytes(t, in, Options{MaxBytes: int64(len(in))}); err != nil {
		t.Errorf("exact bytes: err = %v", err)
	}
	// Excluded data counts too: the input is limited, not only the output.
	if _, _, err := filterBytes(t, in, Options{MaxBytes: 8000, Exclude: []string{"d"}}); !errors.Is(err, ErrLimit) {
		t.Errorf("excluded bytes: err = %v, want ErrLimit", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Filter(ctx, bytes.NewReader(in), io.Discard, Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: err = %v", err)
	}
}

// testScanner gives a scanner with a sandbox placeholder and the generic
// patterns.
func testScanner() (*Scanner, string) {
	ph := "sk-ant-sandpit-" + alnum32
	pats := append([]Pattern{
		{Name: "placeholder of anthropic", Value: []byte(ph)},
		{Name: "secret of github", Value: []byte("ghs_realsecretvalue12345")},
	}, generic()...)
	return NewScanner(pats), ph
}

func TestFilterFindings(t *testing.T) {
	s, ph := testScanner()
	big := strings.Repeat("a", 70<<10-10) + ph + "\n" + strings.Repeat("b", 10<<10)
	capPH := reg("bin/capped", "x")
	capPH.hdr.PAXRecords = map[string]string{paxCapability: "\x00\x00\x00\x02" + "ghs_realsecret\x00\x00"}
	in := mkTar(t,
		reg("clean", "nothing here"),
		reg("home/agent/.config/tool.json", `{"key":"`+ph+`"}`),
		reg("big.bin", big),
		reg("dir/ghs_realsecretvalue12345", "named"),
		symlink("link", "/tmp/"+ph),
		reg("generic", "OTHER=sk-sandpit-"+strings.Repeat("Q", 32)+"\n"),
		reg("multi\x1b[31m", "ghs_realsecretvalue12345 and "+ph),
		reg("after", "clean data after the findings"),
	)
	var out bytes.Buffer
	res, err := Filter(context.Background(), bytes.NewReader(in), &out, Options{Scanner: s})
	if !errors.Is(err, ErrFindings) {
		t.Fatalf("err = %v, want ErrFindings", err)
	}
	want := []Finding{
		{"/home/agent/.config/tool.json", FindingContent, "placeholder of anthropic"},
		{"/home/agent/.config/tool.json", FindingContent, "placeholder sk-ant-sandpit-"},
		{"/big.bin", FindingContent, "placeholder of anthropic"},
		{"/big.bin", FindingContent, "placeholder sk-ant-sandpit-"},
		{"/dir/ghs_realsecretvalue12345", FindingName, "secret of github"},
		{"/link", FindingLink, "placeholder of anthropic"},
		{"/link", FindingLink, "placeholder sk-ant-sandpit-"},
		{"/generic", FindingContent, "placeholder sk-sandpit-"},
		{"/multi?[31m", FindingContent, "placeholder of anthropic"},
		{"/multi?[31m", FindingContent, "secret of github"},
		{"/multi?[31m", FindingContent, "placeholder sk-ant-sandpit-"},
	}
	if !slices.Equal(res.Findings, want) {
		t.Errorf("findings:\n%q\nwant\n%q", res.Findings, want)
	}
	if res.FindingFiles != 6 {
		t.Errorf("FindingFiles = %d, want 6", res.FindingFiles)
	}
	// Nothing after the first finding goes to the output, and no
	// finding holds a value.
	if bytes.Contains(out.Bytes(), []byte("clean data after")) || bytes.Contains(out.Bytes(), []byte("named")) {
		t.Error("the output has data after the first finding")
	}
	for _, f := range res.Findings {
		if strings.Contains(f.Path+f.Name, alnum32) {
			t.Errorf("a finding has the value: %q", f)
		}
	}
	// A capability with a secret value. The capability has the size of
	// version 2, so Filter keeps it and scans it.
	capS := NewScanner([]Pattern{{Name: "s", Value: []byte("ghs_realsecret")}})
	_, res, err = filterBytes(t, mkTar(t, capPH), Options{Scanner: capS})
	if !errors.Is(err, ErrFindings) || len(res.Findings) != 1 || res.Findings[0].Kind != FindingXattr {
		t.Errorf("capability: %v %+v", err, res)
	}
	// A hard link name and a whiteout name are scanned too.
	_, res, err = filterBytes(t, mkTar(t, reg("a", "x"), hardlink("hl-"+ph, "a"), whiteout(".wh."+ph)), Options{Scanner: s})
	if !errors.Is(err, ErrFindings) || res.FindingFiles != 2 {
		t.Errorf("link and whiteout names: %v %+v", err, res)
	}
	// Excluded and dropped entries are not scanned.
	_, _, err = filterBytes(t, mkTar(t, reg("tmp/x", ph), ent{hdr: tar.Header{Typeflag: tar.TypeChar, Name: "dev/" + ph}}),
		Options{Scanner: s, Exclude: []string{"/tmp"}})
	if err != nil {
		t.Errorf("excluded: err = %v", err)
	}
}

func TestFilterFindingsCap(t *testing.T) {
	s, ph := testScanner()
	var entries []ent
	for i := range MaxFindings + 20 {
		entries = append(entries, reg(fmt.Sprintf("f%03d", i), ph))
	}
	_, res, err := filterBytes(t, mkTar(t, entries...), Options{Scanner: s})
	if !errors.Is(err, ErrFindings) || len(res.Findings) != MaxFindings || res.FindingFiles != MaxFindings+20 {
		t.Errorf("err = %v, %d findings, %d files", err, len(res.Findings), res.FindingFiles)
	}
}

func TestFilterScrubbers(t *testing.T) {
	ca := newTestCA(t, "Sandpit Local CA test")
	bundle := "-----BEGIN CERTIFICATE-----\nMIIBother\n-----END CERTIFICATE-----\n"
	withCA := bundle + "# BEGIN Sandpit CA (written by sandpit-init)\n" + ca.pem + "# END Sandpit CA\n"
	gitcfg := "[core]\n\teditor = vim\n[user]\n\tname = \"Host User\"\n\temail = \"host@example.com\"\n"
	big := reg("etc/ssl/certs/huge.pem", strings.Repeat("x", MaxScrubSize+1))
	in := mkTar(t,
		reg("etc/ssl/certs/ca-certificates.crt", withCA),
		symlink("etc/ssl/certs/0a1b2c3d.0", "sandpit.pem"),
		symlink("etc/ssl/certs/9f8e7d6c.0", "other.pem"),
		reg("etc/ssl/certs/only-ca.pem", ca.pem),
		hardlink("etc/ssl/certs/only-ca-link.pem", "etc/ssl/certs/only-ca.pem"),
		big,
		reg("home/agent/.gitconfig", gitcfg),
		reg("etc/docker/certs.d/_default/hosts.toml", "# written by sandpit-init\nserver = \"x\"\n"),
		reg("etc/docker/certs.d/other/hosts.toml", "# written by sandpit-init\n"),
		// A hard link at a path that a scrubber reads goes: it would
		// keep the content of its target, which no scrubber read. A
		// hard link to a scrubbed file stays.
		reg("opt/bundle.pem", withCA),
		hardlink("etc/pki/tls/certs/ca-bundle.crt", "opt/bundle.pem"),
		hardlink("opt/ca-link", "etc/ssl/certs/ca-certificates.crt"),
	)
	o := Options{
		Scanner: NewScanner([]Pattern{{Name: "host email", Value: []byte("host@example.com")}}),
		Scrubbers: []Scrubber{
			CABundleScrubber([][]byte{ca.der}),
			GitIdentityScrubber("/home/agent", "Host User", "host@example.com"),
			MarkerFileScrubber("/etc/docker/certs.d/_default/hosts.toml", "# written by sandpit-init"),
		},
	}
	out, res, err := filterBytes(t, in, o)
	if err != nil {
		t.Fatalf("err = %v, findings %q", err, res.Findings)
	}
	got := readTar(t, out)
	want := []string{"0 etc/ssl/certs/ca-certificates.crt", "2 etc/ssl/certs/9f8e7d6c.0 -> other.pem", "0 home/agent/.gitconfig",
		"0 etc/docker/certs.d/other/hosts.toml", "0 opt/bundle.pem", "1 opt/ca-link -> etc/ssl/certs/ca-certificates.crt"}
	if !slices.Equal(names(got), want) {
		t.Fatalf("entries:\n%q\nwant\n%q", names(got), want)
	}
	if got[0].body != bundle || got[0].hdr.Size != int64(len(bundle)) {
		t.Errorf("bundle = %q", got[0].body)
	}
	if got[2].body != "[core]\n\teditor = vim\n" {
		t.Errorf("gitconfig = %q", got[2].body)
	}
	if !slices.Equal(res.Dropped, []string{"/etc/ssl/certs/only-ca-link.pem", "/etc/ssl/certs/huge.pem",
		"/etc/pki/tls/certs/ca-bundle.crt"}) {
		t.Errorf("dropped = %q", res.Dropped)
	}
}

// TestFilterUnpacks checks that the output unpacks over a base folder, with
// the whiteouts and the opaque folder.
func TestFilterUnpacks(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"etc/motd", "etc/keep", "opt/app/old", "var/gone/x"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte("base"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	in := mkTar(t, dir("etc/"), whiteout("etc/.wh.motd"), reg("etc/new", "new"), dir("opt/"), dir("opt/app/"),
		whiteout("opt/app/.wh..wh..opq"), reg("opt/app/fresh", "fresh"), whiteout(".wh.var"),
		hardlink("etc/new2", "etc/new"), symlink("etc/l", "new"))
	out, _, err := filterBytes(t, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unpack.Tar(context.Background(), bytes.NewReader(out), root, unpack.Options{SkipDevices: true}); err != nil {
		t.Fatal(err)
	}
	var got []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	want := []string{"etc/keep", "etc/l", "etc/new", "etc/new2", "opt/app/fresh"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}

// TestFilterIdempotent checks that the output of Filter goes through Filter
// with no change.
func TestFilterIdempotent(t *testing.T) {
	long := strings.Repeat("deep/", 40) + "file-with-a-long-name-" + strings.Repeat("é", 30)
	f := reg(long, "data")
	f.hdr.PAXRecords = map[string]string{paxCapability: capability()}
	old := reg("old", "x")
	old.hdr.ModTime = time.Unix(-100, 0)
	in := mkTar(t, dir("a/"), f, old, symlink("a/s", strings.Repeat("t", 300)), whiteout("a/.wh.x"),
		hardlink("a/h", long))
	out1, _, err := filterBytes(t, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out2, _, err := filterBytes(t, out1, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out1, out2) {
		t.Error("the second Filter changed the output")
	}
}
