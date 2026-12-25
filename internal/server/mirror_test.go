package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// seedMirror writes n blobs of size bytes into the cache layout of package
// mirror in dir, so that Open finds them. It returns the sum of the sizes.
func seedMirror(t *testing.T, dir string, n, size int) int64 {
	t.Helper()
	for _, d := range []string{"blobs/sha256", "meta"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var total int64
	for i := range n {
		data := []byte(strings.Repeat(fmt.Sprintf("%d", i%10), size))
		sum := sha256.Sum256(append(data, byte(i)))
		h := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(dir, "blobs", "sha256", h), data, 0o600); err != nil {
			t.Fatal(err)
		}
		meta := fmt.Sprintf(`{"media_type":"application/octet-stream","size":%d,"sources":[],"last_used":%q}`,
			size, time.Now().UTC().Format(time.RFC3339Nano))
		if err := os.WriteFile(filepath.Join(dir, "meta", h+".json"), []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
		total += int64(size)
	}
	return total
}

// openSeededMirror opens a mirror on a cache with n blobs of size bytes.
func openSeededMirror(t *testing.T, n, size int) (*mirror.Mirror, int64) {
	t.Helper()
	dir := t.TempDir()
	total := seedMirror(t, dir, n, size)
	m, err := mirror.Open(mirror.Options{Dir: dir, MaxBytes: func() int64 { return 1 << 30 }, Keychain: authn.NewMultiKeychain()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	if got := m.Usage(); got != total {
		t.Fatalf("the seeded cache has %d bytes, want %d", got, total)
	}
	return m, total
}

// The system information and the disk usage show the cache of the mirror,
// and DELETE /v1/system/mirror empties it.
func TestClearMirror(t *testing.T) {
	m, total := openSeededMirror(t, 3, 1000)
	h := newHarness(t, func(o *Options) { o.Mirror = m })
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "a", State: sandbox.StateStopped})

	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	want := api.MirrorInfo{Enabled: true, Url: netconf.MirrorURL, Bytes: total, MaxBytes: config.DefaultMirrorSize, HostCredentials: true}
	if info.Mirror == nil || *info.Mirror != want {
		t.Errorf("mirror %+v, want %+v", info.Mirror, want)
	}
	var du api.DiskUsage
	h.expect(http.StatusOK, "GET", "/v1/system/df", nil, &du)
	if du.MirrorBytes == nil || *du.MirrorBytes != total || du.TotalBytes != 5000+1000+total {
		t.Errorf("df %+v, want mirror_bytes %d in total_bytes", du, total)
	}

	var cl api.MirrorClear
	h.expect(http.StatusOK, "DELETE", "/v1/system/mirror", nil, &cl)
	if cl.FreedBytes != total {
		t.Errorf("freed %d bytes, want %d", cl.FreedBytes, total)
	}
	if m.Usage() != 0 {
		t.Errorf("the cache has %d bytes after the clear", m.Usage())
	}
	h.expect(http.StatusOK, "GET", "/v1/system/df", nil, &du)
	if du.MirrorBytes == nil || *du.MirrorBytes != 0 || du.TotalBytes != 6000 {
		t.Errorf("df after the clear %+v", du)
	}
	if !strings.Contains(h.logs.String(), `"msg":"registry mirror cleared"`) {
		t.Error("no log line for the clear")
	}

	// The SDK: a second clear frees nothing.
	c := serveLocal(t, h)
	freed, err := c.ClearMirror(context.Background())
	if err != nil || freed != 0 {
		t.Errorf("ClearMirror = %d, %v", freed, err)
	}

	// The settings apply at once.
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("mirror:\n  enabled: false\n  max_size: 0\n  host_credentials: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.live.Reload(); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	want = api.MirrorInfo{Url: netconf.MirrorURL}
	if info.Mirror == nil || *info.Mirror != want {
		t.Errorf("mirror after the settings change %+v, want %+v", info.Mirror, want)
	}
}

// With no mirror (its cache did not open), the system information and the
// disk usage have no mirror, and DELETE /v1/system/mirror answers 503. The
// fake daemon answers the same.
func TestClearMirrorNoMirror(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.Mirror != nil {
		t.Errorf("mirror %+v with no mirror", info.Mirror)
	}
	var du api.DiskUsage
	h.expect(http.StatusOK, "GET", "/v1/system/df", nil, &du)
	if du.MirrorBytes != nil || du.TotalBytes != 5000 {
		t.Errorf("df %+v with no mirror", du)
	}
	e := h.expectError(http.StatusServiceUnavailable, "unavailable", "DELETE", "/v1/system/mirror", nil)
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit daemon logs") {
		t.Errorf("error %+v has no hint", e)
	}

	fake := clienttest.New(t)
	fake.NoMirror = true
	fc, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, c := range []*client.Client{serveLocal(t, h), fc} {
		_, err := c.ClearMirror(ctx)
		var ce *client.Error
		if !errors.As(err, &ce) || ce.Status != http.StatusServiceUnavailable || ce.Code != client.CodeUnavailable {
			t.Errorf("client %d: error %#v, want a *client.Error with 503 and unavailable", i, err)
		}
		info, err := c.SystemInfo(ctx)
		if err != nil || info.Mirror != nil {
			t.Errorf("client %d: system info %v, %v", i, info, err)
		}
		du, err := c.DiskUsage(ctx)
		if err != nil || du.MirrorBytes != nil {
			t.Errorf("client %d: disk usage %v, %v", i, du, err)
		}
	}
}

// The fake daemon has a mirror: the system information and the disk usage
// show it, and a clear empties it, as in the daemon.
func TestClearMirrorFake(t *testing.T) {
	fake := clienttest.New(t)
	fake.MirrorBytes = 4096
	c, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	info, err := c.SystemInfo(ctx)
	if err != nil || info.Mirror == nil || info.Mirror.Bytes != 4096 || !info.Mirror.Enabled || info.Mirror.Url != netconf.MirrorURL {
		t.Fatalf("system info %+v, %v", info, err)
	}
	du, err := c.DiskUsage(ctx)
	if err != nil || du.MirrorBytes == nil || *du.MirrorBytes != 4096 || du.TotalBytes != du.TemplatesBytes+4096 {
		t.Fatalf("disk usage %+v, %v", du, err)
	}
	freed, err := c.ClearMirror(ctx)
	if err != nil || freed != 4096 {
		t.Fatalf("ClearMirror = %d, %v", freed, err)
	}
	if du, err = c.DiskUsage(ctx); err != nil || du.MirrorBytes == nil || *du.MirrorBytes != 0 {
		t.Errorf("disk usage after the clear %+v, %v", du, err)
	}
	if fake.MirrorClears() != 1 {
		t.Errorf("%d clears, want 1", fake.MirrorClears())
	}
}
