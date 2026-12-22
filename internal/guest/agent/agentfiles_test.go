//go:build linux

package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/guestproto"
)

// testCredFile is an agent file with a marker, as for a credential file.
func testCredFile() guestproto.AgentFile {
	return guestproto.AgentFile{
		Path:   ".claude/.credentials.json",
		Merge:  map[string]json.RawMessage{"claudeAiOauth": json.RawMessage(`{"accessToken":"placeholder-new","sandpit":1}`)},
		Marker: "sandpit",
		Mode:   0o600,
	}
}

// compactJSON returns s with no white space, for a compare.
func compactJSON(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(s)); err != nil {
		t.Fatalf("compact %q: %v", s, err)
	}
	return b.String()
}

func TestMergeAgentFile(t *testing.T) {
	keep := guestproto.AgentFile{
		Path:      ".claude.json",
		Merge:     map[string]json.RawMessage{"oauthAccount": json.RawMessage(`{"emailAddress":"new@example.com"}`)},
		KeepIfSet: true,
	}
	plain := guestproto.AgentFile{
		Path:  "a.json",
		Merge: map[string]json.RawMessage{"b": json.RawMessage(`2`), "a": json.RawMessage(`"x"`)},
	}
	for _, tc := range []struct {
		name   string
		old    string
		exists bool
		file   guestproto.AgentFile
		res    agentFileResult
		want   string // compact JSON
		err    error
	}{
		{name: "absent", file: testCredFile(), res: agentFileWritten,
			want: `{"claudeAiOauth":{"accessToken":"placeholder-new","sandpit":1}}`},
		{name: "absent with sorted keys", file: plain, res: agentFileWritten, want: `{"a":"x","b":2}`},
		{name: "ours", exists: true, file: testCredFile(), res: agentFileWritten,
			old:  `{"other":true,"claudeAiOauth":{"accessToken":"placeholder-old","sandpit":1},"last":[1]}`,
			want: `{"other":true,"claudeAiOauth":{"accessToken":"placeholder-new","sandpit":1},"last":[1]}`},
		{name: "foreign", exists: true, file: testCredFile(), res: agentFileKept,
			old: `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-real"}}`},
		{name: "foreign string", exists: true, file: testCredFile(), res: agentFileKept,
			old: `{"claudeAiOauth":"token"}`},
		{name: "null counts as not set", exists: true, file: testCredFile(), res: agentFileWritten,
			old:  `{"claudeAiOauth":null}`,
			want: `{"claudeAiOauth":{"accessToken":"placeholder-new","sandpit":1}}`},
		{name: "other keys stay", exists: true, file: testCredFile(), res: agentFileWritten,
			old:  `{"mcpServers":{"x":{"command":"y"}}}`,
			want: `{"mcpServers":{"x":{"command":"y"}},"claudeAiOauth":{"accessToken":"placeholder-new","sandpit":1}}`},
		{name: "unchanged", exists: true, file: testCredFile(), res: agentFileUnchanged,
			old: "{\n  \"claudeAiOauth\": {\"accessToken\": \"placeholder-new\", \"sandpit\": 1}\n}\n"},
		{name: "keep if set", exists: true, file: keep, res: agentFileUnchanged,
			old: `{"oauthAccount":{"emailAddress":"user@example.com"}}`},
		{name: "keep if set, not set", exists: true, file: keep, res: agentFileWritten,
			old:  `{"numStartups":3}`,
			want: `{"numStartups":3,"oauthAccount":{"emailAddress":"new@example.com"}}`},
		{name: "no marker check without a marker", exists: true, file: plain, res: agentFileWritten,
			old: `{"a":"old","b":2}`, want: `{"a":"x","b":2}`},
		{name: "empty file", exists: true, file: plain, res: agentFileWritten, old: " \n", want: `{"a":"x","b":2}`},
		{name: "big numbers stay", exists: true, file: plain, res: agentFileWritten,
			old: `{"n":12345678901234567890123,"f":1.50}`, want: `{"n":12345678901234567890123,"f":1.50,"a":"x","b":2}`},
		{name: "array", exists: true, file: plain, old: `[]`, err: errAgentFileNotJSON},
		{name: "not JSON", exists: true, file: plain, old: `{"a":`, err: errAgentFileNotJSON},
		{name: "two keys with one name", exists: true, file: plain, old: `{"z":1,"z":2}`, err: errAgentFileNotJSON},
		{name: "data after the object", exists: true, file: plain, old: `{} {}`, err: errAgentFileNotJSON},
		{name: "null file", exists: true, file: plain, old: `null`, err: errAgentFileNotJSON},
		{name: "old file too large", exists: true, file: plain,
			old: `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileSize) + `"}`, err: errAgentFileTooLarge},
		{name: "merged file too large", exists: true, file: plain,
			old: `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileSize-20) + `"}`, err: errAgentFileMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, res, err := mergeAgentFile([]byte(tc.old), tc.exists, tc.file)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error %v, want %v", err, tc.err)
			}
			if err != nil {
				if strings.Contains(err.Error(), "xxxx") {
					t.Errorf("the error quotes the file: %v", err)
				}
				return
			}
			if res != tc.res {
				t.Fatalf("result %d, want %d", res, tc.res)
			}
			if res != agentFileWritten {
				if out != nil {
					t.Errorf("data %q for result %d", out, res)
				}
				return
			}
			if got := compactJSON(t, string(out)); got != tc.want {
				t.Errorf("merged:\n%s\nwant\n%s", got, tc.want)
			}
			if !bytes.HasSuffix(out, []byte("}\n")) || (len(out) > 3 && !bytes.Contains(out, []byte("\n  \""))) {
				t.Errorf("the file has no indent or no new line at the end:\n%s", out)
			}
		})
	}
}

