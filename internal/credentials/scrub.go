package credentials

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// MinScrubLen is the shortest value that a Scrubber looks for, in bytes. A
// shorter value would match ordinary text. Real API keys and tokens are
// much longer. A caller that must remove a value from all answers refuses
// a shorter value.
const MinScrubLen = minRealLen

// maxScrubPasses is the largest number of passes of Scrubber.String. One
// pass is usually enough. A second pass is necessary only when a
// replacement and the text next to it make a new match.
const maxScrubPasses = 4

// ErrUnscrubbable is the error of Scrubber.Response for a body that a
// Scrubber cannot change: a body with a content coding, or the connection
// of a protocol upgrade.
var ErrUnscrubbable = errors.New("the answer has a body that the gateway cannot scrub: a compressed body or an upgraded connection")

// Scrubber removes secret values from text and from HTTP answers. It is
// the shared scrubber of the gateway: the MCP gateway uses it for the
// answers of remote MCP servers.
//
// A Scrubber looks for each value in its plain form and in the forms that
// JSON encoders write: with the escapes of JSON, with the HTML-safe
// escapes (< for "<"), and with "\/" for "/". It does not find a
// value in other escaped forms, for example with \u escapes for letters.
// Decode such text first, and then use String on the decoded text.
//
// A Scrubber matches bytes exactly, as the proxy does for responses. It
// ignores values shorter than MinScrubLen. A Scrubber is safe for
// concurrent use. A nil *Scrubber knows no value and changes nothing.
type Scrubber struct {
	m    *matcher
	repl [][]byte
	// sameLen is true when each replacement has the length of its value,
	// so that a body keeps its length.
	sameLen bool
	// redactedClean is false when Redacted itself holds a value.
	redactedClean bool
	// replClean is false when a replacement holds a value, so that a pass
	// with no change can still leave a value.
	replClean bool
}

// NewScrubber returns a Scrubber that replaces each value with Redacted.
// It returns nil when no value has at least MinScrubLen bytes.
func NewScrubber(values ...[]byte) *Scrubber {
	pairs := make(map[string]string)
	for _, v := range values {
		addScrubPairs(pairs, string(v), Redacted)
	}
	return newScrubber(pairs)
}

// Scrubber returns a Scrubber for the real values of the bindings, and for
// the extra values. A real value becomes its placeholder, as ScrubResponse
// does, or Redacted when the guest has no placeholder for it. An extra
// value becomes Redacted, also when it is a real value of a binding. When
// the values are not known (Load returned an error), the Scrubber knows
// only the extra values: check the error of Load first. A nil *Values
// gives a Scrubber of the extra values.
func (v *Values) Scrubber(extra ...[]byte) *Scrubber {
	pairs := make(map[string]string)
	if v != nil {
		for _, x := range v.vals {
			for _, p := range x.parts {
				repl := p.placeholder
				if repl == "" {
					repl = Redacted
				}
				addScrubPairs(pairs, p.real, repl)
			}
		}
	}
	// The extra values come last, so that they win over a binding with
	// the same value.
	for _, e := range extra {
		addScrubPairs(pairs, string(e), Redacted)
	}
	return newScrubber(pairs)
}

// ScrubValues removes values from the header, the trailer and the body of
// resp: each value, in its plain and JSON forms, becomes Redacted. The
// body changes as a stream. ScrubValues ignores values shorter than
// MinScrubLen. For a body that it cannot change (see ErrUnscrubbable), it
// closes the body and returns the error: the caller must not use the
// answer.
func ScrubValues(resp *http.Response, values [][]byte) error {
	return NewScrubber(values...).Response(resp, nil)
}

// addScrubPairs adds each form of value, with its replacement, to pairs.
func addScrubPairs(pairs map[string]string, value, repl string) {
	if len(value) < MinScrubLen {
		return
	}
	for _, f := range scrubForms(value) {
		pairs[f] = repl
	}
}

