package mcpgw

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestValidators(t *testing.T) {
	for _, tc := range []struct {
		s    string
		name bool
		uri  bool
	}{
		{"a", true, false},
		{"read_file.v2-x", true, false},
		{strings.Repeat("a", MaxNameLength), true, false},
		{strings.Repeat("a", MaxNameLength+1), false, false},
		{"", false, false},
		{"a b", false, false},
		{"a/b", false, false},
		{"\u00e9", false, false},
		{"file:///etc/hosts", false, true},
		{"git+ssh://h/x{?y}", false, true},
		{"x:", false, true},
		{":x", false, false},
		{"1x:y", false, false},
		{"no-scheme", true, false},
		{"file:///a b", false, false},
		{"file:///a\u202eb", false, false},
		{"file:///a\u2028b", false, false},
		{"file:///a\x00b", false, false},
		{"file:///\xff", false, false},
		{"file:///" + strings.Repeat("a", MaxURISize), false, false},
	} {
		if got := validName(tc.s); got != tc.name {
			t.Errorf("validName(%q) = %v", tc.s, got)
		}
		if got := validURI(tc.s); got != tc.uri {
			t.Errorf("validURI(%q) = %v", tc.s, got)
		}
	}
	for s, want := range map[string]bool{"": true, "text/plain": true, "application/vnd.x+json; charset=utf-8": false,
		"image/png": true, "a\x7f": false, strings.Repeat("a", maxMIMEType+1): false} {
		if got := validMIMEType(s); got != want {
			t.Errorf("validMIMEType(%q) = %v", s, got)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"plain", "plain"},
		{"a\nb\tc\x1b[0m", "a b c [0m"},
		{"bad \xff byte", "bad   byte"},
		{"r\u202ex\u2029y", "r x y"},
		{"  trim  ", "trim"},
		{strings.Repeat("x", 20), strings.Repeat("x", 10) + "..."},
		{strings.Repeat("\u00e9", 10), strings.Repeat("\u00e9", 5) + "..."},
	} {
		if got := cleanText(tc.in, 10); got != tc.want {
			t.Errorf("cleanText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseCursor(t *testing.T) {
	for _, tc := range []struct {
		cursor string
		n      int
		pos    int
		ok     bool
	}{
		{"", 0, 0, true},
		{"sandpit-1.0", 5, 0, true},
		{"sandpit-1.5", 5, 5, true},
		{"sandpit-1.6", 5, 0, false},
		{"sandpit-1.05", 5, 0, false},
		{"sandpit-1.", 5, 0, false},
		{"sandpit-1.-1", 5, 0, false},
		{"sandpit-1.1x", 5, 0, false},
		{"sandpit-1.1234567890", 1 << 40, 0, false},
		{"sandpit-2.1", 5, 0, false},
		{"1", 5, 0, false},
		{"sandpit-1." + strings.Repeat("1", maxCursor), 5, 0, false},
	} {
		pos, ok := parseCursor(tc.cursor, tc.n)
		if pos != tc.pos || ok != tc.ok {
			t.Errorf("parseCursor(%q, %d) = %d, %v", tc.cursor, tc.n, pos, ok)
		}
	}
}

func TestMatchTemplate(t *testing.T) {
	v := &view{kind: kindTemplates, items: []viewItem{
		{name: "file:///{path}", target: target{server: "fs"}},
		{name: "file:///docs/{name}", target: target{server: "docs"}},
		{name: "db://main", target: target{server: "db"}},
		{name: "file:///docs/{other}", target: target{server: "late"}},
	}}
	for uri, want := range map[string]string{
		"file:///etc/hosts":    "fs",
		"file:///docs/readme":  "docs",
		"db://main":            "db",
		"db://main/x":          "",
		"http://example.test/": "",
	} {
		got, ok := v.matchTemplate(uri)
		if ok != (want != "") || got.server != want {
			t.Errorf("matchTemplate(%q) = %q, %v, want %q", uri, got.server, ok, want)
		}
	}
}

func TestCleanContent(t *testing.T) {
	ann := &mcp.Annotations{Audience: []mcp.Role{"user", "system", "assistant"}, LastModified: "2026-01-01T00:00:00Z"}
	ann.SetPriority(2)
	c, ok := cleanContent(&mcp.TextContent{Text: "t", Annotations: ann, Meta: mcp.Meta{"k": "v"}})
	if !ok {
		t.Fatal("text content dropped")
	}
	tc := c.(*mcp.TextContent)
	if tc.Meta != nil || len(tc.Annotations.Audience) != 2 || tc.Annotations.HasPriority() ||
		tc.Annotations.LastModified != ann.LastModified {
		t.Errorf("text content = %+v, annotations %+v", tc, tc.Annotations)
	}
	ann2 := &mcp.Annotations{LastModified: "bad\nvalue"}
	ann2.SetPriority(0.5)
	if got := copyAnnotations(ann2); got.LastModified != "" || !got.HasPriority() || got.Priority != 0.5 {
		t.Errorf("copyAnnotations = %+v", got)
	}

	neg := int64(-1)
	for name, tc := range map[string]struct {
		in mcp.Content
		ok bool
	}{
		"image":          {&mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png"}, true},
		"image bad mime": {&mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png\n"}, false},
		"audio":          {&mcp.AudioContent{Data: []byte{1}, MIMEType: "audio/wav"}, true},
		"audio bad mime": {&mcp.AudioContent{MIMEType: "a b"}, false},
		"link":           {&mcp.ResourceLink{URI: "file:///x", Name: "x", Size: &neg}, true},
		"link bad uri":   {&mcp.ResourceLink{URI: "no scheme"}, false},
		"embedded":       {&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "file:///x", Text: "t"}}, true},
		"embedded nil":   {&mcp.EmbeddedResource{}, false},
		"embedded bad":   {&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "bad"}}, false},
		"nil":            {nil, false},
	} {
		got, ok := cleanContent(tc.in)
		if ok != tc.ok {
			t.Errorf("%s: ok = %v", name, ok)
			continue
		}
		if l, isLink := got.(*mcp.ResourceLink); isLink && l.Size != nil {
			t.Errorf("%s: negative size kept", name)
		}
	}
}

func TestCheckResources(t *testing.T) {
	it, reason := checkResource(&mcp.Resource{URI: "file:///a", Name: "a", Size: -5, MIMEType: "text/plain", Meta: mcp.Meta{"k": 1}})
	if reason != "" || it.resource.Size != 0 || it.resource.Meta != nil || it.key != "file:///a" {
		t.Errorf("checkResource = %+v, %q", it.resource, reason)
	}
	for name, r := range map[string]*mcp.Resource{
		dropURI:         {URI: "a b"},
		dropTitle:       {URI: "file:///a", Name: strings.Repeat("n", MaxTitleSize+1)},
		dropDescription: {URI: "file:///a", Description: strings.Repeat("d", MaxDescriptionSize+1)},
		dropMIMEType:    {URI: "file:///a", MIMEType: "text plain"},
	} {
		if _, reason := checkResource(r); reason != name {
			t.Errorf("checkResource(%+v) = %q, want %q", r, reason, name)
		}
	}
	for name, rt := range map[string]*mcp.ResourceTemplate{
		"":              {URITemplate: "file:///{path}", Name: "files"},
		dropURI:         {URITemplate: "{path}"},
		dropTitle:       {URITemplate: "file:///{p}", Title: strings.Repeat("t", MaxTitleSize+1)},
		dropDescription: {URITemplate: "file:///{p}", Description: strings.Repeat("d", MaxDescriptionSize+1)},
		dropMIMEType:    {URITemplate: "file:///{p}", MIMEType: "\x01"},
	} {
		if _, reason := checkTemplate(rt); reason != name {
			t.Errorf("checkTemplate(%+v) = %q, want %q", rt, reason, name)
		}
	}
	l := newListing(kindTemplates)
	l.addTemplates([]*mcp.ResourceTemplate{nil, {URITemplate: "file:///{p}"}, {URITemplate: "file:///{p}"}, {URITemplate: "bad"}})
	if len(l.items) != 1 || l.drops[dropDuplicate] != 1 || l.drops[dropURI] != 1 {
		t.Errorf("listing = %d items, drops %v", len(l.items), l.drops)
	}
	if w := l.warnings(); len(w) != 2 || !strings.Contains(w[0], "resource templates") {
		t.Errorf("warnings = %q", w)
	}
	for _, p := range []*mcp.Prompt{
		{Name: "p", Arguments: []*mcp.PromptArgument{{Name: "a"}, {Name: "a"}}},
		{Name: "p", Arguments: []*mcp.PromptArgument{{Name: ""}}},
		{Name: "p", Arguments: []*mcp.PromptArgument{nil}},
		{Name: "p", Arguments: []*mcp.PromptArgument{{Name: "a\nb"}}},
		{Name: "p", Arguments: make([]*mcp.PromptArgument, MaxPromptArguments+1)},
	} {
		if _, reason := checkPrompt(p); reason != dropArguments {
			t.Errorf("checkPrompt(%+v) = %q", p, reason)
		}
	}
}

// TestSessionUpstreamFeatures lists and uses the prompts and resources
// of a go-sdk server through a SessionUpstream.
func TestSessionUpstreamFeatures(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, nil)
	s.AddPrompt(&mcp.Prompt{Name: "greet", Arguments: []*mcp.PromptArgument{{Name: "who"}}},
		func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.TextContent{Text: "hello " + req.Params.Arguments["who"]}},
			}}, nil
		})
	s.AddResource(&mcp.Resource{URI: "note://one", Name: "one"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "first"}}}, nil
		})
	s.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "note://n/{id}", Name: "notes"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "templated"}}}, nil
		})
	u := NewSessionUpstream(func(ctx context.Context) (mcp.Transport, error) {
		ct, st := mcp.NewInMemoryTransports()
		if _, err := s.Connect(ctx, st, nil); err != nil {
			return nil, err
		}
		return ct, nil
	})
	defer u.Close()

	// The server has no tools.
	if r, err := u.ListTools(ctx, ""); err != nil || len(r.Tools) != 0 {
		t.Errorf("tools = %+v, %v", r, err)
	}
	ps, err := u.ListPrompts(ctx, "")
	if err != nil || len(ps.Prompts) != 1 || ps.Prompts[0].Name != "greet" {
		t.Fatalf("prompts = %+v, %v", ps, err)
	}
	pr, err := u.GetPrompt(ctx, &mcp.GetPromptParams{Name: "greet", Arguments: map[string]string{"who": "you"}})
	if err != nil || pr.Messages[0].Content.(*mcp.TextContent).Text != "hello you" {
		t.Fatalf("prompt = %+v, %v", pr, err)
	}
	rs, err := u.ListResources(ctx, "")
	if err != nil || len(rs.Resources) != 1 || rs.Resources[0].URI != "note://one" {
		t.Fatalf("resources = %+v, %v", rs, err)
	}
	ts, err := u.ListResourceTemplates(ctx, "")
	if err != nil || len(ts.ResourceTemplates) != 1 || ts.ResourceTemplates[0].URITemplate != "note://n/{id}" {
		t.Fatalf("templates = %+v, %v", ts, err)
	}
	for uri, want := range map[string]string{"note://one": "first", "note://n/7": "templated"} {
		rr, err := u.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil || len(rr.Contents) != 1 || rr.Contents[0].Text != want {
			t.Errorf("read %s = %+v, %v", uri, rr, err)
		}
	}
}
