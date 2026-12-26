package guestproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The frames of an OpBrowserAccept stream:
//
//  1. The guest writes one BrowserOpen frame with WriteBrowserOpen.
//  2. The daemon reads it with ReadBrowserOpen, checks the URL, and writes
//     one BrowserResult frame with WriteBrowserResult.
//  3. The guest reads the BrowserResult with ReadBrowserResult and gives
//     it to the shim.
//
// The read functions read a frame only up to a small limit. A larger frame
// gives an error before the function reads its payload.
//
// The agent files go to the guest in Config.Files and Request.Files. The
// daemon and the guest agent check them with ValidateAgentFiles.
//
// The fields AgentFile.Format, AgentFile.Under and AgentFile.OwnedPrefix
// need a guest agent with FeatureAgentFiles2 (see AgentFile.NeedsFiles2).
// Two files can have the same path when their Under is not the same, for
// example the OAuth account and the MCP entry of ~/.claude.json. An older
// guest agent refuses this. Thus the daemon sends such files in
// Config.Files only to the guest agent of its own version, and in
// Request.Files only to a guest agent with the feature.
//
// The field AgentFile.Rule needs a guest agent with FeatureAgentFiles3 (see
// AgentFile.NeedsFiles3). Such a file can also have the path and the Under
// of another file, for example the default values and the OAuth account of
// ~/.claude.json.

// Limits of the BrowserOpen and BrowserResult frames.
const (
	// MaxBrowserCommand is the longest BrowserOpen.Command in bytes.
	MaxBrowserCommand = 256
	// MaxBrowserUser is the longest BrowserOpen.User in bytes.
	MaxBrowserUser = 64
	// MaxBrowserMessage is the longest BrowserResult.Message in bytes.
	MaxBrowserMessage = 1024
)

// maxBrowserOpenFrame is the largest BrowserOpen frame that
// ReadBrowserOpen reads. JSON can write a byte of the URL as 6 bytes, for
// example "<" as "\u003c", so the limit is larger than 6 times the longest
// URL.
const maxBrowserOpenFrame = 64 << 10

// maxBrowserResultFrame is the largest BrowserResult frame that
// ReadBrowserResult reads.
const maxBrowserResultFrame = 8 << 10

// maxAgentFileMarker is the longest AgentFile.Marker in bytes.
const maxAgentFileMarker = 128

// Limits of the agent file fields of FeatureAgentFiles2.
const (
	// maxAgentFileUnder is the longest AgentFile.Under in bytes.
	maxAgentFileUnder = 128
	// maxAgentFileOwnedPrefix is the longest AgentFile.OwnedPrefix in
	// bytes.
	maxAgentFileOwnedPrefix = 256
	// maxAgentFileTOMLKey is the longest merge key of a TOML file in
	// bytes.
	maxAgentFileTOMLKey = 128
	// maxAgentFileTOMLText is the longest merge key of a TOML file with
	// AgentFileRuleDefaults in bytes. Such a key can be a path.
	maxAgentFileTOMLText = 4096
	// maxAgentFileOwned is the longest AgentFile.Owned value in bytes.
	maxAgentFileOwned = 512
	// maxAgentFileDepth is the deepest nesting of the merge values of a
	// file with AgentFileRuleDefaults.
	maxAgentFileDepth = 16
)

// Errors of the BROWSER shim URL. They do not quote the URL.
var (
	errBrowserURLEmpty   = errors.New("the URL is empty")
	errBrowserURLLong    = fmt.Errorf("the URL is longer than %d bytes", MaxBrowserURL)
	errBrowserURLUTF8    = errors.New("the URL is not valid UTF-8")
	errBrowserURLControl = errors.New("the URL has a control character")
)

// CheckBrowserURL checks the form of a URL from the BROWSER shim. The URL
// must have 1 to MaxBrowserURL bytes of valid UTF-8 with no control
// character. A bidi control and the line and paragraph separators
// (U+2028, U+2029) count as control characters, because they change how
// a terminal or a dialog shows the text. The shim, the guest agent and the
// daemon use the same check. CheckBrowserURL does not parse the URL: the
// daemon does that before it opens a URL. The error does not quote the
// URL.
func CheckBrowserURL(u string) error {
	switch {
	case u == "":
		return errBrowserURLEmpty
	case len(u) > MaxBrowserURL:
		return errBrowserURLLong
	case !utf8.ValidString(u):
		return errBrowserURLUTF8
	case strings.ContainsFunc(u, isDisplayControl):
		return errBrowserURLControl
	}
	return nil
}

