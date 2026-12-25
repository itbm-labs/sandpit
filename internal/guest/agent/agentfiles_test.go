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

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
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
			old: `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileData) + `"}`, err: errAgentFileTooLarge},
		{name: "merged file too large", exists: true, file: plain,
			old: `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileData-20) + `"}`, err: errAgentFileMerged},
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

// A file of more than MaxAgentFileData bytes, and a file that is not a JSON
// object, stay as they are.
func TestWriteAgentFileOversize(t *testing.T) {
	home, uid, gid := homeForTest(t)
	p := filepath.Join(home, "big.json")
	big := `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileData) + `"}`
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
	near := `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileData-12) + `"}`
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
		if len(out) > guestproto.MaxAgentFileData {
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

// testMCPFile is an MCP entry of a JSON file, as for Claude Code.
func testMCPFile(token string) guestproto.AgentFile {
	v := `{"type":"http","url":"http://mcp.sandpit.internal:8811/mcp","headers":{"Authorization":"Bearer ` + token + `"}}`
	if token == "" {
		v = `null`
	}
	return guestproto.AgentFile{
		Path:        ".claude.json",
		Merge:       map[string]json.RawMessage{"mcp-gateway": json.RawMessage(v)},
		Mode:        0o600,
		Format:      guestproto.AgentFileFormatJSON,
		Under:       "mcpServers",
		OwnedPrefix: "http://mcp.sandpit.internal:",
	}
}

// The entries of a JSON file under AgentFile.Under, with and without an
// owned prefix.
func TestMergeAgentFileUnder(t *testing.T) {
	const (
		ours    = `{"type":"http","url":"http://mcp.sandpit.internal:8811/mcp","headers":{"Authorization":"Bearer sandpit-mcp-new"}}`
		oursOld = `{"type":"http","url":"http://mcp.sandpit.internal:8811/mcp","headers":{"Authorization":"Bearer sandpit-mcp-old"}}`
		user    = `{"command":"npx","args":["docs"]}`
		foreign = `{"type":"http","url":"https://mcp.example.com/mcp"}`
	)
	mcp := testMCPFile("sandpit-mcp-new")
	remove := testMCPFile("")
	two := testMCPFile("sandpit-mcp-new")
	two.Merge = map[string]json.RawMessage{"mcp-gateway": json.RawMessage(ours), "second": json.RawMessage(`{"url":"http://mcp.sandpit.internal:1/x"}`)}
	nested := guestproto.AgentFile{Path: "n.json", Format: guestproto.AgentFileFormatJSON, Under: "a.b",
		Merge: map[string]json.RawMessage{"k": json.RawMessage(`1`)}}
	legacy := guestproto.AgentFile{Path: "l.json", Format: guestproto.AgentFileFormatJSON, Under: "x",
		Merge: map[string]json.RawMessage{"k": json.RawMessage(`"new"`)}}
	topOwned := guestproto.AgentFile{Path: "t.json", OwnedPrefix: "sandpit:",
		Merge: map[string]json.RawMessage{"k": json.RawMessage(`"sandpit:new"`)}}
	for _, tc := range []struct {
		name   string
		old    string
		exists bool
		file   guestproto.AgentFile
		res    agentFileResult
		kept   []string
		want   string // compact JSON
		err    error
	}{
		{name: "absent", file: mcp, res: agentFileWritten, want: `{"mcpServers":{"mcp-gateway":` + ours + `}}`},
		{name: "empty file", exists: true, old: "\n", file: mcp, res: agentFileWritten, want: `{"mcpServers":{"mcp-gateway":` + ours + `}}`},
		{name: "other keys and entries stay", exists: true, file: mcp, res: agentFileWritten,
			old:  `{"numStartups":3,"mcpServers":{"docs":` + user + `},"z":[1]}`,
			want: `{"numStartups":3,"mcpServers":{"docs":` + user + `,"mcp-gateway":` + ours + `},"z":[1]}`},
		{name: "ours is replaced in its place", exists: true, file: mcp, res: agentFileWritten,
			old:  `{"mcpServers":{"a":1,"mcp-gateway":` + oursOld + `,"b":2}}`,
			want: `{"mcpServers":{"a":1,"mcp-gateway":` + ours + `,"b":2}}`},
		{name: "an owned string is ours", exists: true, file: mcp, res: agentFileWritten,
			old:  `{"mcpServers":{"mcp-gateway":"http://mcp.sandpit.internal:1"}}`,
			want: `{"mcpServers":{"mcp-gateway":` + ours + `}}`},
		{name: "null entry is not set", exists: true, file: mcp, res: agentFileWritten,
			old:  `{"mcpServers":{"mcp-gateway":null}}`,
			want: `{"mcpServers":{"mcp-gateway":` + ours + `}}`},
		{name: "unchanged", exists: true, file: mcp, res: agentFileUnchanged,
			old: "{\"mcpServers\": {\"mcp-gateway\": " + ours + "}}"},
		{name: "foreign entry stays", exists: true, file: mcp, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: `{"mcpServers":{"mcp-gateway":` + foreign + `}}`},
		{name: "foreign entry stays, other keys merge", exists: true, file: two, res: agentFileWritten, kept: []string{"mcp-gateway"},
			old:  `{"mcpServers":{"mcp-gateway":` + foreign + `}}`,
			want: `{"mcpServers":{"mcp-gateway":` + foreign + `,"second":{"url":"http://mcp.sandpit.internal:1/x"}}}`},
		{name: "a deeper owned string is not ours", exists: true, file: mcp, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: `{"mcpServers":{"mcp-gateway":{"x":{"url":"http://mcp.sandpit.internal:1"}}}}`},
		{name: "null merge location", exists: true, file: mcp, res: agentFileWritten,
			old: `{"mcpServers":null}`, want: `{"mcpServers":{"mcp-gateway":` + ours + `}}`},
		{name: "merge location is an array", exists: true, file: mcp, old: `{"mcpServers":[1]}`, err: errAgentFileUnder},
		{name: "merge location is a string", exists: true, file: mcp, old: `{"mcpServers":"x"}`, err: errAgentFileUnder},
		{name: "merge location has a key two times", exists: true, file: mcp, old: `{"mcpServers":{"a":1,"a":2}}`, err: errAgentFileUnder},
		{name: "remove ours", exists: true, file: remove, res: agentFileWritten,
			old:  `{"x":1,"mcpServers":{"docs":` + user + `,"mcp-gateway":` + oursOld + `}}`,
			want: `{"x":1,"mcpServers":{"docs":` + user + `}}`},
		{name: "remove keeps a foreign entry", exists: true, file: remove, res: agentFileUnchanged,
			old: `{"mcpServers":{"mcp-gateway":` + foreign + `}}`},
		{name: "remove with no entry", exists: true, file: remove, res: agentFileUnchanged, old: `{"x":1}`},
		{name: "remove with no file", file: remove, res: agentFileUnchanged},
		{name: "nested absent", file: nested, res: agentFileWritten, want: `{"a":{"b":{"k":1}}}`},
		{name: "nested with keys", exists: true, file: nested, res: agentFileWritten,
			old: `{"a":{"x":true},"c":0}`, want: `{"a":{"x":true,"b":{"k":1}},"c":0}`},
		{name: "nested not an object", exists: true, file: nested, old: `{"a":{"b":7}}`, err: errAgentFileUnder},
		{name: "nested parent not an object", exists: true, file: nested, old: `{"a":"s"}`, err: errAgentFileUnder},
		{name: "no owned prefix replaces", exists: true, file: legacy, res: agentFileWritten,
			old: `{"x":{"k":"user","j":1}}`, want: `{"x":{"k":"new","j":1}}`},
		{name: "owned prefix at the top level", exists: true, file: topOwned, res: agentFileWritten,
			old: `{"k":"sandpit:old"}`, want: `{"k":"sandpit:new"}`},
		{name: "owned prefix at the top level, foreign", exists: true, file: topOwned, res: agentFileKept, kept: []string{"k"},
			old: `{"k":"user"}`},
		{name: "not JSON", exists: true, file: mcp, old: `{`, err: errAgentFileNotJSON},
		{name: "merged file too large", exists: true, file: mcp,
			old: `{"x":"` + strings.Repeat("x", guestproto.MaxAgentFileData-60) + `"}`, err: errAgentFileMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.file.Validate(); err != nil {
				t.Fatalf("the test file is not valid: %v", err)
			}
			m, err := mergeAgentFileKeys([]byte(tc.old), tc.exists, tc.file)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error %v, want %v", err, tc.err)
			}
			if err != nil {
				if strings.Contains(err.Error(), "sandpit-mcp") || strings.Contains(err.Error(), "xxxx") {
					t.Errorf("the error quotes the data: %v", err)
				}
				return
			}
			if m.res != tc.res || !slices.Equal(m.kept, tc.kept) {
				t.Fatalf("result %d, kept %q; want %d, %q", m.res, m.kept, tc.res, tc.kept)
			}
			if m.res != agentFileWritten {
				if m.out != nil {
					t.Errorf("data %q for result %d", m.out, m.res)
				}
				return
			}
			if got := compactJSON(t, string(m.out)); got != compactJSON(t, tc.want) {
				t.Errorf("merged:\n%s\nwant\n%s", got, compactJSON(t, tc.want))
			}
			// A second merge changes nothing.
			again, err := mergeAgentFileKeys(m.out, true, tc.file)
			if err != nil || again.res == agentFileWritten {
				t.Errorf("second merge: %d, %v", again.res, err)
			}
		})
	}
}

// tomlTestBlock is the block of Sandpit with the MCP entry of Codex.
func tomlTestBlock(token string) string {
	return tomlBlockBegin + "\n" +
		"[mcp_servers.mcp-gateway]\n" +
		"url = \"http://mcp.sandpit.internal:8811/mcp\"\n" +
		"http_headers = { Authorization = \"Bearer " + token + "\" }\n" +
		tomlBlockEnd + "\n"
}

// testTOMLFile is the MCP entry of Codex. An empty token removes it.
func testTOMLFile(token string) guestproto.AgentFile {
	v := `{"url":"http://mcp.sandpit.internal:8811/mcp","http_headers":{"Authorization":"Bearer ` + token + `"}}`
	if token == "" {
		v = "null"
	}
	return guestproto.AgentFile{
		Path:   ".codex/config.toml",
		Merge:  map[string]json.RawMessage{"mcp-gateway": json.RawMessage(v)},
		Format: guestproto.AgentFileFormatTOMLTable,
		Under:  "mcp_servers",
	}
}

func TestMergeAgentFileTOML(t *testing.T) {
	block := tomlTestBlock("sandpit-mcp-new")
	oldBlock := tomlTestBlock("sandpit-mcp-old")
	add := testTOMLFile("sandpit-mcp-new")
	remove := testTOMLFile("")
	for _, tc := range []struct {
		name   string
		old    string
		exists bool
		file   guestproto.AgentFile
		res    agentFileResult
		kept   []string
		want   string
		err    error
	}{
		{name: "absent", file: add, res: agentFileWritten, want: block},
		{name: "empty file", exists: true, file: add, res: agentFileWritten, want: block},
		{name: "user keys stay", exists: true, file: add, res: agentFileWritten,
			old: "model = \"o3\"\n", want: "model = \"o3\"\n\n" + block},
		{name: "no line feed at the end", exists: true, file: add, res: agentFileWritten,
			old: "model = \"o3\"", want: "model = \"o3\"\n\n" + block},
		{name: "blank line at the end", exists: true, file: add, res: agentFileWritten,
			old: "model = \"o3\"\n\n", want: "model = \"o3\"\n\n" + block},
		{name: "user tables stay", exists: true, file: add, res: agentFileWritten,
			old:  "[mcp_servers]\n\n[mcp_servers.docs]\ncommand = \"npx\"\nargs = [\n  \"docs\", # a comment\n]\n",
			want: "[mcp_servers]\n\n[mcp_servers.docs]\ncommand = \"npx\"\nargs = [\n  \"docs\", # a comment\n]\n\n" + block},
		{name: "unchanged", exists: true, file: add, res: agentFileUnchanged, old: "a = 1\n\n" + block},
		{name: "the token changes in the middle", exists: true, file: add, res: agentFileWritten,
			old:  "a = 1\n" + oldBlock + "[profiles.x]\nmodel = \"y\"\n",
			want: "a = 1\n" + block + "[profiles.x]\nmodel = \"y\"\n"},
		{name: "remove", exists: true, file: remove, res: agentFileWritten, old: "a = 1\n\n" + oldBlock, want: "a = 1\n"},
		{name: "remove in the middle", exists: true, file: remove, res: agentFileWritten,
			old: "a = 1\n\n" + oldBlock + "[x]\n", want: "a = 1\n\n[x]\n"},
		{name: "remove with no block", exists: true, file: remove, res: agentFileUnchanged, old: "a = 1\n"},
		{name: "remove with no file", file: remove, res: agentFileUnchanged},
		{name: "remove keeps other tables of the block", exists: true, file: remove, res: agentFileWritten,
			old:  tomlBlockBegin + "\n[mcp_servers.mcp-gateway]\nurl = \"u\"\n[other.k]\nv = 1\n" + tomlBlockEnd + "\n",
			want: tomlBlockBegin + "\n[other.k]\nv = 1\n" + tomlBlockEnd + "\n"},
		{name: "user table", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "[mcp_servers.mcp-gateway]\nurl = \"https://mcp.example.com\"\n"},
		{name: "user table with a quoted name", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "[ mcp_servers . \"mcp-gateway\" ] # mine\nurl = \"x\"\n"},
		{name: "user table with an escape", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "[mcp_servers.\"mcp\\u002Dgateway\"]\nurl = \"x\"\n"},
		{name: "user sub-table", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "[mcp_servers.mcp-gateway.env]\nX = \"1\"\n"},
		{name: "user inline table", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "[mcp_servers]\nmcp-gateway = { url = \"x\" }\n"},
		{name: "user dotted key", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "mcp_servers.mcp-gateway.url = \"x\"\n"},
		{name: "under is a value", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "mcp_servers = {}\n"},
		{name: "under is an array of tables", exists: true, file: add, res: agentFileKept, kept: []string{"mcp-gateway"},
			old: "[[mcp_servers]]\nname = \"x\"\n"},
		{name: "user table and our old block", exists: true, file: add, res: agentFileWritten, kept: []string{"mcp-gateway"},
			old:  "[mcp_servers.mcp-gateway]\nurl = \"x\"\n\n" + oldBlock,
			want: "[mcp_servers.mcp-gateway]\nurl = \"x\"\n"},
		{name: "a header in a string of more lines", exists: true, file: add, res: agentFileWritten,
			old:  "a = \"\"\"\n[mcp_servers.mcp-gateway]\n\"\"\"\n",
			want: "a = \"\"\"\n[mcp_servers.mcp-gateway]\n\"\"\"\n\n" + block},
		{name: "a marker in a literal string of more lines", exists: true, file: add, res: agentFileWritten,
			old:  "a = '''\n" + tomlBlockBegin + "\n'''\n",
			want: "a = '''\n" + tomlBlockBegin + "\n'''\n\n" + block},
		{name: "quotes at the end of a string of more lines", exists: true, file: add, res: agentFileWritten,
			old:  "a = \"\"\"x\"\"\"\"\"\nb = '''y'''''\nc = \"q\\\"#\" # c\n",
			want: "a = \"\"\"x\"\"\"\"\"\nb = '''y'''''\nc = \"q\\\"#\" # c\n\n" + block},
		{name: "CRLF", exists: true, file: add, res: agentFileWritten,
			old: "a = 1\r\n", want: "a = 1\r\n\n" + block},
		{name: "unterminated string", exists: true, file: add, old: "a = \"x\n", err: errAgentFileNotTOML},
		{name: "unterminated string of more lines", exists: true, file: add, old: "a = \"\"\"x\n", err: errAgentFileNotTOML},
		{name: "unterminated array", exists: true, file: add, old: "a = [1,\n", err: errAgentFileNotTOML},
		{name: "too many closing brackets", exists: true, file: add, old: "a = 1]\n", err: errAgentFileNotTOML},
		{name: "text that is not TOML", exists: true, file: add, old: "this is not toml\n", err: errAgentFileNotTOML},
		{name: "bad header", exists: true, file: add, old: "[a] b\n", err: errAgentFileNotTOML},
		{name: "bad escape in a key", exists: true, file: add, old: "[\"\\q\"]\n", err: errAgentFileNotTOML},
		{name: "invalid UTF-8", exists: true, file: add, old: "a = \"\xff\"\n", err: errAgentFileNotTOML},
		{name: "control character in a comment", exists: true, file: add, old: "# \x01\n", err: errAgentFileNotTOML},
		{name: "block with no end", exists: true, file: add, old: tomlBlockBegin + "\n", err: errAgentFileBlock},
		{name: "end with no block", exists: true, file: add, old: tomlBlockEnd + "\n", err: errAgentFileBlock},
		{name: "two blocks", exists: true, file: add, old: oldBlock + oldBlock, err: errAgentFileBlock},
		{name: "key line in the block before a table", exists: true, file: add,
			old: tomlBlockBegin + "\nx = 1\n" + tomlBlockEnd + "\n", err: errAgentFileBlock},
		{name: "key line after the block", exists: true, file: add, old: oldBlock + "\n# c\nx = 1\n", err: errAgentFileTail},
		{name: "old file too large", exists: true, file: add,
			old: "# " + strings.Repeat("x", guestproto.MaxAgentFileData) + "\n", err: errAgentFileTooLarge},
		{name: "merged file too large", exists: true, file: add,
			old: "# " + strings.Repeat("x", guestproto.MaxAgentFileData-100) + "\n", err: errAgentFileMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.file.Validate(); err != nil {
				t.Fatalf("the test file is not valid: %v", err)
			}
			m, err := mergeAgentFileKeys([]byte(tc.old), tc.exists, tc.file)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error %v, want %v", err, tc.err)
			}
			if err != nil {
				if strings.Contains(err.Error(), "sandpit-mcp") || strings.Contains(err.Error(), "xxxx") {
					t.Errorf("the error quotes the data: %v", err)
				}
				return
			}
			if m.res != tc.res || !slices.Equal(m.kept, tc.kept) {
				t.Fatalf("result %d, kept %q; want %d, %q", m.res, m.kept, tc.res, tc.kept)
			}
			if m.res != agentFileWritten {
				if m.out != nil {
					t.Errorf("data %q for result %d", m.out, m.res)
				}
				return
			}
			if string(m.out) != tc.want {
				t.Errorf("merged:\n%s\nwant\n%s", m.out, tc.want)
			}
			again, err := mergeAgentFileKeys(m.out, true, tc.file)
			if err != nil || again.res == agentFileWritten {
				t.Errorf("second merge: %d, %v", again.res, err)
			}
		})
	}
}

