//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// testDefaultsFile is a file with the default values of Claude Code.
func testDefaultsFile() guestproto.AgentFile {
	return guestproto.AgentFile{
		Path: ".claude.json",
		Merge: map[string]json.RawMessage{
			"hasCompletedOnboarding": json.RawMessage(`true`),
			"customApiKeyResponses":  json.RawMessage(`{"approved":["key-new"]}`),
			"projects":               json.RawMessage(`{"/w":{"hasTrustDialogAccepted":true}}`),
		},
		Rule: guestproto.AgentFileRuleDefaults,
	}
}

func TestMergeAgentFileDefaults(t *testing.T) {
	auth := guestproto.AgentFile{
		Path:  "s.json",
		Merge: map[string]json.RawMessage{"security": json.RawMessage(`{"auth":{"selectedType":"key"}}`)},
		Rule:  guestproto.AgentFileRuleDefaults,
		Owned: []string{"login", "key"},
	}
	for _, tc := range []struct {
		name   string
		file   guestproto.AgentFile
		old    string
		absent bool
		res    agentFileResult
		want   string // compact JSON
		err    error
	}{
		{name: "absent", file: testDefaultsFile(), absent: true, res: agentFileWritten,
			want: `{"customApiKeyResponses":{"approved":["key-new"]},"hasCompletedOnboarding":true,"projects":{"/w":{"hasTrustDialogAccepted":true}}}`},
		{name: "all set", file: testDefaultsFile(), res: agentFileUnchanged,
			old: `{"projects":{"/w":{"hasTrustDialogAccepted":true,"x":1}},"customApiKeyResponses":{"approved":["a","key-new"],"rejected":[]},"hasCompletedOnboarding":true}`},
		{name: "values of the user stay", file: testDefaultsFile(), res: agentFileUnchanged,
			old: `{"projects":{"/w":{"hasTrustDialogAccepted":false}},"customApiKeyResponses":"x","hasCompletedOnboarding":false}`},
		{name: "deep merge", file: testDefaultsFile(), res: agentFileWritten,
			old:  `{"n":1.50,"projects":{"/other":{"a":[1]},"/w":{"b":2}},"customApiKeyResponses":{"approved":["key-old"],"rejected":["no"]},"hasCompletedOnboarding":true}`,
			want: `{"n":1.50,"projects":{"/other":{"a":[1]},"/w":{"b":2,"hasTrustDialogAccepted":true}},"customApiKeyResponses":{"approved":["key-old","key-new"],"rejected":["no"]},"hasCompletedOnboarding":true}`},
		{name: "a rejected key stays rejected", file: testDefaultsFile(), res: agentFileUnchanged,
			old: `{"projects":{"/w":{"hasTrustDialogAccepted":true}},"customApiKeyResponses":{"rejected":["key-new"]},"hasCompletedOnboarding":true}`},
		{name: "null is not set", file: testDefaultsFile(), res: agentFileWritten,
			old:  `{"projects":null,"customApiKeyResponses":{"approved":null,"rejected":null},"hasCompletedOnboarding":null}`,
			want: `{"projects":{"/w":{"hasTrustDialogAccepted":true}},"customApiKeyResponses":{"approved":["key-new"],"rejected":null},"hasCompletedOnboarding":true}`},
		{name: "owned text", file: auth, res: agentFileWritten,
			old:  `{"security":{"auth":{"selectedType":"login","x":1}}}`,
			want: `{"security":{"auth":{"selectedType":"key","x":1}}}`},
		{name: "text of the user", file: auth, res: agentFileUnchanged,
			old: `{"security":{"auth":{"selectedType":"vertex-ai"}}}`},
		{name: "owned text is set already", file: auth, res: agentFileUnchanged,
			old: `{"security":{"auth":{"selectedType":"key"}}}`},
		{name: "not an object", file: auth, old: `[1]`, err: errAgentFileNotJSON},
		{name: "a key two times in an object", file: auth, old: `{"security":{"a":1,"a":2}}`, err: errAgentFileNotJSON},
		{name: "a file of 1 MiB", file: auth, res: agentFileUnchanged,
			old: `{"security":{"auth":{"selectedType":"x"}},"big":"` + strings.Repeat("b", 1<<20) + `"}`},
	} {
		if err := tc.file.Validate(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		m, err := mergeAgentFileKeys([]byte(tc.old), !tc.absent, tc.file)
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: error %v, want %v", tc.name, err, tc.err)
			continue
		}
		if err != nil {
			continue
		}
		if m.res != tc.res {
			t.Errorf("%s: result %d, want %d", tc.name, m.res, tc.res)
			continue
		}
		if tc.want != "" && compactJSON(t, string(m.out)) != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.name, compactJSON(t, string(m.out)), tc.want)
		}
	}
}