// isDisplayControl tells if r is a C0 or C1 control character, DEL, a
// bidi control, or the line or paragraph separator.
func isDisplayControl(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r)
}

// hasControl tells if s has a C0 or C1 control character or DEL.
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return true
		}
	}
	return false
}

// checkBrowserText checks a text field of a BrowserOpen or BrowserResult
// frame: at most max bytes of valid UTF-8 with no control character. The
// error does not quote the text.
func checkBrowserText(field, s string, max int) error {
	switch {
	case len(s) > max:
		return fmt.Errorf("%s is longer than %d bytes", field, max)
	case !utf8.ValidString(s):
		return fmt.Errorf("%s is not valid UTF-8", field)
	case hasControl(s):
		return fmt.Errorf("%s has a control character", field)
	}
	return nil
}

// checkBrowserOpen checks all fields of a BrowserOpen frame.
func checkBrowserOpen(o BrowserOpen) error {
	if err := CheckBrowserURL(o.URL); err != nil {
		return err
	}
	if o.PID < 0 {
		return errors.New("the PID is negative")
	}
	if err := checkBrowserText("the command", o.Command, MaxBrowserCommand); err != nil {
		return err
	}
	return checkBrowserText("the user", o.User, MaxBrowserUser)
}

// WriteBrowserOpen writes one BrowserOpen frame. The guest agent uses it.
// It refuses a frame that ReadBrowserOpen would refuse, and then writes
// nothing.
func WriteBrowserOpen(w io.Writer, o BrowserOpen) error {
	if err := checkBrowserOpen(o); err != nil {
		return fmt.Errorf("browser open frame: %w", err)
	}
	return writeJSON(w, o)
}

// ReadBrowserOpen reads one BrowserOpen frame. The daemon uses it. It
// returns io.EOF when the stream ends before the frame.
//
// The frame comes from the guest and is untrusted. ReadBrowserOpen refuses
// a frame of more than 64 KiB, a frame that is not a JSON object, a URL
// that CheckBrowserURL refuses, a negative PID, and a command or a user
// that is too long or has a control character. The errors do not quote
// the data of the guest.
func ReadBrowserOpen(r io.Reader) (BrowserOpen, error) {
	b, err := readFrameMax(r, maxBrowserOpenFrame)
	if err != nil {
		return BrowserOpen{}, err
	}
	var o BrowserOpen
	if err := decodeObject(b, &o); err != nil {
		return BrowserOpen{}, errors.New("browser open frame: the frame is not a valid JSON object")
	}
	if err := checkBrowserOpen(o); err != nil {
		return BrowserOpen{}, fmt.Errorf("browser open frame: %w", err)
	}
	return o, nil
}

// WriteBrowserResult writes one BrowserResult frame. The daemon uses it.
// It refuses a message of more than MaxBrowserMessage bytes, or with a
// control character, and then writes nothing.
func WriteBrowserResult(w io.Writer, res BrowserResult) error {
	if err := checkBrowserText("the message", res.Message, MaxBrowserMessage); err != nil {
		return fmt.Errorf("browser result frame: %w", err)
	}
	return writeJSON(w, res)
}

// ReadBrowserResult reads one BrowserResult frame. The guest agent uses
// it. It returns io.EOF when the stream ends before the frame. It refuses
// a frame of more than 8 KiB, and a message that WriteBrowserResult
// refuses.
func ReadBrowserResult(r io.Reader) (BrowserResult, error) {
	b, err := readFrameMax(r, maxBrowserResultFrame)
	if err != nil {
		return BrowserResult{}, err
	}
	var res BrowserResult
	if err := decodeObject(b, &res); err != nil {
		return BrowserResult{}, errors.New("browser result frame: the frame is not a valid JSON object")
	}
	if err := checkBrowserText("the message", res.Message, MaxBrowserMessage); err != nil {
		return BrowserResult{}, fmt.Errorf("browser result frame: %w", err)
	}
	return res, nil
}

// readFrameMax reads one frame of at most max bytes. It checks the length
// before it reads the payload, so a large frame uses no memory.
func readFrameMax(r io.Reader, max uint32) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > max {
		return nil, fmt.Errorf("frame of %d bytes is larger than %d", n, max)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf, nil
}

