package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// labelKeyPattern is the key pattern of api/openapi.yaml.
var labelKeyPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9._/-]{0,126}[a-z0-9])?$`)

func TestCheckLabels(t *testing.T) {
	many := func(n int) map[string]string {
		m := map[string]string{}
		for i := range n {
			m[fmt.Sprintf("k%02d", i)] = "v"
		}
		return m
	}
	for name, labels := range map[string]map[string]string{
		"none":          nil,
		"empty":         {},
		"env labels":    {"io.sandpit.env.file": "/home/me/proj/sandpit.yaml", "io.sandpit.env.key": "web"},
		"one character": {"a": "1", "7": "x"},
		"longest key":   {strings.Repeat("a", MaxLabelKey): "x"},
		"all key chars": {"a.b_c/d-e0": "x"},
		"empty value":   {"team": ""},
		"longest value": {"v": strings.Repeat("x", MaxLabelValue)},
		"unicode value": {"owner": "Zoë Ünal — café ☕"},
		"space value":   {"note": "two words, and punctuation!"},
		"most labels":   many(MaxLabels),
	} {
		if err := CheckLabels(labels); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, tc := range map[string]struct {
		labels map[string]string
		want   string
	}{
		"too many":         {many(MaxLabels + 1), "too many labels: 33"},
		"empty key":        {map[string]string{"": "x"}, `bad label key ""`},
		"upper case":       {map[string]string{"Team": "x"}, `bad label key "Team"`},
		"starts with dot":  {map[string]string{".team": "x"}, "bad label key"},
		"ends with hyphen": {map[string]string{"team-": "x"}, "bad label key"},
		"ends with slash":  {map[string]string{"io.sandpit/": "x"}, "bad label key"},
		"space in key":     {map[string]string{"my team": "x"}, "bad label key"},
		"equals in key":    {map[string]string{"a=b": "x"}, "bad label key"},
		"control in key":   {map[string]string{"a\x1bb": "x"}, `bad label key "a b"`},
		"key too long":     {map[string]string{strings.Repeat("a", MaxLabelKey+1): "x"}, "bad label key"},
		"non-ASCII key":    {map[string]string{"café": "x"}, "bad label key"},
		"value too long":   {map[string]string{"v": strings.Repeat("x", MaxLabelValue+1)}, "the value of the label v is longer than 512 bytes"},
		"line break":       {map[string]string{"v": "a\nb"}, "the value of the label v is not printable text"},
		"tab":              {map[string]string{"v": "a\tb"}, "not printable"},
		"NUL":              {map[string]string{"v": "a\x00b"}, "not printable"},
		"DEL":              {map[string]string{"v": "a\x7fb"}, "not printable"},
		"C1 control":       {map[string]string{"v": "a\u0085b"}, "not printable"},
		"bidi control":     {map[string]string{"v": "abc\u202edef"}, "not printable"},
		"zero width":       {map[string]string{"v": "a\u200bb"}, "not printable"},
		"no-break space":   {map[string]string{"v": "a\u00a0b"}, "not printable"},
		"bad UTF-8":        {map[string]string{"v": "a\xffb"}, "not printable"},
	} {
		err := CheckLabels(tc.labels)
		e := wantCode(t, err, CodeInvalid)
		if !strings.Contains(e.Message, tc.want) {
			t.Errorf("%s: message %q, want %q", name, e.Message, tc.want)
		}
		// The error never holds a value.
		for _, v := range tc.labels {
			if len(v) > 2 && strings.Contains(e.Message+e.Hint, v) {
				t.Errorf("%s: the error %q holds the value %q", name, e.Message, v)
			}
		}
	}

	// The first bad key in sort order gives the error.
	e := wantCode(t, CheckLabels(map[string]string{"zz-": "x", "B": "y", "ok": "z"}), CodeInvalid)
	if !strings.Contains(e.Message, `"B"`) {
		t.Errorf("message %q, want the key B", e.Message)
	}
}

func TestValidLabelKeyMatchesPattern(t *testing.T) {
	for _, k := range []string{
		"", "a", "A", "0", "-", ".", "ab", "a-", "-a", "a.b", "a..b", "a//b", "a_b", "a b",
		strings.Repeat("a", 127), strings.Repeat("a", 128), strings.Repeat("a", 129),
		"io.sandpit.env.file", "example.com/team", "a\x00b", "é", "aé", "a\nb",
	} {
		if got, want := validLabelKey(k), labelKeyPattern.MatchString(k); got != want {
			t.Errorf("validLabelKey(%q) = %v, the API pattern says %v", k, got, want)
		}
	}
}

// FuzzLabelKey checks that validLabelKey accepts the same keys as the
// pattern of api/openapi.yaml, and that CheckLabels never panics.
func FuzzLabelKey(f *testing.F) {
	for _, s := range []string{"a", "io.sandpit.env.key", "A", "-a", "a-", "a/b", strings.Repeat("z", 128), "é", "a\x00"} {
		f.Add(s, "value")
	}
	f.Fuzz(func(t *testing.T, k, v string) {
		if got, want := validLabelKey(k), labelKeyPattern.MatchString(k); got != want {
			t.Fatalf("validLabelKey(%q) = %v, the API pattern says %v", k, got, want)
		}
		err := CheckLabels(map[string]string{k: v})
		if err == nil && (!labelKeyPattern.MatchString(k) || len(v) > MaxLabelValue) {
			t.Fatalf("CheckLabels accepted the key %q and a value of %d bytes", k, len(v))
		}
	})
}

func TestCreateLabels(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	labels := map[string]string{"io.sandpit.env.file": "/home/me/proj/sandpit.yaml", "io.sandpit.env.key": "web"}
	req := CreateRequest{Agent: "shell", Name: "web", Labels: labels}
	op, err := te.m.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// The manager keeps a copy of the labels of the request.
	labels["io.sandpit.env.key"] = "changed"
	o := te.mustOp(op, nil)
	want := map[string]string{"io.sandpit.env.file": "/home/me/proj/sandpit.yaml", "io.sandpit.env.key": "web"}
	if o.Sandbox == nil || !maps.Equal(o.Sandbox.Labels, want) {
		t.Fatalf("operation sandbox labels %v, want %v", o.Sandbox, want)
	}
	sb := te.get("web")
	if !maps.Equal(sb.Labels, want) {
		t.Fatalf("labels %v, want %v", sb.Labels, want)
	}
	// A copy from Get does not change the sandbox.
	sb.Labels["io.sandpit.env.key"] = "other"
	if got, _ := te.m.Lookup("web"); !maps.Equal(got.Labels, want) {
		t.Errorf("Lookup labels %v after a change of a copy, want %v", got.Labels, want)
	}

	// The state file keeps the labels, and a new manager reads them.
	data, err := os.ReadFile(filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Sandbox struct {
			Labels map[string]string `json:"labels"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal(data, &f); err != nil || !maps.Equal(f.Sandbox.Labels, want) {
		t.Fatalf("state file labels %v (%v), want %v", f.Sandbox.Labels, err, want)
	}
	te.reopen()
	if got := te.get("web"); !maps.Equal(got.Labels, want) {
		t.Errorf("labels after a reopen %v, want %v", got.Labels, want)
	}

	// The same name with no labels or the same labels uses the sandbox.
	for _, l := range []map[string]string{nil, {}, want} {
		o := te.mustOp(te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "web", Labels: l}))
		if o.Sandbox == nil || o.Sandbox.ID != sb.ID || !maps.Equal(o.Sandbox.Labels, want) {
			t.Errorf("create again with labels %v: %+v", l, o.Sandbox)
		}
	}
	// Other labels give a conflict, and the labels do not change.
	for _, l := range []map[string]string{
		{"io.sandpit.env.key": "web"},
		{"io.sandpit.env.file": "/home/me/proj/sandpit.yaml", "io.sandpit.env.key": "db"},
		{"io.sandpit.env.file": "/home/me/proj/sandpit.yaml", "io.sandpit.env.key": "web", "team": "a"},
	} {
		_, err := te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "web", Labels: l})
		e := wantCode(t, err, CodeConflict)
		if !strings.Contains(e.Message, "sandbox web exists with other labels") || !strings.Contains(e.Hint, "sandpit rm web") {
			t.Errorf("conflict %q, hint %q", e.Message, e.Hint)
		}
	}
	if got := te.get("web"); !maps.Equal(got.Labels, want) {
		t.Errorf("labels after the conflicts %v, want %v", got.Labels, want)
	}

	// The same rule for the sandbox of the same workspace and agent.
	ws := workspaceDir(t, "proj")
	direct := te.create(CreateRequest{Agent: "shell", Workspace: ws, Labels: map[string]string{"team": "a"}, Start: false})
	again := te.mustOp(te.m.Create(ctx, CreateRequest{Agent: "shell", Workspace: ws}))
	if again.Sandbox == nil || again.Sandbox.ID != direct.ID {
		t.Errorf("create again for the workspace: %+v, want %s", again.Sandbox, direct.ID)
	}
	_, err = te.m.Create(ctx, CreateRequest{Agent: "shell", Workspace: ws, Labels: map[string]string{"team": "b"}})
	wantCode(t, err, CodeConflict)

	// Bad labels make no sandbox.
	before := len(te.m.List(ctx, ListFilter{}))
	_, err = te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "bad", Labels: map[string]string{"Bad Key": "x"}})
	wantCode(t, err, CodeInvalid)
	if after := len(te.m.List(ctx, ListFilter{})); after != before {
		t.Errorf("a create with bad labels made a sandbox: %d, then %d", before, after)
	}
}