// scrubForms returns the forms of a value that a Scrubber looks for: the
// plain value, the JSON forms with and without the HTML-safe escapes, and
// these forms with "\/" for "/". A value that is not valid UTF-8 has only
// its plain form: a JSON encoder changes the bytes that are not valid, so
// the other forms do not hold the value.
func scrubForms(v string) []string {
	forms := []string{v}
	if !utf8.ValidString(v) {
		return forms
	}
	add := func(f string) {
		if f != "" && !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	add(string(escapeValue([]byte(v), escapeJSON)))
	if b, err := json.Marshal(v); err == nil && len(b) >= 2 {
		add(string(b[1 : len(b)-1]))
	}
	for _, f := range slices.Clone(forms) {
		if strings.Contains(f, "/") {
			add(strings.ReplaceAll(f, "/", `\/`))
		}
	}
	return forms
}

// newScrubber returns a Scrubber for the pairs of forms and replacements,
// or nil when there are none.
func newScrubber(pairs map[string]string) *Scrubber {
	if len(pairs) == 0 {
		return nil
	}
	olds := make([]string, 0, len(pairs))
	for o := range pairs {
		olds = append(olds, o)
	}
	m := newMatcher(olds)
	if m == nil {
		return nil
	}
	s := &Scrubber{m: m, repl: make([][]byte, len(m.pats)), sameLen: true}
	for i, p := range m.pats {
		r := pairs[string(p)]
		s.repl[i] = []byte(r)
		if len(r) != len(p) {
			s.sameLen = false
		}
	}
	s.redactedClean = !s.containsBytes([]byte(Redacted))
	s.replClean = !slices.ContainsFunc(s.repl, s.containsBytes)
	return s
}

// String returns text with each value replaced. The result holds no form
// of a value: when the replacements make a new match again and again,
// String returns Redacted, or "" when Redacted itself holds a value.
func (s *Scrubber) String(text string) string {
	if s == nil || text == "" {
		return text
	}
	out := text
	for range maxScrubPasses {
		next := replaceAll(out, s.m, s.repl)
		if next == out {
			if s.replClean {
				return out
			}
			break
		}
		out = next
	}
	if !s.containsBytes([]byte(out)) {
		return out
	}
	if s.redactedClean {
		return Redacted
	}
	return ""
}

// Contains tells if text holds a form of a value.
func (s *Scrubber) Contains(text string) bool {
	return s.ContainsBytes([]byte(text))
}

// ContainsBytes tells if b holds a form of a value.
func (s *Scrubber) ContainsBytes(b []byte) bool {
	if s == nil {
		return false
	}
	return s.containsBytes(b)
}

func (s *Scrubber) containsBytes(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if len(s.m.byFirst[b[i]]) == 0 {
			continue
		}
		if idx, _ := s.m.at(b, i, true); idx >= 0 {
			return true
		}
	}
	return false
}

// Response replaces each value in the header, the trailer and the body of
// resp. The body changes as a stream, and it gets an unknown length
// (ContentLength -1) when a replacement changes the length. found, when it
// is not nil, runs once when the Scrubber replaces a value. For a body
// that the Scrubber cannot change (see ErrUnscrubbable), Response closes
// the body and returns the error: the caller must not use the answer. A
// nil Scrubber changes nothing and returns nil.
func (s *Scrubber) Response(resp *http.Response, found func()) error {
	if s == nil || resp == nil {
		return nil
	}
	var once sync.Once
	hit := func() {
		if found != nil {
			once.Do(found)
		}
	}
	s.scrubHeader(resp.Header, hit)
	if resp.StatusCode == http.StatusSwitchingProtocols {
		closeResponse(resp)
		return ErrUnscrubbable
	}
	if resp.Body == nil || resp.Body == http.NoBody {
		s.scrubHeader(resp.Trailer, hit)
		return nil
	}
	if !identityBody(resp.Header) {
		closeResponse(resp)
		return ErrUnscrubbable
	}
	st := newStream(resp.Body, s.m, func(i int) ([]byte, error) {
		hit()
		return s.repl[i], nil
	})
	// The transport fills the trailer when the body ends.
	st.atEOF = func() error {
		s.scrubHeader(resp.Trailer, hit)
		return nil
	}
	resp.Body = readCloser{Reader: st, Closer: resp.Body}
	if !s.sameLen {
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
		if resp.ProtoMajor == 1 && resp.ProtoMinor >= 1 {
			resp.TransferEncoding = []string{"chunked"}
		}
	}
	return nil
}

// scrubHeader replaces the values in the header values of h.
func (s *Scrubber) scrubHeader(h http.Header, hit func()) {
	for k, vs := range h {
		for j, v := range vs {
			if nv := s.String(v); nv != v {
				h[k][j] = nv
				hit()
			}
		}
	}
}

// closeResponse closes the body of an answer that the caller must not
// use.
func closeResponse(resp *http.Response) {
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
}