// The TOML form of each kind of JSON value.
func TestRenderTOMLTable(t *testing.T) {
	v := `{"s":"a\"b\\c\n\t\u0001\u007f é","i":-3,"f":1.5,"e":1e3,"big":1e300,"b":true,"no":false,` +
		`"arr":[1,"x",[],{"k":2}],"o":{"k k":"v","":1,"n":{"m":[true]}},"empty":{},"bare-key_1":0}`
	got, err := renderTOMLTable([]string{"mcp_servers", "x"}, json.RawMessage(v))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"[mcp_servers.x]",
		`s = "a\"b\\c\n\t\u0001\u007F é"`,
		"i = -3",
		"f = 1.5",
		"e = 1000.0",
		"big = 1e+300",
		"b = true",
		"no = false",
		`arr = [1, "x", [], { k = 2 }]`,
		`o = { "k k" = "v", "" = 1, n = { m = [true] } }`,
		"empty = {}",
		"bare-key_1 = 0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, bad := range []string{
		`{"a":null}`, `{"a":[null]}`, `{"a":{"b":null}}`, `{"a":100000000000000000000}`, `{"a":1e999}`,
		`{"a":` + strings.Repeat("[", maxTOMLDepth+2) + strings.Repeat("]", maxTOMLDepth+2) + `}`,
		`[1]`, `"s"`, `{"a":1,"a":2}`,
	} {
		if _, err := renderTOMLTable([]string{"t"}, json.RawMessage(bad)); !errors.Is(err, errAgentFileTOMLVal) {
			t.Errorf("%s: error %v, want %v", bad, err, errAgentFileTOMLVal)
		}
	}
}

