package audit

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// denied returns the record of a denied connection.
func denied(sandbox, host string) Record {
	return Record{Sandbox: sandbox, Host: host, Port: 443, PathType: PathForward, Decision: "deny", RuleID: "preset:default-deny",
		Kind: KindNetwork, Reason: "No rule allows " + host + ":443."}
}

// all returns all records of the log. It does not write the open summaries.
func all(t *testing.T, l *Log) []Record {
	t.Helper()
	for _, lim := range l.impl.pendingLimiters() {
		lim.mu.Lock()
		lim.queried = time.Now()
		lim.mu.Unlock()
	}
	recs, err := l.Query(Query{Limit: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// counted returns the number of events that the records stand for.
func counted(recs []Record) int {
	n := 0
	for _, r := range recs {
		n += max(r.Count, 1)
	}
	return n
}

// TestLimiterRepeats checks that a loop of the same denied connection gives
// the first records in full, and then one summary with the count.
func TestLimiterRepeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := openTest(t, Options{})
		lim := NewLimiter(l, DefaultLimits(), func(string, int) { t.Error("the rate limit applied") })
		// One connection each second, and one to another destination.
		for range 40 {
			lim.Write(denied("box", "a.example"))
			time.Sleep(time.Second)
		}
		lim.Write(denied("box", "b.example"))
		recs := all(t, l)
		if len(recs) != 11 || recs[10].Host != "b.example" {
			t.Fatalf("%d records in the window, want 10 and one for the other host", len(recs))
		}
		time.Sleep(20 * time.Second)
		synctest.Wait()
		recs = all(t, l)
		sum := recs[len(recs)-1]
		if len(recs) != 12 || sum.Count != 30 || sum.Host != "a.example" || sum.Port != 443 || sum.Decision != "deny" ||
			sum.RuleID != "preset:default-deny" || sum.Reason != "30 more records like this in the last 50s. No rule allows a.example:443." {
			t.Fatalf("%d records, summary %+v", len(recs), sum)
		}
		// The next window starts again with full records.
		lim.Write(denied("box", "a.example"))
		if recs = all(t, l); recs[len(recs)-1].Count != 0 {
			t.Errorf("record %+v, want a full record", recs[len(recs)-1])
		}
		if len(l.impl.pendingLimiters()) != 0 {
			t.Error("the log keeps a limiter with no work")
		}
	})
}

// TestLimiterKeys checks which records are the same for the limiter.
func TestLimiterKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := openTest(t, Options{})
		lim := NewLimiter(l, Limits{Repeats: 1, Window: time.Minute, Rate: 1, Burst: 100}, nil)
		base := denied("box", "a.example")
		same := base
		same.Path, same.Method = "/other", "POST"
		port, rule, noHost := base, base, base
		port.Port, rule.RuleID, noHost.Host, noHost.IP = 80, "r-1", "", "203.0.113.7"
		cached := Record{Sandbox: "box", Host: "ghcr.io", PathType: PathMirror, Decision: "allow", RuleID: "builtin:mirror", Path: "/v2/a"}
		cached2 := cached
		cached2.Path = "/v2/b"
		for _, r := range []Record{base, same, port, rule, noHost, cached, cached2} {
			lim.Write(r)
		}
		if recs := all(t, l); len(recs) != 6 {
			t.Errorf("%d records, want 6: only the second one is the same as the first one", len(recs))
		}
		lim.Flush()
		recs := all(t, l)
		if sum := recs[len(recs)-1]; len(recs) != 7 || sum.Count != 1 || sum.Path != "/other" || !strings.HasPrefix(sum.Reason, "1 more record like this in the last 1s. ") {
			t.Errorf("summary %+v", sum)
		}
	})
}

