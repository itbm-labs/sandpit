package credentials

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// summaryLog holds the summaries that a limiter reported, from its timer or
// from Flush, with the host of the last misuse.
type summaryLog struct {
	mu    sync.Mutex
	list  []MisuseSummary
	hosts []string
}

func (l *summaryLog) add(s MisuseSummary, host string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, s)
	l.hosts = append(l.hosts, host)
}

func (l *summaryLog) all() ([]MisuseSummary, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.list), slices.Clone(l.hosts)
}

func TestMisuseLimiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l MisuseLimiter
		var log summaryLog
		misuse := func(service, host string) bool {
			return l.Allow(time.Now(), service, host, func(s MisuseSummary) { log.add(s, host) })
		}
		if !l.Idle(time.Now()) {
			t.Fatal("a new limiter is not idle")
		}
		for i := range misuseBurst {
			if !misuse("github", "a.example") {
				t.Fatalf("misuse %d is not reported in full", i)
			}
		}
		if l.Idle(time.Now()) {
			t.Fatal("the limiter is idle in its window")
		}
		time.Sleep(misuseWindow / 2)
		for i := range 500 {
			if misuse([]string{"github", "anthropic"}[i%2], fmt.Sprintf("h%d.example", i)) {
				t.Fatalf("misuse %d after the first ones is reported in full", i)
			}
		}
		if got, _ := log.all(); len(got) != 0 {
			t.Fatalf("summary before the end of the window: %+v", got)
		}
		time.Sleep(misuseWindow/2 + time.Second)
		synctest.Wait()
		got, hosts := log.all()
		if len(got) != 1 || got[0].Count != 500 || hosts[0] != "h499.example" {
			t.Fatalf("summaries %+v, hosts %v", got, hosts)
		}
		text := got[0].Text()
		for _, want := range []string{"blocked 500 more requests", "Services: github, anthropic.", "Hosts: h0.example, h1.example, h2.example and others."} {
			if !strings.Contains(text, want) {
				t.Errorf("text %q has no %q", text, want)
			}
		}
		// The next window reports again.
		if !misuse("github", "a.example") {
			t.Fatal("the next window does not report in full")
		}
		time.Sleep(misuseWindow)
		if !l.Idle(time.Now()) {
			t.Fatal("the limiter is not idle after its window")
		}
	})
}

// TestMisuseLimiterFlush checks that the end of a sandbox reports the count,
// one time only.
func TestMisuseLimiterFlush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l MisuseLimiter
		var log summaryLog
		for range misuseBurst + 1 {
			l.Allow(time.Now(), "github", "a.example", func(s MisuseSummary) { log.add(s, "a.example") })
		}
		l.Flush()
		l.Flush()
		got, _ := log.all()
		if len(got) != 1 || got[0].Count != 1 || !strings.Contains(got[0].Text(), "blocked 1 more request in") {
			t.Fatalf("summaries %+v", got)
		}
		time.Sleep(2 * misuseWindow)
		synctest.Wait()
		if got, _ = log.all(); len(got) != 1 {
			t.Fatalf("the timer reported again: %+v", got)
		}
	})
}
