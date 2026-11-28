package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestValidateUpstreamProxy(t *testing.T) {
	for _, ok := range []string{"", "http://proxy.corp:3128", "https://proxy.corp", "HTTP://user:pw@proxy.corp:8080"} {
		s := Defaults()
		s.Network.UpstreamProxy = ok
		if err := s.Validate(); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"proxy.corp:3128", "ftp://nope", "socks5://proxy.corp:1080", "socks5h://proxy.corp:1080", "http://", "://x", "http://user:secret@:3128"} {
		s := Defaults()
		s.Network.UpstreamProxy = bad
		err := s.Validate()
		if err == nil {
			t.Errorf("%q: no error", bad)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: the error shows the password: %v", bad, err)
		}
	}
}

// A reload with a bad upstream_proxy keeps the old settings, as a start
// refuses them.
func TestReloadKeepsOldSettingsForBadProxy(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("network:\n  upstream_proxy: http://proxy.example.com:3128\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"proxy.corp:3128", "ftp://nope", "socks5://proxy.corp:1080"} {
		if err := os.WriteFile(p, []byte("network:\n  upstream_proxy: "+bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := l.Reload()
		var fe *FileError
		if err == nil || !errors.As(err, &fe) {
			t.Errorf("%q: reload error %v, want a *FileError", bad, err)
		}
		if got := l.Get().Network.UpstreamProxy; got != "http://proxy.example.com:3128" {
			t.Errorf("%q: the proxy is now %q", bad, got)
		}
		if _, err := Load(p); err == nil {
			t.Errorf("%q: Load has no error", bad)
		}
	}
}

// SetApprovals keeps the comments of a file with no keys, and accepts an
// empty document, which Load accepts too.
func TestSetApprovalsEmptyFiles(t *testing.T) {
	for _, tc := range []struct {
		in       string
		comments []string
	}{
		{"", nil},
		{"  \n", nil},
		{"# c\n", []string{"# c"}},
		{"# Sandpit settings\n# backend: auto\n#   cpus: 2", []string{"# Sandpit settings", "# backend: auto", "#   cpus: 2"}},
		{"---\n", nil},
		{"~\n", nil},
		{"# c\n---\n", []string{"# c"}},
		{"# hello\nnull\n", []string{"# hello"}},
		{"--- # x\n", []string{"# x"}},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err != nil {
			t.Fatalf("%q: Load: %v", tc.in, err)
		}
		l, err := NewLive(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.SetApprovals(true, 45*time.Second); err != nil {
			t.Errorf("%q: SetApprovals: %v", tc.in, err)
			continue
		}
		if got := l.Get().Approvals; !got.Enabled || got.Timeout.D() != 45*time.Second {
			t.Errorf("%q: approvals %+v", tc.in, got)
		}
		data, _ := os.ReadFile(p)
		for _, c := range tc.comments {
			if !strings.Contains(string(data), c) {
				t.Errorf("%q: comment %q lost:\n%s", tc.in, c, data)
			}
		}
		s, err := Load(p)
		if err != nil || !s.Approvals.Enabled || s.Approvals.Timeout.D() != 45*time.Second {
			t.Errorf("%q: the file has %+v, %v:\n%s", tc.in, s.Approvals, err, data)
		}
	}
}

// SetApprovals does not change a file with an error, and the error is a
// *FileError (the API answers conflict, not internal).
func TestSetApprovalsBadFile(t *testing.T) {
	for _, in := range []string{"- a\n", "just text\n", "backend: openvmm\n", "approvals: [\n"} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		l := &Live{path: p, cur: Defaults()}
		err := l.SetApprovals(true, time.Minute)
		var fe *FileError
		if !errors.As(err, &fe) {
			t.Errorf("%q: error %v, want a *FileError", in, err)
		}
		if data, _ := os.ReadFile(p); string(data) != in {
			t.Errorf("%q: the file changed to %q", in, data)
		}
		if l.Get().Approvals.Enabled {
			t.Errorf("%q: the settings in memory changed", in)
		}
	}
}

// A reload at the same time as SetApprovals never puts back the settings
// of the file before SetApprovals.
func TestReloadAndSetApprovalsRace(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("approvals:\n  enabled: false\n  timeout: 30s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		enabled := i%2 == 0
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := l.Reload(); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := l.SetApprovals(enabled, time.Duration(30+i%2)*time.Second); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		file, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.Get().Approvals; got != file.Approvals {
			t.Fatalf("round %d: memory has %+v, the file has %+v", i, got, file.Approvals)
		}
	}
}