// With Owned and a marker, the credential file of Codex changes between a
// login and an API key, and a file of the user stays.
func TestMergeAgentFileOwned(t *testing.T) {
	const placeholder = "sk-sandpit-placeholder"
	key := guestproto.AgentFile{
		Path: ".codex/auth.json",
		Merge: map[string]json.RawMessage{
			"OPENAI_API_KEY": json.RawMessage(`"` + placeholder + `"`),
			"auth_mode":      json.RawMessage(`"apikey"`),
			"last_refresh":   json.RawMessage(`null`),
			"tokens":         json.RawMessage(`null`),
		},
		Marker: "sandpit",
		Owned:  []string{placeholder},
	}
	login := key
	login.Merge = map[string]json.RawMessage{
		"OPENAI_API_KEY": json.RawMessage(`null`),
		"auth_mode":      json.RawMessage(`"chatgpt"`),
		"last_refresh":   json.RawMessage(`"1970"`),
		"tokens":         json.RawMessage(`{"access_token":"a","sandpit":true}`),
	}
	const (
		keyText   = `{"OPENAI_API_KEY":"` + placeholder + `","auth_mode":"apikey","last_refresh":null,"tokens":null}`
		loginText = `{"OPENAI_API_KEY":null,"auth_mode":"chatgpt","last_refresh":"1970","tokens":{"access_token":"a","sandpit":true}}`
	)
	for _, tc := range []struct {
		name string
		file guestproto.AgentFile
		old  string
		res  agentFileResult
		want string
	}{
		{"new", key, "", agentFileWritten, keyText},
		{"the same key", key, keyText, agentFileUnchanged, ""},
		{"login to key", key, loginText, agentFileWritten, keyText},
		{"key to login", login, keyText, agentFileWritten, loginText},
		{"key of the user", key, `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-real"}`, agentFileKept, ""},
		{"login of the user", key, `{"OPENAI_API_KEY":null,"auth_mode":"chatgpt","tokens":{"access_token":"real"}}`, agentFileKept, ""},
		{"key of the user and a login", login, `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-real"}`, agentFileKept, ""},
	} {
		if err := tc.file.Validate(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		m, err := mergeAgentFileKeys([]byte(tc.old), tc.old != "", tc.file)
		if err != nil || m.res != tc.res {
			t.Errorf("%s: result %d, %v; want %d", tc.name, m.res, err, tc.res)
			continue
		}
		if tc.want != "" && compactJSON(t, string(m.out)) != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.name, m.out, tc.want)
		}
	}
}

func TestMergeAgentFileTOMLDefaults(t *testing.T) {
	const work = `/home/me/my "app"`
	file := guestproto.AgentFile{
		Path:   ".codex/config.toml",
		Merge:  map[string]json.RawMessage{work: json.RawMessage(`{"trust_level":"trusted"}`)},
		Format: guestproto.AgentFileFormatTOMLTable,
		Under:  "projects",
		Rule:   guestproto.AgentFileRuleDefaults,
	}
	const header = `[projects."/home/me/my \"app\""]`
	const table = header + "\ntrust_level = \"trusted\"\n"
	block := func(s string) string { return tomlBlockBegin + "\n" + s + tomlBlockEnd + "\n" }
	for _, tc := range []struct {
		name string
		old  string
		want string // "" for no change
	}{
		{"new", "", block(table)},
		{"after the keys of the user", "model = \"x\"\n", "model = \"x\"\n\n" + block(table)},
		{"the table is in the block", block(table), ""},
		{"the table of the user in the block", block(header + "\ntrust_level = \"untrusted\"\n"), ""},
		{"the table of the user", "[projects.'" + work + "']\ntrust_level = \"untrusted\"\n", ""},
		{"a key of the user", "[projects]\n'" + work + "' = { trust_level = \"untrusted\" }\n", ""},
		{"a key of the user in the block", block("[projects]\n'" + work + "' = { trust_level = \"untrusted\" }\n"), ""},
		{"a value for all projects", "projects = {}\n", ""},
		{"another project", block("[projects.\"/other\"]\ntrust_level = \"trusted\"\n"),
			block("[projects.\"/other\"]\ntrust_level = \"trusted\"\n" + table)},
		{"the MCP table stays", block("[mcp_servers.mcp-gateway]\nurl = \"u\"\n"),
			block("[mcp_servers.mcp-gateway]\nurl = \"u\"\n" + table)},
	} {
		m, err := mergeAgentFileKeys([]byte(tc.old), tc.old != "", file)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if tc.want == "" {
			if m.res != agentFileUnchanged {
				t.Errorf("%s: result %d\n%s", tc.name, m.res, m.out)
			}
			continue
		}
		if m.res != agentFileWritten || string(m.out) != tc.want {
			t.Errorf("%s: result %d\n%s\nwant\n%s", tc.name, m.res, m.out, tc.want)
		}
	}
}