// decodeObject decodes a JSON object into v. It refuses a value that is
// not an object, for example null, so that a frame always sets the
// fields.
func decodeObject(b []byte, v any) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw == nil {
		return errors.New("not an object")
	}
	return json.Unmarshal(b, v)
}

// ValidateAgentFiles checks the agent files of Config.Files or
// Request.Files: at most MaxAgentFiles files, each valid (see
// AgentFile.Validate), and no two files with the same path, the same Under
// and the same Rule. Files with the same path must have the same format.
// The errors give the index and the path, but never a value of
// AgentFile.Merge.
func ValidateAgentFiles(files []AgentFile) error {
	if len(files) > MaxAgentFiles {
		return fmt.Errorf("agent files: %d files; the limit is %d", len(files), MaxAgentFiles)
	}
	seen := make(map[string]int, len(files))
	formats := make(map[string]string, len(files))
	for i, f := range files {
		if err := f.Validate(); err != nil {
			return fmt.Errorf("agent files: file %d: %w", i, err)
		}
		key := f.Path + "\x00" + f.Under + "\x00" + f.Rule
		if j, ok := seen[key]; ok {
			return fmt.Errorf("agent files: file %d has the same path as file %d", i, j)
		}
		seen[key] = i
		format := f.Format
		if format == "" {
			format = AgentFileFormatJSON
		}
		if other, ok := formats[f.Path]; ok && other != format {
			return fmt.Errorf("agent files: file %d has the path of another file with another format", i)
		}
		formats[f.Path] = format
	}
	return nil
}

// NeedsFiles2 tells if the guest agent needs FeatureAgentFiles2 to write
// the file: the file sets Format, Under or OwnedPrefix. A guest agent with
// no such feature ignores these fields and merges the keys at the top
// level of a JSON file, so the daemon must not send it such a file.
func (f AgentFile) NeedsFiles2() bool {
	return f.Format != "" || f.Under != "" || f.OwnedPrefix != ""
}

// NeedsFiles3 tells if the guest agent needs FeatureAgentFiles3 to write
// the file: the file sets Rule. A guest agent with no such feature ignores
// the field and replaces the values of the user, so the daemon must not
// send it such a file.
func (f AgentFile) NeedsFiles3() bool { return f.Rule != "" }

// UnderPath returns the names of AgentFile.Under: the keys of the nested
// JSON objects, or the parts of the TOML table name. It returns nil when
// Under is empty. Use it only on a valid file.
func (f AgentFile) UnderPath() []string {
	if f.Under == "" {
		return nil
	}
	return strings.Split(f.Under, ".")
}

