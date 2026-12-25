package credentials

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Redacted replaces a secret value or a placeholder in text for logs,
// events and audit records.
const Redacted = "[redacted]"

// values reads the bindings of the sandbox and their secrets. With
// refresh, it refreshes the OAuth records that expire soon. On a store
// error, it returns the error and Values that know no value.
func (i *Injector) values(ctx context.Context, sb *Sandbox, refresh bool) (*Values, error) {
	loaded := time.Now()
	vals, err := i.load(ctx, sb, refresh)
	if err != nil {
		return &Values{err: err, inj: i}, err
	}
	out := &Values{vals: vals, budget: &i.budget, replace: &i.replace, limits: i.limits, rejections: i.rejections, loaded: loaded, inj: i}
	if sb != nil {
		out.sandbox = sb.Name
	}
	return out, nil
}

// redactNeedles returns the texts that Redact removes: each placeholder,
// and each real value that is long enough for the injector to look for.
// The longest come first, so that a value that holds another one goes as a
// whole.
func (v *Values) redactNeedles() []string {
	var out []string
	for _, x := range v.vals {
		out = append(out, x.placeholders()...)
		for _, p := range x.parts {
			if len(p.real) >= minRealLen {
				out = append(out, p.real)
			}
		}
	}
	for _, p := range v.session.secrets() {
		if len(p.real) >= minRealLen {
			out = append(out, p.real)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(out)
}

func (v *Values) redact(s string) string {
	if v == nil || s == "" {
		return s
	}
	if v.err != nil {
		// The values are not known, so any text can hold one.
		return Redacted
	}
	needles := v.redactNeedles()
	if len(needles) == 0 {
		return s
	}
	out := s
	for _, n := range needles {
		out = replaceASCIIFold(out, n, Redacted)
	}
	// The forms that the misuse check also finds: a case fold out of ASCII,
	// which the replace above does not do, and an escaped form that the
	// server decodes. These cannot be cut out of the text, so the whole
	// text goes.
	if containsFold(out, needles) {
		return Redacted
	}
	if d := unescape(out); d != "" && containsFold(d, needles) {
		return Redacted
	}
	return out
}

func (i *Injector) redact(sb *Sandbox, s string) string {
	if s == "" {
		return s
	}
	v, _ := i.values(context.Background(), sb, false)
	return v.redact(s)
}

// containsFold tells if s has one of the needles, with no regard to case,
// as findFold compares.
func containsFold(s string, needles []string) bool {
	ls := strings.ToLower(s)
	for _, n := range needles {
		if strings.Contains(ls, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

// replaceASCIIFold replaces each match of old in s with repl. Letters A to
// Z match with no regard to case. Only ASCII letters change case, so the
// positions in the folded text are the positions in s.
func replaceASCIIFold(s, old, repl string) string {
	if old == "" || len(old) > len(s) {
		return s
	}
	ls, lo := asciiLower(s), asciiLower(old)
	var b strings.Builder
	i := 0
	for {
		j := strings.Index(ls[i:], lo)
		if j < 0 {
			break
		}
		b.WriteString(s[i : i+j])
		b.WriteString(repl)
		i += j + len(lo)
	}
	if i == 0 {
		return s
	}
	b.WriteString(s[i:])
	return b.String()
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// failResponse replaces a response that the injector cannot scrub with an
// error. It changes the header map in place, because the header of a 1xx
// answer is the map of the transport.
func failResponse(resp *http.Response) {
	const msg = "Sandpit gateway: the secret store did not answer, so the gateway cannot remove secret values from the response.\n"
	if resp.Body != nil {
		resp.Body.Close()
	}
	if resp.Header == nil {
		resp.Header = http.Header{}
	}
	clear(resp.Header)
	resp.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp.Header.Set("Content-Length", strconv.Itoa(len(msg)))
	resp.StatusCode = http.StatusBadGateway
	resp.Status = "502 Bad Gateway"
	resp.Trailer = nil
	resp.TransferEncoding = nil
	resp.ContentLength = int64(len(msg))
	resp.Body = io.NopCloser(strings.NewReader(msg))
}
