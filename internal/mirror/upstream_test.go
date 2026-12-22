package mirror

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func TestCheckManifest(t *testing.T) {
	const (
		oci   = "application/vnd.oci.image.manifest.v1+json"
		index = "application/vnd.oci.image.index.v1+json"
		d2    = "application/vnd.docker.distribution.manifest.v2+json"
		list  = "application/vnd.docker.distribution.manifest.list.v2+json"
	)
	ok := []struct {
		ct, body, want string
	}{
		{oci, `{"schemaVersion":2,"config":{}}`, oci},
		{oci + "; charset=utf-8", `{"schemaVersion":2,"mediaType":"` + oci + `","config":{},"layers":[]}`, oci},
		{"", `{"schemaVersion":2,"mediaType":"` + index + `","manifests":[]}`, index},
		{index, `{"schemaVersion":2,"manifests":[]}`, index},
		{"application/json", ` {"schemaVersion":2,"mediaType":"` + d2 + `","config":{}}`, d2},
		{d2, `{"schemaVersion":2,"mediaType":"` + d2 + `","config":{}}`, d2},
		{list, `{"schemaVersion":2,"mediaType":"` + list + `","manifests":[]}`, list},
		{"Application/VND.OCI.Image.Manifest.v1+JSON", `{"schemaVersion":2,"config":{}}`, oci},
	}
	for _, c := range ok {
		got, err := checkManifest(c.ct, []byte(c.body))
		if err != nil || got != c.want {
			t.Errorf("checkManifest(%q, %q) = %q, %v; want %q", c.ct, c.body, got, err, c.want)
		}
	}
	bad := []struct{ ct, body string }{
		{oci, ``},
		{oci, `[]`},
		{oci, `"x"`},
		{oci, `{"schemaVersion":1,"config":{}}`},
		{oci, `{"schemaVersion":"2","config":{}}`},
		{oci, `{}`},
		{oci, `{"schemaVersion":2,"config":{}`},
		{oci, `{"schemaVersion":2,"config":{}}x`},
		{"", `{"schemaVersion":2,"config":{}}`},
		{"application/json", `{"schemaVersion":2,"config":{}}`},
		{oci, `{"schemaVersion":2,"mediaType":"` + index + `","manifests":[]}`},
		{oci, `{"schemaVersion":2,"mediaType":"text/html","config":{}}`},
		{"application/vnd.docker.distribution.manifest.v1+prettyjws", `{"schemaVersion":2,"config":{}}`},
		{oci, `{"schemaVersion":2,"config":{},"pad":"` + strings.Repeat("a", MaxManifestBytes) + `"}`},
		// The content must agree with the media type.
		{oci, `{"schemaVersion":2}`},
		{oci, `{"schemaVersion":2,"manifests":[]}`},
		{oci, `{"schemaVersion":2,"config":{},"manifests":[]}`},
		{index, `{"schemaVersion":2,"config":{}}`},
		{index, `{"schemaVersion":2}`},
		{index, `{"schemaVersion":2,"manifests":[],"config":{}}`},
		// A Docker manifest gives its media type.
		{d2, `{"schemaVersion":2,"config":{}}`},
		{list, `{"schemaVersion":2,"manifests":[]}`},
		{d2, `{"schemaVersion":2,"mediaType":"` + list + `","manifests":[]}`},
	}
	for _, c := range bad {
		if got, err := checkManifest(c.ct, []byte(c.body)); err == nil {
			t.Errorf("checkManifest(%q, %.60q) = %q, want an error", c.ct, c.body, got)
		}
	}
}

// describe never gives a URL, a query or the text of the registry.
func TestDescribe(t *testing.T) {
	secret := "X-Amz-Signature=abcdef&token=s3cr3t"
	cases := []struct {
		err  error
		want string
	}{
		{&DeniedError{Host: "evil.example.com", RuleID: "builtin:deny-all", Reason: "r"}, "blocked by Sandpit policy: evil.example.com (rule builtin:deny-all)"},
		{fmt.Errorf("x: %w", &statusError{status: 500}), "the registry answered 500"},
		{&transport.Error{StatusCode: 401}, "the registry answered 401"},
		{&url.Error{Op: "Get", URL: "https://cdn.example.com/blob?" + secret, Err: errors.New("dial: " + secret)}, "the mirror cannot reach cdn.example.com"},
		{&url.Error{Op: "Get", URL: "https://x/?" + secret, Err: errRedirect}, errRedirect.Error()},
		{&url.Error{Op: "Get", URL: "http://x/?" + secret, Err: errHTTP}, errHTTP.Error()},
		{context.Canceled, "the request was cancelled"},
		{fmt.Errorf("w: %w", context.DeadlineExceeded), errTimeout.Error()},
		{&badUpstream{reason: "the manifest is too large"}, "the manifest is too large"},
		{errors.New(secret), "the request to the registry failed"},
	}
	for _, c := range cases {
		got := describe(c.err)
		if got != c.want {
			t.Errorf("describe(%v) = %q, want %q", c.err, got, c.want)
		}
		if strings.Contains(got, "s3cr3t") {
			t.Errorf("describe leaks: %q", got)
		}
	}
}

func TestCleanText(t *testing.T) {
	if got := cleanText("a\x00b\u202ec\nd", 100); got != "a b c d" {
		t.Errorf("cleanText = %q", got)
	}
	if got := cleanText(strings.Repeat("é", 10), 7); got != "ééé..." {
		t.Errorf("cleanText cut = %q", got)
	}
	e := &DeniedError{Host: "a\x1b[31mb", RuleID: "r\u202e"}
	if got := e.guestText(); got != "Blocked by Sandpit policy: a [31mb (rule r)" {
		t.Errorf("guestText = %q", got)
	}
}
