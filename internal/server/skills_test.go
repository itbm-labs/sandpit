package server

import (
	"archive/tar"
	"bytes"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/skills"
)

func skillTar(t *testing.T, name string) *bytes.Buffer {
	t.Helper()
	text := "---\nname: " + name + "\ndescription: Test\nlicense: MIT\n---\n"
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: skills.Manifest, Size: int64(len(text)), Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &b
}

func TestSkillRoutes(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.Skills = skills.NewStore(filepath.Join(o.Paths.DataDir, "skills")) })
	add := func(q url.Values, contentType string) (int, string) {
		t.Helper()
		q.Set("source", "https://git.example.com/acme/skills")
		resp, b := h.do("POST", "/v1/skills?"+q.Encode(), skillTar(t, "pdf").Bytes(), "Content-Type", contentType)
		return resp.StatusCode, string(b)
	}
	const tarType = "application/x-tar"
	commit := strings.Repeat("ab", 20)
	if code, b := add(url.Values{"commit": {commit}, "agents": {"claude,codex"}}, tarType); code != http.StatusOK || !strings.Contains(b, `"license":"MIT"`) || !strings.Contains(b, commit) {
		t.Fatalf("add: HTTP %d %s", code, b)
	}
	for _, tc := range []struct {
		name, typ, want string
		q               url.Values
		code            int
	}{
		{"again", tarType, "--replace", url.Values{}, http.StatusConflict},
		{"type", "application/json", "tar stream", url.Values{}, http.StatusUnsupportedMediaType},
		{"agent", tarType, "reads no skills", url.Values{"agents": {"shell"}}, http.StatusBadRequest},
		{"name", tarType, "lower-case", url.Values{"name": {"A/B"}}, http.StatusBadRequest},
		{"workspace", tarType, "absolute", url.Values{"scope": {"project"}, "workspace": {"src"}}, http.StatusBadRequest},
		{"scope", tarType, "", url.Values{"scope": {"all"}}, http.StatusBadRequest},
		{"commit", tarType, "full commit", url.Values{"commit": {"abc"}}, http.StatusBadRequest},
	} {
		if code, b := add(tc.q, tc.typ); code != tc.code || !strings.Contains(b, tc.want) {
			t.Errorf("%s: HTTP %d %s", tc.name, code, b)
		}
	}
	if resp, b := h.do("GET", "/v1/skills", nil); resp.StatusCode != http.StatusOK || strings.Count(string(b), `"digest"`) != 1 {
		t.Errorf("list: HTTP %d %s", resp.StatusCode, b)
	}
	if resp, _ := h.do("DELETE", "/v1/skills/pdf", nil); resp.StatusCode != http.StatusNoContent {
		t.Errorf("remove: HTTP %d", resp.StatusCode)
	}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/skills/pdf", nil)
}