// homeForTest makes a home folder of the agent user, and returns its path
// with the UID and GID of the agent user.
func homeForTest(t *testing.T) (string, int, int) {
	t.Helper()
	_, uid, gid := agentUserForTest()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(home, uid, gid); err != nil {
		t.Fatal(err)
	}
	return home, uid, gid
}

// statOwner returns the UID, the GID and the permission bits of p.
func statOwner(t *testing.T, p string) (int, int, os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid), fi.Mode().Perm()
}

// A new file and its new folders belong to the agent user. The folders
// have mode 0700, and the file has the mode of the agent file.
func TestWriteAgentFileAbsent(t *testing.T) {
	home, uid, gid := homeForTest(t)
	res, err := writeAgentFile(home, uid, gid, testCredFile())
	if err != nil || res != agentFileWritten {
		t.Fatalf("writeAgentFile = %d, %v", res, err)
	}
	p := filepath.Join(home, ".claude/.credentials.json")
	if got := compactJSON(t, readTestFile(t, p)); got != `{"claudeAiOauth":{"accessToken":"placeholder-new","sandpit":1}}` {
		t.Errorf("the file has %s", got)
	}
	for _, c := range []struct {
		path string
		perm os.FileMode
	}{{filepath.Join(home, ".claude"), 0o700}, {p, 0o600}} {
		u, g, perm := statOwner(t, c.path)
		if u != uid || g != gid || perm != c.perm {
			t.Errorf("%s: %d:%d %v, want %d:%d %v", c.path, u, g, perm, uid, gid, c.perm)
		}
	}
	// Deeper folders, and no temporary files stay.
	deep := guestproto.AgentFile{Path: "a/b/c.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(`1`)}}
	if _, err := writeAgentFile(home, uid, gid, deep); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, ".claude"), filepath.Join(home, "a/b")} {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".sandpit-agent-file-") {
				t.Errorf("a temporary file stays: %s", filepath.Join(d, e.Name()))
			}
		}
	}
}