// TestLimiterRate checks the records over the rate: one summary for each
// kind, and no record without a count.
func TestLimiterRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := openTest(t, Options{})
		over := 0
		lim := NewLimiter(l, Limits{Repeats: 10, Window: time.Minute, Rate: 1, Burst: 50}, func(sandbox string, n int) {
			if sandbox != "box" {
				t.Errorf("sandbox %q", sandbox)
			}
			over += n
		})
		const hosts, dns = 1000, 200
		for i := range hosts {
			lim.Write(denied("box", fmt.Sprintf("h%d.example", i)))
		}
		for i := range dns {
			r := denied("box", fmt.Sprintf("n%d.example", i))
			r.PathType, r.Port = PathDNS, 53
			lim.Write(r)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		recs := all(t, l)
		if n := counted(recs); n != hosts+dns {
			t.Errorf("the records stand for %d connections and queries, want %d", n, hosts+dns)
		}
		var sums []Record
		for _, r := range recs {
			if r.Count > 0 {
				sums = append(sums, r)
			}
		}
		if len(sums) != 2 || len(recs) > 52 {
			t.Fatalf("%d records with %d summaries", len(recs), len(sums))
		}
		for i, want := range []Record{{PathType: PathDNS, Count: dns}, {PathType: PathForward, Count: hosts - 50}} {
			s := sums[i]
			if s.PathType != want.PathType || s.Count != want.Count || s.Host != ManyHosts || s.Port != 0 || s.Decision != "deny" ||
				s.RuleID != "preset:default-deny" || !strings.Contains(s.Reason, "more than one destination. The last one was for ") {
				t.Errorf("summary %d: %+v", i, s)
			}
		}
		if over != hosts+dns-50 {
			t.Errorf("%d records over the rate, want %d", over, hosts+dns-50)
		}

		// The number of the kinds has a limit too.
		for i := range 100 {
			r := denied("box", "a.example")
			r.RuleID, r.Port = fmt.Sprintf("r-%d", i), uint16(i+1)
			lim.Write(r)
		}
		before := len(recs)
		lim.Flush()
		if recs = all(t, l); counted(recs) != hosts+dns+100 || len(recs)-before > 60+maxKinds+1 {
			t.Errorf("%d records for %d connections", len(recs)-before, counted(recs))
		}
	})
}

// TestLimiterQuery checks that a query and the end of the log get the counts
// that the limiter holds.
func TestLimiterQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "audit.jsonl")
		l := openTest(t, Options{Path: path})
		lim := NewLimiter(l, DefaultLimits(), nil)
		burst := func(n int) {
			for range n {
				lim.Write(denied("box", "a.example"))
			}
		}
		query := func(want, records int) {
			t.Helper()
			recs, err := l.Query(Query{})
			if err != nil {
				t.Fatal(err)
			}
			if counted(recs) != want || len(recs) != records {
				t.Errorf("%d records for %d connections, want %d for %d", len(recs), counted(recs), records, want)
			}
		}
		burst(30)
		query(30, 11)
		// A program that queries again and again does not make many
		// summaries.
		burst(5)
		query(30, 11)
		time.Sleep(queryFlushGap)
		query(35, 12)
		burst(7)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		l = openTest(t, Options{Path: path})
		query(42, 13)
	})
}

// TestLimiterFlood checks that a sandbox that makes denied records all the
// time does not push the records of another sandbox out of the log.
func TestLimiterFlood(t *testing.T) {
	const hours, perSecond = 24, 10
	// Each of these characters has 6 bytes in the file.
	long := "/" + strings.Repeat("<", maxPath)
	for _, c := range []struct {
		name string
		rec  func(i int) Record
	}{
		{"many hosts", func(i int) Record { return denied("flood", fmt.Sprintf("h%d.example", i)) }},
		{"long paths", func(i int) Record {
			r := denied("flood", fmt.Sprintf("h%d.example", i))
			r.Method, r.Path = "GET", long
			return r
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := openTest(t, Options{})
				other := NewLimiter(l, DefaultLimits(), nil)
				for i := range 20 {
					other.Write(denied("quiet", fmt.Sprintf("q%d.example", i)))
				}
				l.Write(Record{Sandbox: "quiet", Host: "allowed.example", Port: 443, PathType: PathForward, Decision: "allow", RuleID: "r-1"})
				lim := NewLimiter(l, DefaultLimits(), nil)
				for i := range hours * 3600 {
					for j := range perSecond {
						lim.Write(c.rec(perSecond*i + j))
					}
					time.Sleep(time.Second)
				}
				lim.Flush()
				recs, err := l.Query(Query{Sandbox: "quiet"})
				if err != nil {
					t.Fatal(err)
				}
				if len(recs) != 21 {
					t.Errorf("the log has %d of the 21 records of the other sandbox after %d hours", len(recs), hours)
				}
			})
		})
	}
}

// TestLimiterIdle checks when the owner can drop a limiter.
func TestLimiterIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := openTest(t, Options{})
		lim := NewLimiter(l, DefaultLimits(), nil)
		if !lim.Idle(time.Now()) {
			t.Error("a new limiter is not idle")
		}
		for range 11 {
			lim.Write(denied("box", "a.example"))
		}
		if lim.Idle(time.Now()) {
			t.Error("a limiter with a count is idle")
		}
		time.Sleep(2 * time.Minute)
		if !lim.Idle(time.Now()) {
			t.Error("the limiter is not idle after the window")
		}
	})
}