// The scanner finds the kind and the names of each line.
func TestScanTOML(t *testing.T) {
	text := "# c\n" +
		"top = 1\n" +
		"[a . \"b.c\" . 'd']\n" +
		"x.y = \"\"\"\n" +
		"[not.a.table]\n" +
		"\"\"\"\n" +
		"[[arr]] # c\n" +
		"'lit key' = [\n" +
		"  { k = \"}\" },\n" +
		"]\n" +
		"  " + tomlBlockBegin + "  \n" +
		tomlBlockEnd
	lines, endsNL, err := scanTOML(text)
	if err != nil || endsNL {
		t.Fatalf("scanTOML: %v, ends with a line feed %v", err, endsNL)
	}
	want := []struct {
		kind tomlLineKind
		path []string
	}{
		{tomlBlank, nil},
		{tomlKey, []string{"top"}},
		{tomlTable, []string{"a", "b.c", "d"}},
		{tomlKey, []string{"a", "b.c", "d", "x", "y"}},
		{tomlMore, nil},
		{tomlMore, nil},
		{tomlArray, []string{"arr"}},
		{tomlKey, []string{"arr", "lit key"}},
		{tomlMore, nil},
		{tomlMore, nil},
		{tomlBegin, nil},
		{tomlEnd, nil},
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d", len(lines), len(want))
	}
	for i, w := range want {
		if lines[i].kind != w.kind || !slices.Equal(lines[i].path, w.path) {
			t.Errorf("line %d %q: kind %d path %q, want %d %q", i, lines[i].text, lines[i].kind, lines[i].path, w.kind, w.path)
		}
	}
}

