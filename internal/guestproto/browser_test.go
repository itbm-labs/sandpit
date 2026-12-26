package guestproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
)

// browserFrameOf returns payload as a frame.
func browserFrameOf(payload []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(payload)))
	return append(b, payload...)
}

const testLoginURL = "https://claude.com/cai/oauth/authorize?code=true&client_id=x&state=abc"

// A BrowserOpen and a BrowserResult frame come back with no change, and
// their JSON has the names of the protocol.
func TestBrowserFramesRoundTrip(t *testing.T) {
	open := BrowserOpen{URL: testLoginURL + "&q=<>&", PID: 42, Command: "node /usr/bin/claude", User: "agent"}
	var buf bytes.Buffer
	if err := WriteBrowserOpen(&buf, open); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(buf.Bytes()[4:], &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"url", "pid", "command", "user"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("the BrowserOpen JSON has no key %q: %s", k, buf.Bytes()[4:])
		}
	}
	got, err := ReadBrowserOpen(&buf)
	if err != nil || got != open {
		t.Fatalf("ReadBrowserOpen = %+v, %v; want %+v", got, err, open)
	}

	for _, res := range []BrowserResult{
		{Opened: true},
		{Message: "Open this URL in a browser on the host."},
		{Message: strings.Repeat("é", MaxBrowserMessage/2)},
	} {
		buf.Reset()
		if err := WriteBrowserResult(&buf, res); err != nil {
			t.Fatal(err)
		}
		got, err := ReadBrowserResult(&buf)
		if err != nil || got != res {
			t.Fatalf("ReadBrowserResult = %+v, %v; want %+v", got, err, res)
		}
	}
	buf.Reset()
	_ = WriteBrowserResult(&buf, BrowserResult{Opened: true})
	if s := string(buf.Bytes()[4:]); s != `{"opened":true}` {
		t.Errorf("the BrowserResult JSON is %s", s)
	}
}

// CheckBrowserURL refuses an empty URL, a URL that is too long, a URL that
// is not valid UTF-8 and a URL with a control character. The errors do not
// quote the URL.
func TestCheckBrowserURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		ok   bool
	}{
		{"login URL", testLoginURL, true},
		{"longest URL", "https://a/" + strings.Repeat("x", MaxBrowserURL-10), true},
		{"space and non-ASCII", "https://example.com/a b/é", true},
		{"empty", "", false},
		{"too long", "https://a/" + strings.Repeat("x", MaxBrowserURL-9), false},
		{"new line", "https://example.com/\nsecret", false},
		{"carriage return", "https://example.com/\rsecret", false},
		{"escape", "https://example.com/\x1b[2Jsecret", false},
		{"DEL", "https://example.com/\x7fsecret", false},
		{"C1 control", "https://example.com/\u009bsecret", false},
		{"NUL", "https://example.com/\x00secret", false},
		{"bidi override", "https://example.com/\u202esecret", false},
		{"bidi isolate", "https://example.com/\u2066secret", false},
		{"line separator", "https://example.com/\u2028secret", false},
		{"bad UTF-8", "https://example.com/\xffsecret", false},
	} {
		err := CheckBrowserURL(tc.url)
		if (err == nil) != tc.ok {
			t.Errorf("%s: CheckBrowserURL = %v, want ok %v", tc.name, err, tc.ok)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error quotes the URL: %v", tc.name, err)
		}
	}
}

// WriteBrowserOpen and ReadBrowserOpen refuse the same bad frames, and
// WriteBrowserOpen then writes nothing.
func TestBrowserOpenRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		open BrowserOpen
	}{
		{"no URL", BrowserOpen{PID: 1}},
		{"URL with a new line", BrowserOpen{URL: "https://a/\nb"}},
		{"negative PID", BrowserOpen{URL: testLoginURL, PID: -1}},
		{"long command", BrowserOpen{URL: testLoginURL, Command: strings.Repeat("c", MaxBrowserCommand+1)}},
		{"command with a control character", BrowserOpen{URL: testLoginURL, Command: "a\x1bb"}},
		{"long user", BrowserOpen{URL: testLoginURL, User: strings.Repeat("u", MaxBrowserUser+1)}},
		{"user with bad UTF-8", BrowserOpen{URL: testLoginURL, User: "\xff"}},
	} {
		var buf bytes.Buffer
		if err := WriteBrowserOpen(&buf, tc.open); err == nil || buf.Len() != 0 {
			t.Errorf("%s: WriteBrowserOpen = %v and %d bytes, want an error and no bytes", tc.name, err, buf.Len())
		}
		b, _ := json.Marshal(tc.open)
		if strings.Contains(string(b), "\\ufffd") || strings.ContainsRune(string(b), '\ufffd') {
			// JSON changes bad UTF-8 to U+FFFD on both sides, so the frame
			// is valid.
			continue
		}
		if _, err := ReadBrowserOpen(bytes.NewReader(browserFrameOf(b))); err == nil {
			t.Errorf("%s: ReadBrowserOpen took the frame", tc.name)
		}
	}
}