// A file that Sandpit wrote gets the new values, and a file with a value
// that Sandpit did not write stays as it is. A file with the values
// already is not written.
func TestWriteAgentFileOursForeignUnchanged(t *testing.T) {
	home, uid, gid := homeForTest(t)
	p := filepath.Join(home, ".claude/.credentials.json")
	if _, err := writeAgentFile(home, uid, gid, testCredFile()); err != nil {
		t.Fatal(err)
	}

	// Unchanged: the file is not written again.
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if res, err := writeAgentFile(home, uid, gid, testCredFile()); err != nil || res != agentFileUnchanged {
		t.Fatalf("same values: %d, %v", res, err)
	}
	if fi, _ := os.Stat(p); !fi.ModTime().Equal(old) {
		t.Errorf("the file was written again")
	}

	// Ours: the file gets the new value, and the mode of the agent file.
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	f := testCredFile()
	f.Merge["claudeAiOauth"] = json.RawMessage(`{"accessToken":"placeholder-2","sandpit":1}`)
	if res, err := writeAgentFile(home, uid, gid, f); err != nil || res != agentFileWritten {
		t.Fatalf("ours: %d, %v", res, err)
	}
	if !strings.Contains(readTestFile(t, p), "placeholder-2") {
		t.Errorf("the file has no new value: %s", readTestFile(t, p))
	}
	if _, _, perm := statOwner(t, p); perm != 0o600 {
		t.Errorf("mode %v, want 0600", perm)
	}

	// With no mode in the agent file, the file keeps its mode.
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	f.Mode = 0
	f.Merge["claudeAiOauth"] = json.RawMessage(`{"accessToken":"placeholder-3","sandpit":1}`)
	if _, err := writeAgentFile(home, uid, gid, f); err != nil {
		t.Fatal(err)
	}
	if _, _, perm := statOwner(t, p); perm != 0o640 {
		t.Errorf("mode %v, want 0640", perm)
	}

	// Foreign: a login of the user stays.
	foreign := `{"claudeAiOauth":{"accessToken":"real-login"}}`
	writeTestFile(t, p, foreign, 0o600)
	if err := os.Chown(p, uid, gid); err != nil {
		t.Fatal(err)
	}
	if res, err := writeAgentFile(home, uid, gid, testCredFile()); err != nil || res != agentFileKept {
		t.Fatalf("foreign: %d, %v", res, err)
	}
	if got := readTestFile(t, p); got != foreign {
		t.Errorf("the foreign file changed to %s", got)
	}
}