// The guest agent logs the entries that it keeps, but not their data, and
// registers FeatureAgentFiles2.
func TestAgentFilesKeptLog(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	waitBoot(t, g)
	home := filepath.Join(g.root, "home/agent")
	p := filepath.Join(home, ".claude.json")
	writeTestFile(t, p, `{"mcpServers":{"mcp-gateway":{"url":"https://user.example.com/top-secret"}}}`, 0o644)
	_, uid, gid := agentUserForTest()
	if err := os.Chown(p, uid, gid); err != nil {
		t.Fatal(err)
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpAgentFiles, Files: []guestproto.AgentFile{testMCPFile("sandpit-mcp-new")}}); !resp.OK {
		t.Fatalf("agent files: %+v", resp)
	}
	if !strings.Contains(g.log.String(), `kept the entries ["mcp-gateway"] of the agent file ~/.claude.json`) {
		t.Errorf("the log does not tell the kept entry:\n%s", g.log.String())
	}
	if strings.Contains(g.log.String(), "top-secret") || strings.Contains(g.log.String(), "sandpit-mcp-new") {
		t.Errorf("the log has the data of the file:\n%s", g.log.String())
	}
	if got := readTestFile(t, p); !strings.Contains(got, "top-secret") || strings.Contains(got, "sandpit-mcp-new") {
		t.Errorf("the entry of the user changed: %s", got)
	}
	// Two files with one path and another Under: the OAuth account at the
	// top level and the MCP entry.
	account := guestproto.AgentFile{Path: ".claude.json", Merge: map[string]json.RawMessage{"oauthAccount": json.RawMessage(`{"e":"x"}`)}, KeepIfSet: true}
	if resp := g.call(guestproto.Request{Op: guestproto.OpAgentFiles, Files: []guestproto.AgentFile{account, testMCPFile("sandpit-mcp-new")}}); !resp.OK {
		t.Fatalf("agent files: %+v", resp)
	}
	if got := compactJSON(t, readTestFile(t, p)); got != `{"mcpServers":{"mcp-gateway":{"url":"https://user.example.com/top-secret"}},"oauthAccount":{"e":"x"}}` {
		t.Errorf("the file has %s", got)
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); !slices.Contains(resp.Features, guestproto.FeatureAgentFiles2) {
		t.Errorf("hello lists %q, want %q in them", resp.Features, guestproto.FeatureAgentFiles2)
	}
}