// ReadBrowserOpen and ReadBrowserResult refuse a frame that is not a JSON
// object, and a frame that is too large. For a large frame, they read only
// the length.
func TestBrowserFramesBad(t *testing.T) {
	for _, payload := range []string{``, `null`, `[]`, `"x"`, `{`, `{}`, `{"url":5}`, `{"pid":"1","url":"https://a/"}`} {
		if _, err := ReadBrowserOpen(bytes.NewReader(browserFrameOf([]byte(payload)))); err == nil {
			t.Errorf("ReadBrowserOpen took %q", payload)
		}
	}
	for _, payload := range []string{``, `null`, `[]`, `"x"`, `{`, `{"opened":"yes"}`, `{"message":5}`} {
		if _, err := ReadBrowserResult(bytes.NewReader(browserFrameOf([]byte(payload)))); err == nil {
			t.Errorf("ReadBrowserResult took %q", payload)
		}
	}

	big := binary.BigEndian.AppendUint32(nil, maxBrowserOpenFrame+1)
	r := &countReader{r: io.MultiReader(bytes.NewReader(big), strings.NewReader(strings.Repeat("x", 1<<20)))}
	if _, err := ReadBrowserOpen(r); err == nil {
		t.Error("ReadBrowserOpen took a frame of more than 64 KiB")
	}
	if r.n != 4 {
		t.Errorf("ReadBrowserOpen read %d bytes of a large frame, want 4", r.n)
	}
	big = binary.BigEndian.AppendUint32(nil, maxBrowserResultFrame+1)
	if _, err := ReadBrowserResult(bytes.NewReader(big)); err == nil {
		t.Error("ReadBrowserResult took a frame of more than 8 KiB")
	}
	long, _ := json.Marshal(BrowserResult{Message: strings.Repeat("m", MaxBrowserMessage+1)})
	if _, err := ReadBrowserResult(bytes.NewReader(browserFrameOf(long))); err == nil {
		t.Error("ReadBrowserResult took a long message")
	}
	if err := WriteBrowserResult(io.Discard, BrowserResult{Message: "a\nb"}); err == nil {
		t.Error("WriteBrowserResult took a message with a new line")
	}

	// The end of the stream before the frame is io.EOF; in the frame it is
	// io.ErrUnexpectedEOF.
	if _, err := ReadBrowserOpen(bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Errorf("ReadBrowserOpen of an empty stream = %v, want io.EOF", err)
	}
	cut := browserFrameOf([]byte(`{"url":"https://a/"}`))
	if _, err := ReadBrowserResult(bytes.NewReader(cut[:8])); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("ReadBrowserResult of a cut frame = %v, want io.ErrUnexpectedEOF", err)
	}
}