// The rule "create" writes only a file that does not exist, and it never
// reads or changes another file.
func TestWriteAgentFileCreate(t *testing.T) {
	home, uid, gid := homeForTest(t)
	file := guestproto.AgentFile{
		Path:  ".kiro/roots/ab/permissions.yaml",
		Merge: map[string]json.RawMessage{"trusted": json.RawMessage(`true`), "rules": json.RawMessage(`[]`)},
		Rule:  guestproto.AgentFileRuleCreate,
	}
	name := filepath.Join(home, file.Path)
	res, err := writeAgentFile(home, uid, gid, file)
	if err != nil || res != agentFileWritten {
		t.Fatalf("new file: %d, %v", res, err)
	}
	b, err := os.ReadFile(name)
	if err != nil || compactJSON(t, string(b)) != `{"rules":[],"trusted":true}` {
		t.Fatalf("new file: %q, %v", b, err)
	}
	if u, g, mode := statOwner(t, name); u != uid || g != gid || mode != 0o600 {
		t.Errorf("owner %d:%d, mode %o", u, g, mode)
	}
	entries, err := os.ReadDir(filepath.Dir(name))
	if err != nil || len(entries) != 1 {
		t.Errorf("the folder has %v, %v", entries, err)
	}
	for _, old := range []string{"rules: []\n", ""} {
		if err := os.WriteFile(name, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		if res, err := writeAgentFile(home, uid, gid, file); err != nil || res != agentFileUnchanged {
			t.Errorf("a file with %q: %d, %v", old, res, err)
		}
		if b, _ := os.ReadFile(name); string(b) != old {
			t.Errorf("the file changed to %q", b)
		}
	}
	// A link that points to nothing is a file of the user too.
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nothing", name); err != nil {
		t.Fatal(err)
	}
	if res, err := writeAgentFile(home, uid, gid, file); err != nil || res != agentFileUnchanged {
		t.Errorf("a link: %d, %v", res, err)
	}
}

// A merge of default values never changes or removes a value of the file,
// and a second merge changes nothing.
func FuzzMergeAgentFileDefaults(f *testing.F) {
	add := []byte(`{"a":{"b":[1,"x"],"c":true},"d":"new"}`)
	f.Add([]byte(`{"a":{"b":[2],"e":["x"]},"d":"own"}`), add, "own")
	f.Add([]byte(`{"a":[],"d":null}`), add, "")
	f.Add([]byte(`{"a":{"b":null,"c":{}}}`), add, "new")
	f.Add([]byte(`{"a":{"b":1,"b":2}}`), add, "")
	f.Add([]byte(``), []byte(`{"k":[[1],[1]]}`), "")
	f.Add([]byte(``), []byte(`{"0":{"":[],"":true}}`), "")
	f.Add([]byte("{\"\\u0000\":[1e999,-0]}"), []byte(`{"\u0000":[1e999,0]}`), "x")
	f.Fuzz(func(t *testing.T, old, add []byte, owned string) {
		merge := map[string]json.RawMessage{}
		if json.Unmarshal(add, &merge) != nil {
			return
		}
		file := guestproto.AgentFile{Path: "f.json", Merge: merge, Rule: guestproto.AgentFileRuleDefaults}
		if owned != "" {
			file.Owned = []string{owned}
		}
		if file.Validate() != nil {
			return
		}
		m, err := mergeAgentFileKeys(old, true, file)
		if err != nil {
			if m.out != nil {
				t.Fatal("data with an error")
			}
			return
		}
		if m.res != agentFileWritten {
			return
		}
		again, err := mergeAgentFileKeys(m.out, true, file)
		// An owned text that the merge writes can be replaced again.
		stable := owned == "" || !strings.Contains(string(add), owned)
		if err != nil || (again.res != agentFileUnchanged && stable) {
			t.Fatalf("the second merge: %d, %v\nold %s\nadd %s\nfirst %s\nsecond %s", again.res, err, old, add, m.out, again.out)
		}
		var before, after any
		if len(strings.TrimSpace(string(old))) == 0 || json.Unmarshal(old, &before) != nil || json.Unmarshal(m.out, &after) != nil {
			return
		}
		checkDefaultsKept(t, before, after, owned)
	})
}