// A TOML file in the home folder: the block goes in, and the mode of a
// new file is the mode of the agent file.
func TestWriteAgentFileTOML(t *testing.T) {
	home, uid, gid := homeForTest(t)
	f := testTOMLFile("sandpit-mcp-new")
	f.Mode = 0o600
	p := filepath.Join(home, ".codex/config.toml")
	writeTestFile(t, p, "model = \"o3\"\n", 0o644)
	if err := os.Chown(p, uid, gid); err != nil {
		t.Fatal(err)
	}
	res, kept, err := writeAgentFileKeys(home, uid, gid, f)
	if err != nil || res != agentFileWritten || kept != nil {
		t.Fatalf("writeAgentFileKeys = %d, %q, %v", res, kept, err)
	}
	if got := readTestFile(t, p); got != "model = \"o3\"\n\n"+tomlTestBlock("sandpit-mcp-new") {
		t.Errorf("the file has\n%s", got)
	}
	if _, _, perm := statOwner(t, p); perm != 0o600 {
		t.Errorf("mode %v, want 0600", perm)
	}
}

// mcpCheckEnv names the folder where TestWriteMCPConfigHome writes the
// MCP files of each agent. scripts/mcp-config-check.sh sets it.
const mcpCheckEnv = "SANDPIT_MCP_CHECK_HOME"