// countReader counts the bytes that it reads.
type countReader struct {
	r io.Reader
	n int
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// The longest URL fits in a frame also when JSON writes each byte as 6
// bytes.
func TestBrowserOpenLongestFrame(t *testing.T) {
	open := BrowserOpen{
		URL:     "https://a/" + strings.Repeat("<", MaxBrowserURL-10),
		PID:     1 << 30,
		Command: strings.Repeat("&", MaxBrowserCommand),
		User:    strings.Repeat(">", MaxBrowserUser),
	}
	var buf bytes.Buffer
	if err := WriteBrowserOpen(&buf, open); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadBrowserOpen(&buf); err != nil || got != open {
		t.Fatalf("ReadBrowserOpen of the longest frame: %v", err)
	}
}

func validAgentFile() AgentFile {
	return AgentFile{
		Path:   ".claude/.credentials.json",
		Merge:  map[string]json.RawMessage{"claudeAiOauth": json.RawMessage(`{"accessToken":"placeholder","sandpit":true}`)},
		Marker: "sandpit",
		Mode:   0o600,
	}
}

// ValidateAgentFiles takes good files and refuses each bad form. The
// errors never quote a merge value.
func TestValidateAgentFiles(t *testing.T) {
	if err := ValidateAgentFiles(nil); err != nil {
		t.Errorf("no files: %v", err)
	}
	good := validAgentFile()
	other := good
	other.Path = ".claude.json"
	other.KeepIfSet = true
	other.Marker = ""
	other.Mode = 0
	if err := ValidateAgentFiles([]AgentFile{good, other}); err != nil {
		t.Fatalf("good files: %v", err)
	}
	long := strings.Repeat("a", MaxAgentFilePath)
	if err := (AgentFile{Path: long, Merge: good.Merge}).Validate(); err != nil {
		t.Errorf("a path of %d bytes: %v", MaxAgentFilePath, err)
	}

	secret := json.RawMessage(`"top-secret-value"`)
	for _, tc := range []struct {
		name string
		mod  func(f *AgentFile)
	}{
		{"empty path", func(f *AgentFile) { f.Path = "" }},
		{"long path", func(f *AgentFile) { f.Path = long + "a" }},
		{"absolute path", func(f *AgentFile) { f.Path = "/etc/passwd" }},
		{"dot path", func(f *AgentFile) { f.Path = "." }},
		{"dot dot", func(f *AgentFile) { f.Path = ".." }},
		{"dot dot name", func(f *AgentFile) { f.Path = "../x" }},
		{"unclean path", func(f *AgentFile) { f.Path = "a/../b" }},
		{"dot name", func(f *AgentFile) { f.Path = "./a" }},
		{"double slash", func(f *AgentFile) { f.Path = "a//b" }},
		{"trailing slash", func(f *AgentFile) { f.Path = "a/" }},
		{"control character", func(f *AgentFile) { f.Path = "a\nb" }},
		{"bad UTF-8", func(f *AgentFile) { f.Path = "a\xff" }},
		{"no merge keys", func(f *AgentFile) { f.Merge = nil }},
		{"empty key", func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"": secret} }},
		{"key with bad UTF-8", func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"\xff": secret} }},
		{"bad JSON value", func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"k": json.RawMessage(`{"top-secret-value"`)} }},
		{"empty value", func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"k": nil} }},
		{"large merge", func(f *AgentFile) {
			f.Merge = map[string]json.RawMessage{"k": json.RawMessage(`"` + strings.Repeat("s", MaxAgentFileSize) + `"`)}
		}},
		{"long marker", func(f *AgentFile) { f.Marker = strings.Repeat("m", 129) }},
		{"marker with a control character", func(f *AgentFile) { f.Marker = "a\tb" }},
		{"setuid mode", func(f *AgentFile) { f.Mode = 0o4755 }},
		{"file type in mode", func(f *AgentFile) { f.Mode = 0o100600 }},
	} {
		f := validAgentFile()
		tc.mod(&f)
		err := ValidateAgentFiles([]AgentFile{f})
		if err == nil {
			t.Errorf("%s: ValidateAgentFiles took the file", tc.name)
			continue
		}
		if strings.Contains(err.Error(), "top-secret-value") || strings.Contains(err.Error(), "placeholder") {
			t.Errorf("%s: the error quotes a merge value: %v", tc.name, err)
		}
	}

	var many []AgentFile
	for i := range MaxAgentFiles + 1 {
		f := validAgentFile()
		f.Path = strings.Repeat("f", i+1)
		many = append(many, f)
	}
	if err := ValidateAgentFiles(many[:MaxAgentFiles]); err != nil {
		t.Errorf("%d files: %v", MaxAgentFiles, err)
	}
	if err := ValidateAgentFiles(many); err == nil {
		t.Errorf("ValidateAgentFiles took %d files", len(many))
	}
	if err := ValidateAgentFiles([]AgentFile{good, good}); err == nil || !strings.Contains(err.Error(), "same path") {
		t.Errorf("two files with the same path: %v", err)
	}
}