// Validate checks one agent file:
//
//   - Path is relative to the home folder, has 1 to MaxAgentFilePath bytes
//     of valid UTF-8 with no control character, is clean, and has no "."
//     or ".." name.
//   - Merge has at least one key. Each key is valid UTF-8 and not empty,
//     and each value is valid JSON with no object that has the same key
//     two times. The keys and the values together have at most
//     MaxAgentFileSize bytes.
//   - Marker has at most 128 bytes of valid UTF-8 with no control
//     character.
//   - Mode has only permission bits (0o777).
//   - Format is empty, AgentFileFormatJSON or AgentFileFormatTOMLTable.
//     A file with Under needs a Format, and a TOML file needs Under.
//   - Under has at most 128 bytes, and OwnedPrefix at most 256 bytes,
//     of valid UTF-8 with no control character. Under is one or more
//     names with a dot between two names. A name has only ASCII letters,
//     digits, "_" and "-".
//   - A TOML file, and a file with OwnedPrefix, has no KeepIfSet and no
//     Marker.
//   - Each merge key of a TOML file is a name as in Under, with at most
//     128 bytes. Each value of a TOML file is a JSON object or null.
//   - Rule is empty, AgentFileRuleDefaults or AgentFileRuleCreate. A file
//     with a Rule has no KeepIfSet, no Marker and no OwnedPrefix. A file
//     with AgentFileRuleCreate also has no Under and is a JSON file.
//   - With AgentFileRuleDefaults, a merge key of a TOML file can be any
//     text with no control character, with at most 4096 bytes. No merge
//     value is null. The values have at most 16 levels.
//   - Owned has at most MaxAgentFileOwned values. Each has 1 to 512 bytes
//     of valid UTF-8 with no control character. Only a JSON file with
//     AgentFileRuleDefaults or with a Marker has Owned values.
//
// The error tells the path, but never a value of Merge.
func (f AgentFile) Validate() error {
	if err := checkAgentFilePath(f.Path); err != nil {
		return err
	}
	if len(f.Merge) == 0 {
		return fmt.Errorf("%q: no keys to merge", f.Path)
	}
	size := 0
	for k, v := range f.Merge {
		if k == "" {
			return fmt.Errorf("%q: a merge key is empty", f.Path)
		}
		if !utf8.ValidString(k) {
			return fmt.Errorf("%q: a merge key is not valid UTF-8", f.Path)
		}
		if !json.Valid(v) {
			return fmt.Errorf("%q: the value of a merge key is not valid JSON", f.Path)
		}
		if jsonRepeatsKey(v) {
			return fmt.Errorf("%q: an object in the value of a merge key has the same key two times", f.Path)
		}
		size += len(k) + len(v)
	}
	if size > MaxAgentFileSize {
		return fmt.Errorf("%q: the merge keys and values have %d bytes; the limit is %d", f.Path, size, MaxAgentFileSize)
	}
	if len(f.Marker) > maxAgentFileMarker || !utf8.ValidString(f.Marker) || hasControl(f.Marker) {
		return fmt.Errorf("%q: the marker is not valid", f.Path)
	}
	if f.Mode&^0o777 != 0 {
		return fmt.Errorf("%q: the mode %#o has bits other than permission bits", f.Path, f.Mode)
	}
	switch f.Format {
	case "", AgentFileFormatJSON, AgentFileFormatTOMLTable:
	default:
		return fmt.Errorf("%q: the format is not %q or %q", f.Path, AgentFileFormatJSON, AgentFileFormatTOMLTable)
	}
	if f.Under != "" && f.Format == "" {
		return fmt.Errorf("%q: a file with a merge location (under) needs a format", f.Path)
	}
	if f.Format == AgentFileFormatTOMLTable && f.Under == "" {
		return fmt.Errorf("%q: a TOML file needs a table name (under)", f.Path)
	}
	if len(f.Under) > maxAgentFileUnder || !utf8.ValidString(f.Under) || hasControl(f.Under) {
		return fmt.Errorf("%q: the merge location (under) is not valid", f.Path)
	}
	if len(f.OwnedPrefix) > maxAgentFileOwnedPrefix || !utf8.ValidString(f.OwnedPrefix) || hasControl(f.OwnedPrefix) {
		return fmt.Errorf("%q: the owned prefix is not valid", f.Path)
	}
	if f.Under != "" {
		for _, name := range strings.Split(f.Under, ".") {
			if !isAgentFileName(name) {
				return fmt.Errorf("%q: the merge location (under) is not names with a dot between them", f.Path)
			}
		}
	}
	if (f.Format == AgentFileFormatTOMLTable || f.OwnedPrefix != "") && (f.KeepIfSet || f.Marker != "") {
		return fmt.Errorf("%q: keep_if_set and marker do not go with a TOML file or an owned prefix", f.Path)
	}
	if err := f.validateRule(); err != nil {
		return err
	}
	if f.Format == AgentFileFormatTOMLTable {
		for k, v := range f.Merge {
			switch {
			case f.Rule == AgentFileRuleDefaults && len(k) <= maxAgentFileTOMLText && !hasControl(k):
			case len(k) > maxAgentFileTOMLKey || !isAgentFileName(k):
				return fmt.Errorf("%q: a merge key of a TOML file is not a name", f.Path)
			}
			if !isJSONObjectOrNull(v) {
				return fmt.Errorf("%q: a merge value of a TOML file is not a JSON object or null", f.Path)
			}
		}
	}
	return nil
}