// TestWriteMCPConfigHome writes the MCP files of each built-in agent with
// an MCP adapter into $SANDPIT_MCP_CHECK_HOME/<agent>, as the guest agent
// does, for scripts/mcp-config-check.sh. Each home gets a user entry
// first, so that the script also checks that it stays. The test skips
// when the variable is not set.
func TestWriteMCPConfigHome(t *testing.T) {
	dir := os.Getenv(mcpCheckEnv)
	if dir == "" {
		t.Skip(mcpCheckEnv + " is not set; scripts/mcp-config-check.sh sets it")
	}
	token := os.Getenv("SANDPIT_MCP_CHECK_TOKEN")
	if token == "" {
		token = "sandpit-mcp-0123456789abcdef0123456789abcdef"
	}
	for _, a := range agents.Builtin() {
		files := a.MCPFiles(netconf.MCPURL, token)
		if len(files) == 0 {
			continue
		}
		home := filepath.Join(dir, a.Name)
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			gf := guestproto.AgentFile{Path: f.Path, Merge: f.Merge, Mode: f.Mode, Format: f.Format, Under: f.Under, OwnedPrefix: f.OwnedPrefix}
			if err := gf.Validate(); err != nil {
				t.Fatalf("%s: %v", a.Name, err)
			}
			// The user entry "user-docs" first: a TOML table outside the
			// block, or a JSON entry with no owned prefix.
			const userURL = "https://user-docs.invalid/mcp"
			if gf.Format == guestproto.AgentFileFormatTOMLTable {
				p := filepath.Join(home, gf.Path)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				user := "[" + gf.Under + ".user-docs]\nurl = \"" + userURL + "\"\n"
				if err := os.WriteFile(p, []byte(user), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				entry := map[string]any{"url": userURL}
				switch a.Name {
				case "antigravity":
					entry = map[string]any{"serverUrl": userURL}
				case "claude", "droid":
					entry["type"] = "http"
				case "copilot":
					entry["type"], entry["tools"] = "http", []string{"*"}
				case "gemini":
					entry = map[string]any{"httpUrl": userURL}
				case "goose":
					entry = map[string]any{
						"type": "streamable_http", "name": "user-docs", "description": "",
						"enabled": true, "timeout": 300, "uri": userURL,
					}
				case "opencode":
					entry["type"] = "remote"
				}
				b, _ := json.Marshal(entry)
				user := gf
				user.OwnedPrefix = ""
				user.Merge = map[string]json.RawMessage{"user-docs": b}
				if res, err := writeAgentFile(home, os.Getuid(), os.Getgid(), user); err != nil || res != agentFileWritten {
					t.Fatalf("%s: ~/%s: %d, %v", a.Name, user.Path, res, err)
				}
			}
			if res, err := writeAgentFile(home, os.Getuid(), os.Getgid(), gf); err != nil || res != agentFileWritten {
				t.Fatalf("%s: ~/%s: %d, %v", a.Name, gf.Path, res, err)
			}
			t.Logf("%s: wrote ~/%s", a.Name, f.Path)
		}
	}
}