// The files with a rule and the owned values.
func TestAgentFileRule(t *testing.T) {
	defaults := AgentFile{
		Path:  ".claude.json",
		Merge: map[string]json.RawMessage{"projects": json.RawMessage(`{"/w":{"trusted":true}}`)},
		Rule:  AgentFileRuleDefaults,
		Owned: []string{"sk-placeholder"},
	}
	toml := AgentFile{
		Path:   ".codex/config.toml",
		Merge:  map[string]json.RawMessage{"/home/me/my \"app\" é": json.RawMessage(`{"trust_level":"trusted"}`)},
		Format: AgentFileFormatTOMLTable,
		Under:  "projects",
		Rule:   AgentFileRuleDefaults,
	}
	create := AgentFile{Path: "a.yaml", Merge: map[string]json.RawMessage{"k": json.RawMessage(`true`)}, Rule: AgentFileRuleCreate}
	account := AgentFile{Path: ".claude.json", Merge: map[string]json.RawMessage{"a": json.RawMessage(`{}`)}, Marker: "m", Owned: []string{"x"}}
	if err := ValidateAgentFiles([]AgentFile{defaults, account, toml, create}); err != nil {
		t.Fatalf("good files: %v", err)
	}
	for _, f := range []AgentFile{defaults, toml, create} {
		if !f.NeedsFiles3() {
			t.Errorf("%s: no need of the feature", f.Path)
		}
	}
	if account.NeedsFiles3() {
		t.Error("a file with no rule needs the feature")
	}
	if err := ValidateAgentFiles([]AgentFile{defaults, defaults}); err == nil {
		t.Error("two files with the same path and the same rule")
	}
	deep := func(n int) json.RawMessage {
		return json.RawMessage(strings.Repeat(`[`, n) + `"[{\"["` + strings.Repeat(`]`, n))
	}
	if f := defaults; true {
		f.Merge = map[string]json.RawMessage{"k": deep(maxAgentFileDepth)}
		if err := f.Validate(); err != nil {
			t.Errorf("a value with %d levels: %v", maxAgentFileDepth, err)
		}
	}
	for _, tc := range []struct {
		name string
		base AgentFile
		mod  func(f *AgentFile)
	}{
		{"unknown rule", defaults, func(f *AgentFile) { f.Rule = "other" }},
		{"defaults with keep", defaults, func(f *AgentFile) { f.KeepIfSet = true }},
		{"defaults with a marker", defaults, func(f *AgentFile) { f.Marker = "m" }},
		{"defaults with an owned prefix", defaults, func(f *AgentFile) { f.OwnedPrefix = "p" }},
		{"null", defaults, func(f *AgentFile) { f.Merge["k"] = json.RawMessage(` null `) }},
		{"deep value", defaults, func(f *AgentFile) { f.Merge["k"] = deep(maxAgentFileDepth + 1) }},
		{"empty owned value", defaults, func(f *AgentFile) { f.Owned = []string{""} }},
		{"long owned value", defaults, func(f *AgentFile) { f.Owned = []string{strings.Repeat("o", 513)} }},
		{"owned value with a control character", defaults, func(f *AgentFile) { f.Owned = []string{"a\nb"} }},
		{"many owned values", defaults, func(f *AgentFile) { f.Owned = slices.Repeat([]string{"o"}, MaxAgentFileOwned+1) }},
		{"owned values with no marker", account, func(f *AgentFile) { f.Marker = "" }},
		{"owned values of a TOML file", toml, func(f *AgentFile) { f.Owned = []string{"o"} }},
		{"TOML key with a control character", toml, func(f *AgentFile) { f.Merge["a\nb"] = json.RawMessage(`{}`) }},
		{"long TOML key", toml, func(f *AgentFile) { f.Merge[strings.Repeat("k", 4097)] = json.RawMessage(`{}`) }},
		{"TOML path with no rule", toml, func(f *AgentFile) { f.Rule = "" }},
		{"create with under", create, func(f *AgentFile) { f.Format, f.Under = AgentFileFormatJSON, "a" }},
		{"create a TOML file", create, func(f *AgentFile) { f.Format, f.Under = AgentFileFormatTOMLTable, "a" }},
	} {
		f := tc.base
		f.Merge = maps.Clone(f.Merge)
		tc.mod(&f)
		if err := f.Validate(); err == nil {
			t.Errorf("%s: Validate took the file", tc.name)
		}
	}
}

