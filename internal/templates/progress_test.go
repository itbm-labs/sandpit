package templates

import (
	"context"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// setProgressEvery changes the time between two status lines for a test.
func setProgressEvery(t *testing.T, d time.Duration) {
	t.Helper()
	old := progressEvery
	progressEvery = d
	t.Cleanup(func() { progressEvery = old })
}

// lineLog keeps the status lines of a run.
type lineLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *lineLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
}

func (l *lineLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// wait waits until a line from number from on has the text want, and
// returns the number of the next line.
func (l *lineLog) wait(t *testing.T, from int, want string) int {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		for i, s := range l.all() {
			if i >= from && strings.Contains(s, want) {
				return i + 1
			}
		}
	}
	t.Fatalf("no status line %q from line %d in %q", want, from, l.all())
	return 0
}

func TestByteProgress(t *testing.T) {
	setProgressEvery(t, time.Millisecond)
	var log lineLog
	d := &download{total: 4 << 20, report: func(int64, int64) {}}
	p := newByteProgress("downloading x", d, log.add)
	if _, err := io.Copy(io.Discard, d.reader(io.NopCloser(strings.NewReader(strings.Repeat("x", 1<<20))))); err != nil {
		t.Fatal(err)
	}
	log.wait(t, 0, "downloading x: 1.0 MiB of 4.0 MiB (25%)")
	// More bytes than the registry told.
	d.add(9 << 20)
	log.wait(t, 0, "downloading x: 4.0 MiB of 4.0 MiB (100%)")
	p.close()
	n := len(log.all())
	time.Sleep(10 * time.Millisecond)
	if got := log.all(); got[0] != "downloading x (4.0 MiB)" || len(got) != n {
		t.Errorf("%d lines after the end, the first is %q", len(got)-n, got[0])
	}
}

func TestJointProgress(t *testing.T) {
	setProgressEvery(t, time.Hour)
	var log lineLog
	j := jointProgress{emit: log.add}
	a, b := j.job(0), j.job(1)
	a("a 1")
	b("b 1")
	// Both jobs run, so their next lines come together.
	a("a 2")
	b("b 2")
	j.last = time.Time{}
	a("a 3")
	j.done(1, "b is ready")
	// Only one job runs, so each of its lines comes.
	a("a 4")
	a("a 5")
	j.done(0, "a is ready")
	want := []string{"a 1", "a 1; b 1", "a 3; b 2", "a 3", "a 4", "a 5", "a is ready"}
	if got := log.all(); !slices.Equal(got, want) {
		t.Errorf("lines %q, want %q", got, want)
	}
}

// TestDeriveProgress checks the status lines while the base image and the
// files of the agent download at the same time. The agent is ready first, and
// the user then sees the amount of the base image.
func TestDeriveProgress(t *testing.T) {
	setProgressEvery(t, 2*time.Millisecond)
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	img := testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "base"})
	push(t, baseRef, img)
	layer := mustManifest(t, img).Layers[0].Digest.String()
	block, agent := make(chan struct{}), make(chan struct{})
	unblock, ready := sync.OnceFunc(func() { close(block) }), sync.OnceFunc(func() { close(agent) })
	t.Cleanup(func() { unblock(); ready() })
	hook := func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/blobs/"+layer) {
			<-block
		}
	}
	reg.hook.Store(&hook)
	s, _, _ := openStore(t)
	o, _ := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
	var log lineLog
	write := o.Layer
	o.Layer = func(ctx context.Context, w io.Writer, progress func(string)) error {
		progress("downloading agent")
		<-agent
		return write(ctx, w, progress)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Derive(context.Background(), o, log.add)
		done <- err
	}()
	n := log.wait(t, 0, "downloading the base image: 0 B of ")
	n = log.wait(t, n, "; downloading agent")
	ready()
	for {
		// The agent is ready, and its line is gone.
		n = log.wait(t, n, "downloading the base image: 0 B of ")
		if !strings.Contains(log.all()[n-1], ";") {
			break
		}
	}
	for _, l := range log.all() {
		if strings.HasPrefix(l, "wrote") {
			t.Errorf("the line %q comes while the base image downloads", l)
		}
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	checkIdle(t, s)
}