func TestListLabels(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	const file = "/home/me/proj/sandpit.yaml"
	te.create(CreateRequest{Agent: "shell", Name: "web", Labels: map[string]string{"io.sandpit.env.file": file, "io.sandpit.env.key": "web"}})
	te.create(CreateRequest{Agent: "shell", Name: "db", Labels: map[string]string{"io.sandpit.env.file": file, "io.sandpit.env.key": "db"}})
	te.create(CreateRequest{Agent: "claude", Name: "other", Labels: map[string]string{"io.sandpit.env.file": "/srv/sandpit.yaml", "io.sandpit.env.key": "web", "empty": ""}})
	te.create(CreateRequest{Agent: "shell", Name: "plain"})

	names := func(f ListFilter) []string {
		var out []string
		for _, sb := range te.m.List(ctx, f) {
			out = append(out, sb.Name)
		}
		return out
	}
	for _, tc := range []struct {
		f    ListFilter
		want []string
	}{
		{ListFilter{}, []string{"db", "other", "plain", "web"}},
		{ListFilter{Labels: map[string]string{}}, []string{"db", "other", "plain", "web"}},
		{ListFilter{Labels: map[string]string{"io.sandpit.env.file": file}}, []string{"db", "web"}},
		{ListFilter{Labels: map[string]string{"io.sandpit.env.file": file, "io.sandpit.env.key": "db"}}, []string{"db"}},
		{ListFilter{Labels: map[string]string{"io.sandpit.env.key": "web"}}, []string{"other", "web"}},
		{ListFilter{Labels: map[string]string{"io.sandpit.env.key": "web"}, Agent: "shell"}, []string{"web"}},
		{ListFilter{Labels: map[string]string{"empty": ""}}, []string{"other"}},
		{ListFilter{Labels: map[string]string{"io.sandpit.env.key": ""}}, nil},
		{ListFilter{Labels: map[string]string{"io.sandpit.env.key": "WEB"}}, nil},
		{ListFilter{Labels: map[string]string{"nosuch": "x"}}, nil},
	} {
		if got := names(tc.f); !slices.Equal(got, tc.want) {
			t.Errorf("List(%+v) = %v, want %v", tc.f, got, tc.want)
		}
	}
}

