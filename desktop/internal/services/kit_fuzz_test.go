package services

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// FuzzKitApprovalText reads the kit data of an approval as JSON, as the
// approval queue gets it from an event, and checks that CleanKitApproval
// and KitApprovalText give safe text within the limits.
func FuzzKitApprovalText(f *testing.F) {
	f.Add("dev", []byte(`{"identity":"docker.io/acme/tools","display_name":"Acme","refs":["docker.io/acme/tools:1"],`+
		`"widenings":[{"kind":"new capability","type":"com.docker.sandbox/network-policy@2","detail":"*.example.com","warning":"wildcard"}],`+
		`"optional":[{"type":"com.docker.sandbox/volume@1","optional":true,"claimed":true,"decision":{"accepted":true}}],`+
		`"retained_volumes":[{"name":"cache","path":"/home/agent/.cache","used_bytes":-1},{"name":"d","path":"/d","used_bytes":4096}],"more":2}`))
	f.Add("a\u202eb", []byte(`{"identity":"\u0000\u001b[31m","display_name":"\u2028x\ud800","widenings":[]}`))
	f.Add("", []byte(`{"identity":"","refs":["a","b","c"],"widenings":[{"kind":"","type":""}]}`))
	f.Add("x", []byte(`null`))
	f.Fuzz(func(t *testing.T, sandbox string, data []byte) {
		var in *api.KitApproval
		if json.Unmarshal(data, &in) != nil {
			return
		}
		var before []byte
		if in != nil {
			before, _ = json.Marshal(in)
		}
		out, more := CleanKitApproval(in)
		if in == nil {
			if out != nil || more != 0 {
				t.Fatalf("CleanKitApproval(nil) = %+v, %d", out, more)
			}
		} else {
			after, _ := json.Marshal(in)
			if string(before) != string(after) {
				t.Fatal("CleanKitApproval changed its input")
			}
			checkCleanKit(t, in, out, more)
			// A clean copy cleans to the same copy.
			again, more2 := CleanKitApproval(out)
			if more2 != 0 || !reflect.DeepEqual(again, out) {
				t.Fatalf("cleaning twice changed the data: more %d\n%+v\n%+v", more2, out, again)
			}
		}
		for _, k := range []*api.KitApproval{in, out} {
			s := KitApprovalText(sandbox, k)
			if len(s) > MaxKitSummary+3 {
				t.Fatalf("summary has %d bytes", len(s))
			}
			checkText(t, "summary", s)
			if strings.Contains(s, "\n") {
				t.Fatal("the summary has a line break")
			}
		}
	})
}

// checkCleanKit checks the limits of a cleaned kit approval.
func checkCleanKit(t *testing.T, in, out *api.KitApproval, more int) {
	t.Helper()
	total := 0
	text := func(what, s string, max int) {
		t.Helper()
		if len(s) > max+3 {
			t.Fatalf("%s has %d bytes, limit %d", what, len(s), max)
		}
		checkText(t, what, s)
		total += len(s)
	}
	textPtr := func(what string, p *string, max int) {
		t.Helper()
		if p != nil {
			if *p == "" {
				t.Fatalf("%s is an empty text, not nil", what)
			}
			text(what, *p, max)
		}
	}
	text("identity", out.Identity, maxKitIdentity)
	textPtr("display name", out.DisplayName, maxKitName)
	kept := 0
	if out.Refs != nil {
		if len(*out.Refs) > MaxKitRefs {
			t.Fatalf("%d refs", len(*out.Refs))
		}
		kept += len(*out.Refs)
		for _, r := range *out.Refs {
			text("ref", r, maxKitShownRef)
		}
	}
	if len(out.Widenings) > MaxKitWidenings {
		t.Fatalf("%d widenings", len(out.Widenings))
	}
	kept += len(out.Widenings)
	for _, w := range out.Widenings {
		text("kind", w.Kind, maxKitKind)
		text("type", w.Type, maxKitType)
		textPtr("detail", w.Detail, maxKitDetail)
		textPtr("warning", w.Warning, maxKitDetail)
	}
	if out.Optional != nil {
		if len(*out.Optional) > MaxKitOptional {
			t.Fatalf("%d optional", len(*out.Optional))
		}
		kept += len(*out.Optional)
		for _, c := range *out.Optional {
			if c.Decision != nil {
				t.Fatal("an optional capability has a decision")
			}
			text("type", c.Type, maxKitType)
			textPtr("name", c.Name, maxKitName)
			textPtr("description", c.Description, maxKitDetail)
			textPtr("group", c.Group, maxKitName)
			textPtr("kit", c.Kit, maxKitShownRef)
		}
	}
	if out.RetainedVolumes != nil {
		if len(*out.RetainedVolumes) > MaxKitVolumes {
			t.Fatalf("%d volumes", len(*out.RetainedVolumes))
		}
		kept += len(*out.RetainedVolumes)
		for _, v := range *out.RetainedVolumes {
			text("volume name", v.Name, maxKitName)
			text("volume path", v.Path, maxKitPath)
			if v.UsedBytes != nil && *v.UsedBytes < 0 {
				t.Fatalf("used bytes %d", *v.UsedBytes)
			}
		}
	}
	if total > MaxKitText {
		t.Fatalf("%d bytes of text, limit %d", total, MaxKitText)
	}
	all := len(in.Widenings)
	if in.Refs != nil {
		all += len(*in.Refs)
	}
	if in.Optional != nil {
		all += len(*in.Optional)
	}
	if in.RetainedVolumes != nil {
		all += len(*in.RetainedVolumes)
	}
	if kept+more != all {
		t.Fatalf("kept %d and left out %d of %d entries", kept, more, all)
	}
}

// checkText checks that s is valid UTF-8 with no control characters, no
// bidi controls and no line separators.
func checkText(t *testing.T, what, s string) {
	t.Helper()
	if !utf8.ValidString(s) {
		t.Fatalf("%s is not valid UTF-8: %q", what, s)
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r) {
			t.Fatalf("%s has the character %U: %q", what, r, s)
		}
	}
}