// writeAgentFile refuses symbolic links at each step and writes nothing
// through them.
func TestWriteAgentFileLinks(t *testing.T) {
	outside := t.TempDir()
	target := filepath.Join(outside, "target.json")
	writeTestFile(t, target, `{"claudeAiOauth":{"sandpit":1}}`, 0o600)

	for _, tc := range []struct {
		name string
		prep func(t *testing.T, home string)
		want string
	}{
		{"file is a link", func(t *testing.T, home string) {
			if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(home, ".claude/.credentials.json")); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		{"folder is a link", func(t *testing.T, home string) {
			if err := os.Symlink(outside, filepath.Join(home, ".claude")); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		{"folder is a file", func(t *testing.T, home string) {
			writeTestFile(t, filepath.Join(home, ".claude"), "x", 0o600)
		}, "not a folder"},
		{"file is a folder", func(t *testing.T, home string) {
			if err := os.MkdirAll(filepath.Join(home, ".claude/.credentials.json"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
		{"file is a FIFO", func(t *testing.T, home string) {
			if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(home, ".claude/.credentials.json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, uid, gid := homeForTest(t)
			tc.prep(t, home)
			res, err := writeAgentFile(home, uid, gid, testCredFile())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("writeAgentFile = %d, %v; want an error with %q", res, err, tc.want)
			}
			if got := readTestFile(t, target); got != `{"claudeAiOauth":{"sandpit":1}}` {
				t.Errorf("the target changed to %s", got)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 1 {
				t.Errorf("the folder of the target has %d entries", len(entries))
			}
		})
	}

	// The home folder itself must not be a link.
	home, uid, gid := homeForTest(t)
	link := filepath.Join(filepath.Dir(home), "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAgentFile(link, uid, gid, testCredFile()); err == nil || !strings.Contains(err.Error(), "home folder") {
		t.Errorf("home is a link: %v", err)
	}
	if _, err := writeAgentFile(filepath.Join(home, "none"), uid, gid, testCredFile()); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("no home: %v", err)
	}
}

// A file of more than MaxAgentFileSize bytes, and a file that is not a JSON
// object, stay as they are.
func TestWriteAgentFileOversize(t *testing.T) {
	home, uid, gid := homeForTest(t)
	p := filepath.Join(home, "big.json")
	big := `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileSize) + `"}`
	writeTestFile(t, p, big, 0o600)
	if err := os.Chown(p, uid, gid); err != nil {
		t.Fatal(err)
	}
	f := guestproto.AgentFile{Path: "big.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(`1`)}}
	if _, err := writeAgentFile(home, uid, gid, f); !errors.Is(err, errAgentFileTooLarge) {
		t.Fatalf("oversize: %v", err)
	}
	if readTestFile(t, p) != big {
		t.Error("the large file changed")
	}
	near := `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileSize-12) + `"}`
	writeTestFile(t, p, near, 0o600)
	if _, err := writeAgentFile(home, uid, gid, f); !errors.Is(err, errAgentFileMerged) {
		t.Fatalf("merged oversize: %v", err)
	}
	if readTestFile(t, p) != near {
		t.Error("the file changed")
	}
	writeTestFile(t, p, "not json", 0o600)
	if _, err := writeAgentFile(home, uid, gid, f); !errors.Is(err, errAgentFileNotJSON) {
		t.Fatalf("not JSON: %v", err)
	}
}

// As root, writeAgentFile refuses a file of another user and a folder of
// another user. A folder of root is good.
func TestWriteAgentFileOwners(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to make files of other users")
	}
	home, uid, gid := homeForTest(t)
	other := uid + 1
	// A file of root: the agent user may not read it.
	p := filepath.Join(home, "root.json")
	writeTestFile(t, p, `{"secret":"root-only"}`, 0o600)
	f := guestproto.AgentFile{Path: "root.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(`1`)}}
	if _, err := writeAgentFile(home, uid, gid, f); !errors.Is(err, errAgentFileOwner) {
		t.Errorf("a file of root: %v", err)
	}
	if readTestFile(t, p) != `{"secret":"root-only"}` {
		t.Error("the file of root changed")
	}
	// A folder of another user.
	d := filepath.Join(home, "otherdir")
	if err := os.Mkdir(d, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(d, other, other); err != nil {
		t.Fatal(err)
	}
	f.Path = "otherdir/x.json"
	if _, err := writeAgentFile(home, uid, gid, f); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Errorf("a folder of another user: %v", err)
	}
	// A home folder of another user.
	if err := os.Chown(home, other, other); err != nil {
		t.Fatal(err)
	}
	f.Path = "x.json"
	if _, err := writeAgentFile(home, uid, gid, f); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Errorf("a home folder of another user: %v", err)
	}
	// A folder of root is good, and the new file belongs to the agent
	// user.
	if err := os.Chown(home, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAgentFile(home, uid, gid, f); err != nil {
		t.Fatalf("a home folder of root: %v", err)
	}
	if u, g, _ := statOwner(t, filepath.Join(home, "x.json")); u != uid || g != gid {
		t.Errorf("the file belongs to %d:%d, want %d:%d", u, g, uid, gid)
	}
}

// The boot step writes Config.Files into the home folder of the agent
// user. The hello answer lists the feature.
func TestAgentFilesBoot(t *testing.T) {
	g := startGuest(t, guestproto.Config{Files: []guestproto.AgentFile{testCredFile()}}, nil)
	waitBoot(t, g)
	home := filepath.Join(g.root, "home/agent")
	p := filepath.Join(home, ".claude/.credentials.json")
	if got := compactJSON(t, readTestFile(t, p)); got != `{"claudeAiOauth":{"accessToken":"placeholder-new","sandpit":1}}` {
		t.Errorf("the file has %s", got)
	}
	if !strings.Contains(g.log.String(), "wrote the agent file ~/.claude/.credentials.json") {
		t.Errorf("the log does not tell the file:\n%s", g.log.String())
	}
	if strings.Contains(g.log.String(), "placeholder") {
		t.Errorf("the log has the data of the file:\n%s", g.log.String())
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); !slices.Contains(resp.Features, guestproto.FeatureAgentFiles) {
		t.Errorf("hello lists %q, want %q in them", resp.Features, guestproto.FeatureAgentFiles)
	}
}

// Config.Files that are not valid go to the log, and the boot goes on.
func TestAgentFilesBootInvalid(t *testing.T) {
	bad := testCredFile()
	bad.Path = "../escape.json"
	g := startGuest(t, guestproto.Config{Files: []guestproto.AgentFile{bad}}, nil)
	waitBoot(t, g)
	if !strings.Contains(g.log.String(), "write the agent files: agent files: file 0") {
		t.Errorf("the log does not tell the error:\n%s", g.log.String())
	}
	if _, err := os.Lstat(filepath.Join(g.root, "home/escape.json")); err == nil {
		t.Error("the file escaped the home folder")
	}
}

// OpAgentFiles writes the files in a running sandbox, and tells the files
// that failed.
func TestAgentFilesOp(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	waitBoot(t, g)
	home := filepath.Join(g.root, "home/agent")
	other := guestproto.AgentFile{Path: ".codex/auth.json", Merge: map[string]json.RawMessage{"tokens": json.RawMessage(`{"id_token":"p"}`)}}
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpAgentFiles, Files: []guestproto.AgentFile{testCredFile(), other}})
	if err != nil || !resp.OK {
		t.Fatalf("agent files: %+v, %v", resp, err)
	}
	for _, p := range []string{".claude/.credentials.json", ".codex/auth.json"} {
		if _, err := os.Stat(filepath.Join(home, p)); err != nil {
			t.Errorf("~/%s: %v", p, err)
		}
	}
	// No files: OK.
	if resp := g.call(guestproto.Request{Op: guestproto.OpAgentFiles}); !resp.OK {
		t.Errorf("no files: %+v", resp)
	}
	// A request that is not valid.
	bad := other
	bad.Path = "/etc/passwd"
	resp, err = g.client.Call(guestproto.Request{Op: guestproto.OpAgentFiles, Files: []guestproto.AgentFile{bad}})
	if err == nil || resp.OK || !strings.Contains(resp.Error, "not relative") {
		t.Errorf("absolute path: %+v, %v", resp, err)
	}
	// A file that fails: the answer names it, and the other file is
	// written.
	if err := os.Symlink("/etc/passwd", filepath.Join(home, "link.json")); err != nil {
		t.Fatal(err)
	}
	link := guestproto.AgentFile{Path: "link.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(`"top-secret"`)}}
	third := guestproto.AgentFile{Path: "third.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(`3`)}}
	resp, err = g.client.Call(guestproto.Request{Op: guestproto.OpAgentFiles, Files: []guestproto.AgentFile{link, third}})
	if err == nil || resp.OK || !strings.Contains(resp.Error, "~/link.json: the file is a symbolic link") {
		t.Errorf("link: %+v, %v", resp, err)
	}
	if strings.Contains(resp.Error, "top-secret") || strings.Contains(g.log.String(), "top-secret") {
		t.Errorf("the error or the log has the data of the file")
	}
	if _, err := os.Stat(filepath.Join(home, "third.json")); err != nil {
		t.Errorf("the other file: %v", err)
	}
	// A foreign file is not an error.
	writeTestFile(t, filepath.Join(home, ".claude/.credentials.json"), `{"claudeAiOauth":{"accessToken":"real"}}`, 0o600)
	_, uid, gid := agentUserForTest()
	if err := os.Chown(filepath.Join(home, ".claude/.credentials.json"), uid, gid); err != nil {
		t.Fatal(err)
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpAgentFiles, Files: []guestproto.AgentFile{testCredFile()}}); !resp.OK {
		t.Errorf("foreign: %+v", resp)
	}
	if !strings.Contains(g.log.String(), "kept the agent file ~/.claude/.credentials.json") {
		t.Errorf("the log does not tell the kept file:\n%s", g.log.String())
	}
}

func FuzzMergeAgentFile(f *testing.F) {
	f.Add([]byte(`{"claudeAiOauth":{"accessToken":"a","sandpit":1},"x":1}`), true, "claudeAiOauth", []byte(`{"accessToken":"b","sandpit":1}`), false, "sandpit")
	f.Add([]byte(`{"claudeAiOauth":{"accessToken":"real"}}`), true, "claudeAiOauth", []byte(`{"sandpit":1}`), false, "sandpit")
	f.Add([]byte(`{"oauthAccount":{"e":"x"}}`), true, "oauthAccount", []byte(`{"e":"y"}`), true, "")
	f.Add([]byte(``), false, "k", []byte(`null`), false, "")
	f.Add([]byte(`{"k":null,"k2":[1,2,{"a":"\u00e9"}]}`), true, "k", []byte(`"v"`), false, "m")
	f.Add([]byte(`{"a":1,"a":2}`), true, "a", []byte(`3`), false, "")
	f.Add([]byte("{\"\xff\":1}"), true, "b", []byte(`1e400`), false, "")
	f.Fuzz(func(t *testing.T, old []byte, exists bool, key string, value []byte, keepIfSet bool, marker string) {
		file := guestproto.AgentFile{
			Path:      "f.json",
			Merge:     map[string]json.RawMessage{key: value},
			KeepIfSet: keepIfSet,
			Marker:    marker,
		}
		if file.Validate() != nil {
			return
		}
		out, res, err := mergeAgentFile(old, exists, file)
		if err != nil {
			if out != nil {
				t.Fatal("data with an error")
			}
			return
		}
		switch res {
		case agentFileKept, agentFileUnchanged:
			if out != nil || !exists {
				t.Fatalf("result %d with data %q, exists %v", res, out, exists)
			}
			return
		case agentFileWritten:
		default:
			t.Fatalf("result %d", res)
		}
		if len(out) > guestproto.MaxAgentFileSize {
			t.Fatalf("merged file of %d bytes", len(out))
		}
		members, err := decodeJSONObject(out)
		if err != nil {
			t.Fatalf("the merged file is not a JSON object: %v\n%s", err, out)
		}
		got := map[string]json.RawMessage{}
		for _, m := range members {
			got[m.key] = m.value
		}
		v, ok := got[key]
		if !ok {
			t.Fatalf("the merged file has no key %q:\n%s", key, out)
		}
		if !keepIfSet && !jsonEqual(v, value) {
			t.Fatalf("the key %q has %s, want %s", key, v, value)
		}
		// The other keys of the old file stay, with their values.
		if exists {
			oldMembers, err := decodeJSONObject(old)
			if err != nil {
				t.Fatalf("the old file is not an object, but the merge took it: %v", err)
			}
			for _, m := range oldMembers {
				if m.key == key {
					continue
				}
				if !jsonEqual(got[m.key], m.value) {
					t.Fatalf("the key %q changed from %s to %s", m.key, m.value, got[m.key])
				}
			}
			if len(members) < len(oldMembers) {
				t.Fatalf("the merge removed keys")
			}
		}
		// A second merge changes nothing.
		if _, res, err := mergeAgentFile(out, true, file); err != nil || res == agentFileWritten {
			t.Fatalf("second merge: %d, %v", res, err)
		}
	})
}
