package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/review"
)

func TestFindShadows(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{
		".env", ".env.local", ".env.example", ".ENV.Sample", "env", "a.pem", "web/.env", "web/deep/b.PEM", "certs.d/x.pem",
		"node_modules/pkg/.env", ".git/.env", "web/.venv/cacert.pem", "vendor/x/c.pem", "hidden/.env", ".envs/prod/key",
	} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	links := os.Symlink("../.env", filepath.Join(dir, "web", ".env.link")) == nil && os.Symlink("web", filepath.Join(dir, "weblink")) == nil
	for _, tc := range []struct {
		patterns []string
		hidden   []string
		want     []string
	}{
		{[]string{".env*"}, []string{"hidden"}, []string{".env", ".env.local", ".envs/", "web/.env", "web/.env.link@"}},
		{[]string{"/.env*"}, nil, []string{".env", ".env.local", ".envs/"}},
		{[]string{"*.pem", ".env"}, []string{".env"}, []string{"a.pem", "certs.d/x.pem", "hidden/.env", "web/.env", "web/deep/b.PEM"}},
		{[]string{"/web/*.pem"}, nil, nil},
		{[]string{"/web/*/*.pem"}, nil, []string{"web/deep/b.PEM"}},
		{[]string{"certs*/"}, nil, []string{"certs.d/"}},
	} {
		var ps []review.Pattern
		for _, s := range tc.patterns {
			p, err := review.ParsePattern(s)
			if err != nil {
				t.Fatal(err)
			}
			ps = append(ps, p)
		}
		found, err := FindShadows(context.Background(), dir, ps, tc.hidden)
		if err != nil {
			t.Fatalf("%q: %v", tc.patterns, err)
		}
		var got []string
		for _, f := range found {
			got = append(got, f.Path+map[fs.FileMode]string{fs.ModeDir: "/", fs.ModeSymlink: "@"}[f.Type])
		}
		want := slices.DeleteFunc(tc.want, func(s string) bool { return !links && s[len(s)-1] == '@' })
		if !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", tc.patterns, got, want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := FindShadows(ctx, dir, nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}