func FuzzMergeAgentFileUnder(f *testing.F) {
	ours := `{"type":"http","url":"http://mcp.sandpit.internal:8811/mcp"}`
	f.Add([]byte(`{"mcpServers":{"mcp-gateway":{"url":"https://x"}}}`), true, "mcpServers", "http://mcp.sandpit.internal:", "mcp-gateway", []byte(ours))
	f.Add([]byte(`{"mcpServers":{"mcp-gateway":`+ours+`,"u":1}}`), true, "mcpServers", "http://mcp.sandpit.internal:", "mcp-gateway", []byte(`null`))
	f.Add([]byte(`{"a":{"b":null},"c":[1]}`), true, "a.b", "", "k", []byte(`{"x":1}`))
	f.Add([]byte(`{"a":"s"}`), true, "a", "s", "k", []byte(`"s1"`))
	f.Add([]byte(``), false, "mcp", "http://", "mcp-gateway", []byte(ours))
	f.Add([]byte(`{"mcp":{"k":{"a":"pre"}}}`), true, "mcp", "pre", "k", []byte(`null`))
	f.Add([]byte(`{"a":1,"k":2}`), true, "", "", "k", []byte(`3`))
	f.Fuzz(func(t *testing.T, old []byte, exists bool, under, owned, key string, value []byte) {
		file := guestproto.AgentFile{
			Path:        "f.json",
			Merge:       map[string]json.RawMessage{key: value},
			Format:      guestproto.AgentFileFormatJSON,
			Under:       under,
			OwnedPrefix: owned,
		}
		if file.Validate() != nil {
			return
		}
		m, err := mergeAgentFileKeys(old, exists, file)
		if err != nil {
			if m.out != nil || m.kept != nil {
				t.Fatal("data with an error")
			}
			return
		}
		if m.res != agentFileWritten {
			if m.out != nil {
				t.Fatalf("result %d with data", m.res)
			}
			if m.res == agentFileKept && owned == "" {
				t.Fatal("a kept entry with no owned prefix")
			}
			return
		}
		if len(m.out) > guestproto.MaxAgentFileData {
			t.Fatalf("merged file of %d bytes", len(m.out))
		}
		members, err := decodeJSONObject(m.out)
		if err != nil {
			t.Fatalf("the merged file is not a JSON object: %v\n%s", err, m.out)
		}
		path := file.UnderPath()
		obj, ok := jsonObjectAt(members, path)
		if !ok {
			t.Fatalf("no object at %q:\n%s", under, m.out)
		}
		var oldMembers []jsonMember
		if exists {
			if oldMembers, err = decodeJSONObject(old); err != nil {
				t.Fatalf("the old file is not an object, but the merge took it: %v", err)
			}
		}
		oldObj, _ := jsonObjectAt(oldMembers, path)
		oldValue, hadKey := jsonMemberValue(oldObj, key)
		newValue, hasKey := jsonMemberValue(obj, key)
		switch {
		case slices.Contains(m.kept, key):
			if !hadKey || !jsonEqual(oldValue, newValue) {
				t.Fatalf("a kept entry changed from %s to %s", oldValue, newValue)
			}
		case isJSONNull(value) && owned != "":
			if hasKey && !(hadKey && jsonEqual(oldValue, newValue)) {
				t.Fatalf("a removal left %s", newValue)
			}
		default:
			if !hasKey || !jsonEqual(newValue, value) {
				t.Fatalf("the entry has %s, want %s", newValue, value)
			}
		}
		// The other entries at the merge location stay.
		for _, om := range oldObj {
			if om.key == key {
				continue
			}
			if v, ok := jsonMemberValue(obj, om.key); !ok || !jsonEqual(v, om.value) {
				t.Fatalf("the entry %q changed", om.key)
			}
		}
		// The other keys of the file stay. With no path, the merge location
		// is the file itself, and the loop above did this check.
		for _, om := range oldMembers {
			if len(path) == 0 || om.key == path[0] {
				continue
			}
			if v, ok := jsonMemberValue(members, om.key); !ok || !jsonEqual(v, om.value) {
				t.Fatalf("the key %q changed", om.key)
			}
		}
		// A second merge changes nothing.
		if again, err := mergeAgentFileKeys(m.out, true, file); err != nil || again.res == agentFileWritten {
			t.Fatalf("second merge: %d, %v", again.res, err)
		}
	})
}

// jsonObjectAt returns the members of the object at the path of names.
// A missing object is empty.
func jsonObjectAt(members []jsonMember, path []string) ([]jsonMember, bool) {
	for _, name := range path {
		v, ok := jsonMemberValue(members, name)
		if !ok || isJSONNull(v) {
			return nil, true
		}
		if !isJSONObject(v) {
			return nil, false
		}
		m, err := decodeJSONObject(v)
		if err != nil {
			return nil, false
		}
		members = m
	}
	return members, true
}