// checkDefaultsKept checks that after has each value of before.
func checkDefaultsKept(t *testing.T, before, after any, owned string) {
	t.Helper()
	switch b := before.(type) {
	case nil:
	case map[string]any:
		a, ok := after.(map[string]any)
		if !ok {
			t.Fatalf("an object became %v", after)
		}
		for _, k := range slices.Sorted(maps.Keys(b)) {
			v, ok := a[k]
			if !ok {
				t.Fatalf("the key %q is gone", k)
			}
			checkDefaultsKept(t, b[k], v, owned)
		}
	case []any:
		a, ok := after.([]any)
		if !ok || len(a) < len(b) {
			t.Fatalf("the array %v became %v", b, after)
		}
	case string:
		if b != owned && after != before {
			t.Fatalf("the text %q became %v", b, after)
		}
	default:
		if after != before {
			t.Fatalf("the value %v became %v", before, after)
		}
	}
}

// A merge of a default table keeps each line of the file, and the file
// defines the table one time.
func FuzzTOMLDefaults(f *testing.F) {
	f.Add([]byte(""), "/w")
	f.Add([]byte("model = \"x\"\n[projects.\"/w\"]\ntrust_level = \"untrusted\"\n"), "/w")
	f.Add([]byte(tomlTestBlock("t")), "/home/me/a.b \"c\"")
	f.Add([]byte(tomlBlockBegin+"\n[projects]\n\"/w\" = { a = 1 }\n"+tomlBlockEnd+"\n"), "/w")
	f.Add([]byte("projects.'/w'.trust_level = 'x'\n"), "/w")
	f.Add([]byte("a = '''\n[projects.\"/w\"]\n'''\n"), "/w")
	f.Fuzz(func(t *testing.T, old []byte, key string) {
		file := guestproto.AgentFile{
			Path:   "c.toml",
			Merge:  map[string]json.RawMessage{key: json.RawMessage(`{"trust_level":"trusted"}`)},
			Format: guestproto.AgentFileFormatTOMLTable,
			Under:  "projects",
			Rule:   guestproto.AgentFileRuleDefaults,
		}
		if file.Validate() != nil {
			return
		}
		m, err := mergeAgentFileKeys(old, true, file)
		if err != nil {
			return
		}
		before, _, err := scanTOML(string(old))
		if err != nil {
			t.Fatalf("the merge took a file that the scanner refuses: %v", err)
		}
		all, conflict := tomlConflicts(before, -1, -1, file.UnderPath())
		if has := all || conflict[key]; has != (m.res == agentFileUnchanged) {
			t.Fatalf("result %d, the file has the table: %v\n%s", m.res, has, old)
		}
		if m.res != agentFileWritten {
			return
		}
		after, _, err := scanTOML(string(m.out))
		if err != nil {
			t.Fatalf("the merged file cannot be read: %v\n%s", err, m.out)
		}
		tables, i := 0, 0
		for _, l := range after {
			if l.kind == tomlTable && slices.Equal(l.path, []string{"projects", key}) {
				tables++
			}
			for i < len(before) && strings.TrimSpace(before[i].text) == "" {
				i++
			}
			if i < len(before) && l.text == before[i].text {
				i++
			}
		}
		for i < len(before) && strings.TrimSpace(before[i].text) == "" {
			i++
		}
		if tables != 1 || i != len(before) {
			t.Fatalf("%d tables, %d of %d lines stay\n%q\n%q", tables, i, len(before), old, m.out)
		}
		if again, err := mergeAgentFileKeys(m.out, true, file); err != nil || again.res != agentFileUnchanged {
			t.Fatalf("the second merge: %d, %v", again.res, err)
		}
	})
}
