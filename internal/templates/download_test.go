package templates

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
)

// byteLog records the byte reports of a pull.
type byteLog struct {
	mu   sync.Mutex
	list [][2]int64
	some chan struct{}
}

func newByteLog() *byteLog { return &byteLog{some: make(chan struct{}, 1000)} }

func (l *byteLog) add(done, total int64) {
	l.mu.Lock()
	l.list = append(l.list, [2]int64{done, total})
	l.mu.Unlock()
	l.some <- struct{}{}
}

func (l *byteLog) all() [][2]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([][2]int64(nil), l.list...)
}

// check checks the reports: the total does not change, the bytes grow to
// the total, and the last report is 0, 0.
func (l *byteLog) check(t *testing.T, total int64) {
	t.Helper()
	list := l.all()
	if len(list) < 2 {
		t.Fatalf("reports %v", list)
	}
	if last := list[len(list)-1]; last != [2]int64{} {
		t.Errorf("the last report is %v, want 0, 0", last)
	}
	prev := int64(-1)
	for _, r := range list[:len(list)-1] {
		if r[1] != total || r[0] < prev || r[0] > total {
			t.Errorf("report %v after %d bytes, want a total of %d: %v", r, prev, total, list)
		}
		prev = r[0]
	}
	if prev != total {
		t.Errorf("the reports end at %d of %d bytes: %v", prev, total, list)
	}
}

// slowBlobs is a registry that sends the first half of each layer, and the
// other half when release closes.
func slowBlobs(t *testing.T, release <-chan struct{}) (host string, slow func(digest string)) {
	t.Helper()
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	var mu sync.Mutex
	slowed := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, digest, ok := strings.Cut(r.URL.Path, "/blobs/")
		mu.Lock()
		ok = ok && r.Method == http.MethodGet && slowed[digest]
		mu.Unlock()
		if !ok {
			reg.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		reg.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body[:len(body)/2])
		_ = http.NewResponseController(w).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(body[len(body)/2:])
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), func(digest string) {
		mu.Lock()
		slowed[digest] = true
		mu.Unlock()
	}
}

// A pull reports the bytes of the layers. A caller that joins the pull gets
// the last bytes at once, and then the same reports.
func TestPullBytes(t *testing.T) {
	s, _, _ := openStore(t)
	release := make(chan struct{})
	host, slow := slowBlobs(t, release)
	ref := host + "/test/img:1"
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"a": strings.Repeat("sandpit", 500)}, map[string]string{"b": "2"})
	push(t, ref, img)
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, l := range mf.Layers {
		total += l.Size
	}
	slow(mf.Layers[0].Digest.String())

	logs := []*byteLog{newByteLog(), newByteLog()}
	errc := make(chan error, 2)
	pull := func(l *byteLog) {
		_, err := s.PullWith(context.Background(), ref, PullOptions{Bytes: l.add}, nil)
		errc <- err
	}
	next := func(l *byteLog) {
		t.Helper()
		select {
		case <-l.some:
		case <-time.After(20 * time.Second):
			t.Fatalf("no report of the bytes: %v", l.all())
		}
	}
	go pull(logs[0])
	next(logs[0])
	go pull(logs[1])
	next(logs[1])
	if r := logs[1].all()[0]; r[1] != total {
		t.Errorf("the first report of the second caller is %v, want a total of %d", r, total)
	}
	close(release)
	for range 2 {
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range logs {
		l.check(t, total)
	}

	// The layers are in the store: there is nothing to download.
	l := newByteLog()
	if _, err := s.PullWith(context.Background(), ref, PullOptions{Bytes: l.add}, nil); err != nil {
		t.Fatal(err)
	}
	if list := l.all(); len(list) != 0 {
		t.Errorf("reports of an image that is up to date: %v", list)
	}

	// A new image with an old layer: only the new layer counts.
	img2 := testImage(t, runtime.GOARCH, map[string]string{"v": "2"}, map[string]string{"b": "2"}, map[string]string{"c": "3"})
	push(t, ref, img2)
	mf2, err := img2.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	l = newByteLog()
	if _, err := s.PullWith(context.Background(), ref, PullOptions{Bytes: l.add}, nil); err != nil {
		t.Fatal(err)
	}
	l.check(t, mf2.Layers[1].Size)
}

// The count never goes over the total, and a report comes at most one time
// in each tick, except the last one.
func TestDownloadCount(t *testing.T) {
	var list [][2]int64
	d := &download{total: 100, report: func(done, total int64) { list = append(list, [2]int64{done, total}) }}
	for range 5 {
		d.add(10)
	}
	d.add(0)
	d.add(-3)
	if len(list) != 1 || list[0] != [2]int64{10, 100} {
		t.Fatalf("reports %v, want one report", list)
	}
	d.add(1000)
	d.add(1000)
	if len(list) != 2 || list[1] != [2]int64{100, 100} {
		t.Fatalf("reports %v, want the total one time", list)
	}
}