// A guest agent refuses a file with an object that has the same key two
// times. Thus a merge value cannot have such an object.
func TestAgentFileRepeatedKey(t *testing.T) {
	for v, repeats := range map[string]bool{
		`{"a":1,"b":{"a":1},"c":[{"a":1},{"a":1}]}`: false,
		`["a","a",{"a":"a","b":"a"}]`:               false,
		`{"a":{"a":{"a":1e999}},"b":[[],{}]}`:       false,
		`"a"`:                                       false,
		` null `:                                    false,
		`{"a":1,"a":1}`:                             true,
		`{"":[],"":true}`:                           true,
		`{"a":{"b":[]},"a":{}}`:                     true,
		`[[{"x":{"b":1,"c":[{}],"b":2}}]]`:          true,
		`{"a":1,"\u0061":2}`:                        true,
		`{"\ud800":1,"\udc00":2}`:                   true,
	} {
		for _, rule := range []string{"", AgentFileRuleDefaults, AgentFileRuleCreate} {
			f := AgentFile{Path: "a.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(v)}, Rule: rule}
			if v == ` null ` && rule == AgentFileRuleDefaults {
				continue
			}
			switch err := f.Validate(); {
			case !repeats && err != nil:
				t.Errorf("%s with the rule %q: %v", v, rule, err)
			case repeats && (err == nil || !strings.Contains(err.Error(), "the same key two times")):
				t.Errorf("%s with the rule %q: got %v", v, rule, err)
			}
		}
	}
}

// The agent files go in Config.Files and Request.Files with the JSON names
// of the protocol.
func TestAgentFileJSON(t *testing.T) {
	f := validAgentFile()
	f.KeepIfSet = true
	b, err := json.Marshal(Request{Op: OpAgentFiles, Files: []AgentFile{f}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"op":"agent.files","files":[{"path":".claude/.credentials.json","merge":{"claudeAiOauth":{"accessToken":"placeholder","sandpit":true}},"keep_if_set":true,"marker":"sandpit","mode":384}]}`
	if string(b) != want {
		t.Errorf("JSON:\n%s\nwant\n%s", b, want)
	}
}

func FuzzBrowserOpen(f *testing.F) {
	f.Add([]byte(`{"url":"` + testLoginURL + `","pid":7,"command":"claude","user":"agent"}`))
	f.Add([]byte(`{"url":"https://a/<","pid":0}`))
	f.Add([]byte(`{"url":"https://a/\n","pid":1}`))
	f.Add([]byte(`{"url":"https://a/","pid":-1}`))
	f.Add([]byte(`{"url":"https://a/","url":"","pid":1e3}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"url":"\ud800"}`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		// The payload in a frame, and the bytes as a stream.
		_, _ = ReadBrowserOpen(bytes.NewReader(payload))
		_, _ = ReadBrowserResult(bytes.NewReader(payload))
		if res, err := ReadBrowserResult(bytes.NewReader(browserFrameOf(payload))); err == nil {
			if len(res.Message) > MaxBrowserMessage {
				t.Fatalf("a message of %d bytes", len(res.Message))
			}
		}
		o, err := ReadBrowserOpen(bytes.NewReader(browserFrameOf(payload)))
		if err != nil {
			if strings.Contains(err.Error(), "https://") {
				t.Fatalf("the error quotes the URL: %v", err)
			}
			return
		}
		if len(payload) > maxBrowserOpenFrame {
			t.Fatalf("a frame of %d bytes", len(payload))
		}
		if CheckBrowserURL(o.URL) != nil || o.PID < 0 || len(o.Command) > MaxBrowserCommand || len(o.User) > MaxBrowserUser ||
			hasControl(o.Command) || hasControl(o.User) {
			t.Fatalf("ReadBrowserOpen took a bad frame: %+v", o)
		}
		// A frame that ReadBrowserOpen takes comes back with no change.
		var buf bytes.Buffer
		if err := WriteBrowserOpen(&buf, o); err != nil {
			t.Fatal(err)
		}
		again, err := ReadBrowserOpen(&buf)
		if err != nil || again != o {
			t.Fatalf("round trip: %+v, %v; want %+v", again, err, o)
		}
	})
}

// The rules of the fields of FeatureAgentFiles2.
func TestAgentFileFiles2(t *testing.T) {
	mcp := AgentFile{
		Path:        ".claude.json",
		Merge:       map[string]json.RawMessage{"mcp-gateway": json.RawMessage(`{"url":"http://mcp.sandpit.internal:8811/mcp"}`)},
		Format:      AgentFileFormatJSON,
		Under:       "mcpServers",
		OwnedPrefix: "http://mcp.sandpit.internal:",
	}
	toml := AgentFile{
		Path:   ".codex/config.toml",
		Merge:  map[string]json.RawMessage{"mcp-gateway": json.RawMessage(`{"url":"u"}`), "old": json.RawMessage(`null`)},
		Format: AgentFileFormatTOMLTable,
		Under:  "mcp_servers",
	}
	for _, tc := range []struct {
		name string
		file AgentFile
		mod  func(f *AgentFile)
		ok   bool
	}{
		{"JSON", mcp, func(*AgentFile) {}, true},
		{"TOML", toml, func(*AgentFile) {}, true},
		{"dotted under", mcp, func(f *AgentFile) { f.Under = "a.b-c.D_1" }, true},
		{"owned prefix at the top level", mcp, func(f *AgentFile) { f.Format, f.Under = "", "" }, true},
		{"empty name in under", mcp, func(f *AgentFile) { f.Under = "a..b" }, false},
		{"dot first in under", mcp, func(f *AgentFile) { f.Under = ".a" }, false},
		{"dot last in under", mcp, func(f *AgentFile) { f.Under = "a." }, false},
		{"space in under", mcp, func(f *AgentFile) { f.Under = "a b" }, false},
		{"letter that is not ASCII in under", mcp, func(f *AgentFile) { f.Under = "é" }, false},
		{"owned prefix and keep if set", mcp, func(f *AgentFile) { f.KeepIfSet = true }, false},
		{"owned prefix and marker", mcp, func(f *AgentFile) { f.Marker = "sandpit" }, false},
		{"TOML and keep if set", toml, func(f *AgentFile) { f.KeepIfSet = true }, false},
		{"TOML and marker", toml, func(f *AgentFile) { f.Marker = "sandpit" }, false},
		{"TOML key with a dot", toml, func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"a.b": json.RawMessage(`{}`)} }, false},
		{"TOML key with a quote", toml, func(f *AgentFile) { f.Merge = map[string]json.RawMessage{`a"`: json.RawMessage(`{}`)} }, false},
		{"long TOML key", toml, func(f *AgentFile) {
			f.Merge = map[string]json.RawMessage{strings.Repeat("k", maxAgentFileTOMLKey+1): json.RawMessage(`{}`)}
		}, false},
		{"longest TOML key", toml, func(f *AgentFile) {
			f.Merge = map[string]json.RawMessage{strings.Repeat("k", maxAgentFileTOMLKey): json.RawMessage(`{}`)}
		}, true},
		{"TOML value that is a string", toml, func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"k": json.RawMessage(`"top-secret"`)} }, false},
		{"TOML value that is an array", toml, func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"k": json.RawMessage(` [1]`)} }, false},
		{"TOML value with white space", toml, func(f *AgentFile) { f.Merge = map[string]json.RawMessage{"k": json.RawMessage(" {}\n")} }, true},
	} {
		f := tc.file
		f.Merge = maps.Clone(f.Merge)
		tc.mod(&f)
		err := f.Validate()
		if (err == nil) != tc.ok {
			t.Errorf("%s: Validate = %v, want ok %v", tc.name, err, tc.ok)
		}
		if err != nil && strings.Contains(err.Error(), "top-secret") {
			t.Errorf("%s: the error quotes a value: %v", tc.name, err)
		}
	}

	// Files with one path: another Under is good, the same Under or
	// another format is not.
	account := validAgentFile()
	account.Path, account.Marker, account.KeepIfSet = ".claude.json", "", true
	if err := ValidateAgentFiles([]AgentFile{account, mcp}); err != nil {
		t.Errorf("one path with two Under values: %v", err)
	}
	if err := ValidateAgentFiles([]AgentFile{mcp, mcp}); err == nil || !strings.Contains(err.Error(), "same path") {
		t.Errorf("one path with one Under: %v", err)
	}
	asTOML := toml
	asTOML.Path = mcp.Path
	if err := ValidateAgentFiles([]AgentFile{mcp, asTOML}); err == nil || !strings.Contains(err.Error(), "another format") {
		t.Errorf("one path with two formats: %v", err)
	}

	// NeedsFiles2 and UnderPath.
	if account.NeedsFiles2() || !mcp.NeedsFiles2() || !toml.NeedsFiles2() {
		t.Error("NeedsFiles2 is wrong")
	}
	if owned := (AgentFile{OwnedPrefix: "p"}); !owned.NeedsFiles2() {
		t.Error("an owned prefix needs FeatureAgentFiles2")
	}
	if p := account.UnderPath(); p != nil {
		t.Errorf("UnderPath with no Under = %q", p)
	}
	if p := (AgentFile{Under: "a.b-c"}).UnderPath(); !slices.Equal(p, []string{"a", "b-c"}) {
		t.Errorf("UnderPath = %q", p)
	}
}