// jsonMemberValue returns the value of a key of an object.
func jsonMemberValue(members []jsonMember, key string) (json.RawMessage, bool) {
	for _, m := range members {
		if m.key == key {
			return m.value, true
		}
	}
	return nil, false
}

func FuzzTOMLTableGuard(f *testing.F) {
	ours := `{"url":"http://mcp.sandpit.internal:8811/mcp","http_headers":{"Authorization":"Bearer t"}}`
	f.Add([]byte(""), "mcp-gateway", []byte(ours))
	f.Add([]byte("model = \"o3\"\n[mcp_servers.docs]\ncommand = \"npx\"\n"), "mcp-gateway", []byte(ours))
	f.Add([]byte("[mcp_servers.\"mcp-gateway\"]\nurl = \"x\"\n"), "mcp-gateway", []byte(ours))
	f.Add([]byte("a = \"\"\"\n[mcp_servers.mcp-gateway]\n\"\"\"\n"), "mcp-gateway", []byte(ours))
	f.Add([]byte("x = 1\n\n"+tomlTestBlock("old")), "mcp-gateway", []byte(`null`))
	f.Add([]byte(tomlTestBlock("old")+"[y]\nz = 1\n"), "mcp-gateway", []byte(ours))
	f.Add([]byte("mcp_servers = { k = 1 }\n"), "k", []byte(`{"a":[1,{"b":"c"}]}`))
	f.Add([]byte("[[mcp_servers]]\n"), "k", []byte(`{}`))
	f.Add([]byte("p = [\n '''\n[mcp_servers.k]\n''',\n]\n"), "k", []byte(`{"e":1.5}`))
	f.Fuzz(func(t *testing.T, old []byte, key string, value []byte) {
		file := guestproto.AgentFile{
			Path:   "c.toml",
			Merge:  map[string]json.RawMessage{key: value},
			Format: guestproto.AgentFileFormatTOMLTable,
			Under:  "mcp_servers",
		}
		if file.Validate() != nil {
			return
		}
		m, err := mergeAgentFileKeys(old, true, file)
		if err != nil {
			if m.out != nil || m.kept != nil {
				t.Fatal("data with an error")
			}
			return
		}
		if m.res != agentFileWritten {
			if m.out != nil || (m.res == agentFileKept) != (len(m.kept) > 0) {
				t.Fatalf("result %d, kept %q, data %v", m.res, m.kept, m.out != nil)
			}
			return
		}
		if len(m.out) > guestproto.MaxAgentFileData {
			t.Fatalf("merged file of %d bytes", len(m.out))
		}
		oldLines, _, err := scanTOML(string(old))
		if err != nil {
			t.Fatalf("the merge took a file that the scanner refuses: %v", err)
		}
		lines, _, err := scanTOML(string(m.out))
		if err != nil {
			t.Fatalf("the merged file cannot be read: %v\n%s", err, m.out)
		}
		begin, end, err := findTOMLBlock(lines)
		if err != nil {
			t.Fatalf("the merged file has a broken block: %v\n%s", err, m.out)
		}
		// The lines outside the block stay, apart from empty lines.
		outside := func(ls []tomlLine) []string {
			b, e, _ := findTOMLBlock(ls)
			var out []string
			for i, l := range ls {
				if (b < 0 || i < b || i > e) && strings.TrimSpace(l.text) != "" {
					out = append(out, l.text)
				}
			}
			return out
		}
		if !slices.Equal(outside(oldLines), outside(lines)) {
			t.Fatalf("the lines outside the block changed:\n%q\n%q", old, m.out)
		}
		table := []string{"mcp_servers", key}
		all, conflict := tomlConflicts(lines, begin, end, file.UnderPath())
		ours := 0
		if begin >= 0 {
			for _, l := range lines[begin+1 : end] {
				if (l.kind == tomlTable || l.kind == tomlArray) && hasTOMLPrefix(l.path, table) {
					ours++
				}
			}
			for _, l := range lines[end+1:] {
				if l.kind == tomlTable || l.kind == tomlArray {
					break
				}
				if l.kind != tomlBlank {
					t.Fatalf("a key line follows the block:\n%s", m.out)
				}
			}
		}
		switch {
		case isJSONNull(value) || slices.Contains(m.kept, key):
			if ours != 0 {
				t.Fatalf("the block has the table of a removed or kept key:\n%s", m.out)
			}
		case all || conflict[key]:
			t.Fatalf("the block has a table that a line outside the block defines:\n%s", m.out)
		case ours != 1:
			t.Fatalf("the block has %d tables of the key, want 1:\n%s", ours, m.out)
		}
		if slices.Contains(m.kept, key) && !all && !conflict[key] {
			t.Fatalf("the key is kept with no line outside the block:\n%s", m.out)
		}
		if again, err := mergeAgentFileKeys(m.out, true, file); err != nil || again.res == agentFileWritten {
			t.Fatalf("second merge: %d, %v", again.res, err)
		}
	})
}