func TestParseStateLabels(t *testing.T) {
	ag := agentState{Command: []string{"claude"}}
	s := validStateSandbox()
	s.Labels = map[string]string{"io.sandpit.env.key": "web"}
	data, err := encodeState(s, ag)
	if err != nil {
		t.Fatal(err)
	}
	sb, _, err := parseState(data, s.ID)
	if err != nil || !maps.Equal(sb.Labels, s.Labels) {
		t.Fatalf("parseState labels %v, %v", sb, err)
	}
	// An empty map in the file gives no labels.
	s.Labels = map[string]string{}
	data, _ = encodeState(s, ag)
	if sb, _, err := parseState(data, s.ID); err != nil || sb.Labels != nil {
		t.Errorf("empty labels: %v, %v", sb.Labels, err)
	}
	for name, labels := range map[string]map[string]string{
		"bad key":   {"Bad": "x"},
		"bad value": {"ok": "a\nb"},
		"too many": func() map[string]string {
			m := map[string]string{}
			for i := range MaxLabels + 1 {
				m[fmt.Sprintf("k%d", i)] = "v"
			}
			return m
		}(),
	} {
		s := validStateSandbox()
		s.Labels = labels
		data, err := encodeState(s, ag)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := parseState(data, s.ID); err == nil || !strings.Contains(err.Error(), "the labels are not valid") {
			t.Errorf("%s: parseState gave %v", name, err)
		}
	}
}