// validateRule checks the fields Rule and Owned of an agent file.
func (f AgentFile) validateRule() error {
	switch f.Rule {
	case "":
	case AgentFileRuleDefaults, AgentFileRuleCreate:
		if f.KeepIfSet || f.Marker != "" || f.OwnedPrefix != "" {
			return fmt.Errorf("%q: keep_if_set, marker and owned_prefix do not go with the rule %q", f.Path, f.Rule)
		}
	default:
		return fmt.Errorf("%q: the rule is not %q or %q", f.Path, AgentFileRuleDefaults, AgentFileRuleCreate)
	}
	if f.Rule == AgentFileRuleCreate && (f.Under != "" || f.Format == AgentFileFormatTOMLTable) {
		return fmt.Errorf("%q: a file with the rule %q has no merge location (under) and no TOML format", f.Path, f.Rule)
	}
	if f.Rule == AgentFileRuleDefaults {
		for _, v := range f.Merge {
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				return fmt.Errorf("%q: a value of a file with the rule %q is null", f.Path, f.Rule)
			}
			if jsonDepth(v) > maxAgentFileDepth {
				return fmt.Errorf("%q: a value of a file with the rule %q has more than %d levels", f.Path, f.Rule, maxAgentFileDepth)
			}
		}
	}
	if len(f.Owned) == 0 {
		return nil
	}
	if f.Format == AgentFileFormatTOMLTable || (f.Rule != AgentFileRuleDefaults && f.Marker == "") {
		return fmt.Errorf("%q: only a JSON file with a marker or with the rule %q has owned values", f.Path, AgentFileRuleDefaults)
	}
	if len(f.Owned) > MaxAgentFileOwned {
		return fmt.Errorf("%q: %d owned values; the limit is %d", f.Path, len(f.Owned), MaxAgentFileOwned)
	}
	for _, s := range f.Owned {
		if s == "" || len(s) > maxAgentFileOwned || !utf8.ValidString(s) || hasControl(s) {
			return fmt.Errorf("%q: an owned value is not valid", f.Path)
		}
	}
	return nil
}

// jsonDepth returns the number of open objects and arrays at the deepest
// place of the valid JSON value v.
func jsonDepth(v json.RawMessage) int {
	depth, deepest, text := 0, 0, false
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case text:
			if c == '\\' {
				i++
			} else if c == '"' {
				text = false
			}
		case c == '"':
			text = true
		case c == '{' || c == '[':
			depth++
			deepest = max(deepest, depth)
		case c == '}' || c == ']':
			depth--
		}
	}
	return deepest
}

// jsonRepeatsKey tells if an object in the valid JSON value v has the same
// key two times. The guest agent would write such a value, but refuse the
// file at the next merge.
func jsonRepeatsKey(v json.RawMessage) bool {
	// An open object has the keys that came. An open array has nil.
	type level struct {
		keys  map[string]bool
		value bool // the next token is the value of a key
	}
	var open []level
	dec := json.NewDecoder(bytes.NewReader(v))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if tok == json.Delim('}') || tok == json.Delim(']') {
			open = open[:len(open)-1]
			continue
		}
		if len(open) > 0 && open[len(open)-1].keys != nil {
			top := &open[len(open)-1]
			if !top.value {
				key, _ := tok.(string)
				if top.keys[key] {
					return true
				}
				top.keys[key], top.value = true, true
				continue
			}
			top.value = false
		}
		switch tok {
		case json.Delim('{'):
			open = append(open, level{keys: map[string]bool{}})
		case json.Delim('['):
			open = append(open, level{})
		}
	}
}

// isAgentFileName tells if s is a name of AgentFile.Under or a merge key
// of a TOML file: one or more ASCII letters, digits, "_" and "-". Such a
// name is a bare key in TOML.
func isAgentFileName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// isJSONObjectOrNull tells if the valid JSON value v is an object or null.
func isJSONObjectOrNull(v json.RawMessage) bool {
	t := bytes.TrimSpace(v)
	return (len(t) > 0 && t[0] == '{') || bytes.Equal(t, []byte("null"))
}

// checkAgentFilePath checks the form of AgentFile.Path. The error quotes
// the path only when it is short, valid text.
func checkAgentFilePath(p string) error {
	switch {
	case p == "":
		return errors.New("the path is empty")
	case len(p) > MaxAgentFilePath:
		return fmt.Errorf("the path has %d bytes; the limit is %d", len(p), MaxAgentFilePath)
	case !utf8.ValidString(p) || hasControl(p):
		return errors.New("the path is not valid text")
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("%q: the path is not relative to the home folder", p)
	case path.Clean(p) != p || p == ".":
		return fmt.Errorf("%q: the path is not clean", p)
	}
	for _, name := range strings.Split(p, "/") {
		if name == ".." {
			return fmt.Errorf("%q: the path has a \"..\" name", p)
		}
	}
	return nil
}
