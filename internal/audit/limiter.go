package audit

import (
	"cmp"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sync"
	"time"
)

// ManyHosts is the host of a summary record that stands for records of more
// than one host.
const ManyHosts = "*"

// Limits are the limits of a Limiter.
type Limits struct {
	// Repeats is the number of records with the same destination, rule and
	// request that the limiter writes in full in each Window. One summary
	// record at the end of the window stands for the others. See also
	// destRepeats.
	Repeats int
	Window  time.Duration
	// Rate and Burst limit all records of the limiter. The limiter holds at
	// most Burst tokens, and gets Rate tokens each second. One token pays
	// for tokenBytes of the log file.
	Rate, Burst float64
	// Reserve is the number of tokens that the limiter keeps for the first
	// record of each destination and rule in a window. A summary can use half
	// of them, and the other records none. So a program that tries the same
	// destinations again and again does not hide a new destination.
	Reserve float64
}

// DefaultLimits returns the limits of the daemon. The log keeps two files of
// Options.MaxBytes for all sandboxes. With these limits, a sandbox needs more
// than one day to push the records of the other sandboxes out.
func DefaultLimits() Limits {
	return Limits{Repeats: 10, Window: time.Minute, Rate: 1, Burst: 500, Reserve: 100}
}

const (
	// destRepeats times Limits.Repeats is the number of denied records with
	// the same destination and rule, but with different requests, that the
	// limiter writes in full in a window. An allowed record has no such
	// limit: its path tells what the sandbox got, for example a layer from the
	// cache of the registry mirror.
	destRepeats = 2
	// tokenBytes is the size of a usual record.
	tokenBytes = 512
	// maxRepeats is the number of different records, and of different
	// destinations, that a limiter remembers in a window. For more of them,
	// only the rate counts.
	maxRepeats = 128
	// maxKinds is the number of summary records for the records over the
	// rate in a window. The other kinds share one record for each decision.
	maxKinds = 16
	// queryFlushGap is the shortest time between two flushes for a query,
	// so that a program that reads the log again and again does not make
	// many summary records.
	queryFlushGap = 5 * time.Second
)

// Writer takes records. *Log satisfies it.
type Writer interface {
	Write(r Record)
}

// Limiter writes the records of one sandbox that cost the sandbox almost
// nothing, for example the records of denied connections. All sandboxes share
// the log and it rotates, so a sandbox that makes these records at a high
// rate can push the records of the other sandboxes out.
//
// The limiter writes the first records for a request, a destination and a rule
// in full, and then one summary record for the others (see Limits). When the
// requests are different, one summary record stands for the destination.
// Records over the rate of the sandbox get one summary record for each path
// type, decision and rule. Record.Count of a summary is the number of the
// records that it stands for, so no record is lost without a count. A summary
// has no value in a field that is not the same in all these records. When the
// writer is a *Log, a query and the end of the log write the open summaries
// first.
//
// It is safe for concurrent use.
type Limiter struct {
	w    Writer
	lim  Limits
	over func(sandbox string, n int)

	mu     sync.Mutex
	tokens float64
	refill time.Time // the time of the last change of tokens
	start  time.Time // the start of the window
	// dests holds the destinations with a full record in the window, and
	// their records that repeats does not count.
	dests   map[destKey]*held
	repeats map[repeatKey]*held
	kinds   map[kindKey]*held
	// timer ends the window. It is nil when the limiter holds no record.
	timer   *time.Timer
	queried time.Time // the last flush for a query
}

// destKey is a destination with the kind of its records.
type destKey struct {
	kindKey
	host      string
	port      uint16
	mcpServer string
}

// repeatKey tells which records are the same for the user.
type repeatKey struct {
	destKey
	method, path string
	mcpMethod    string
	mcpTool      string
}

// kindKey is the kind of a record for the summary of the records over the
// rate.
type kindKey struct {
	pathType PathType
	decision string
	ruleID   string
	kind     string
}

func kindOf(r Record) kindKey {
	return kindKey{pathType: r.PathType, decision: r.Decision, ruleID: r.RuleID, kind: r.Kind}
}

// held counts records that the limiter did not write.
type held struct {
	full  int // the records of the window that the limiter wrote
	n     int
	since time.Time // the time of the first one
	last  Record
	at    time.Time // the time of last
	diff  differences
}

// differences tells which fields are not the same in the records of a held.
type differences struct {
	dest    bool // the host or the port
	ip      bool
	request bool // the method or the path
	status  bool
	reason  bool
}

// add adds the records of o, which has at least one.
func (h *held) add(o held) {
	if h.n == 0 {
		o.full = h.full
		*h = o
		return
	}
	a, b := &h.last, &o.last
	h.diff = differences{
		dest:    h.diff.dest || o.diff.dest || cmp.Or(a.Host, a.IP) != cmp.Or(b.Host, b.IP) || a.Port != b.Port,
		ip:      h.diff.ip || o.diff.ip || a.IP != b.IP,
		request: h.diff.request || o.diff.request || a.Method != b.Method || a.Path != b.Path,
		status:  h.diff.status || o.diff.status || a.Status != b.Status,
		reason:  h.diff.reason || o.diff.reason || a.Reason != b.Reason,
	}
	h.n += o.n
	if o.since.Before(h.since) {
		h.since = o.since
	}
	if !o.at.Before(h.at) {
		h.last, h.at = o.last, o.at
	}
}

// NewLimiter returns a Limiter that writes to w. It calls over, if it is not
// nil, after it wrote summaries of n records over the rate.
func NewLimiter(w Writer, lim Limits, over func(sandbox string, n int)) *Limiter {
	return &Limiter{w: w, lim: lim, over: over, tokens: lim.Burst, dests: map[destKey]*held{}, repeats: map[repeatKey]*held{}, kinds: map[kindKey]*held{}}
}

// Write writes a record, or counts it for a summary.
func (l *Limiter) Write(r Record) {
	if l.admit(r, false, time.Now()) {
		l.w.Write(r)
	}
}

// WriteFailed is Write for a connection or a request that failed before a
// server got it. All requests to a server that is down fail for the same
// reason, so the limiter does not look at the method and the path.
func (l *Limiter) WriteFailed(r Record) {
	if l.admit(r, true, time.Now()) {
		l.w.Write(r)
	}
}

// admit tells if the caller writes the record. If not, the limiter counts
// it.
func (l *Limiter) admit(r Record, failed bool, now time.Time) bool {
	// Compare and keep the text that the log has.
	r = clean(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := now.Sub(l.start); l.timer == nil && (d < 0 || d >= l.lim.Window) {
		l.start = now
		l.forget()
	}
	d := destKey{kindKey: kindOf(r), host: cmp.Or(r.Host, r.IP), port: r.Port, mcpServer: r.MCPServer}
	k := repeatKey{destKey: d, mcpMethod: r.MCPMethod, mcpTool: r.MCPTool}
	if !failed {
		k.method, k.path = r.Method, r.Path
	}
	rep := l.repeats[k]
	if rep == nil && len(l.repeats) < maxRepeats {
		rep = &held{}
		l.repeats[k] = rep
	}
	dest, keep := l.dests[d], l.lim.Reserve
	if dest == nil {
		keep = 0
	}
	full := (rep == nil || rep.full < l.lim.Repeats) &&
		(dest == nil || dest.full < destRepeats*l.lim.Repeats || r.Decision == "allow")
	one := held{n: 1, since: now, at: now, last: r}
	switch {
	case full && l.pay(r, now, keep):
		if rep != nil {
			rep.full++
		}
		if dest == nil && len(l.dests) < maxRepeats {
			dest = &held{}
			l.dests[d] = dest
		}
		if dest != nil {
			dest.full++
		}
		return true
	case rep != nil && rep.full > 0:
		rep.add(one)
	case dest != nil:
		dest.add(one)
	default:
		l.addKind(one)
	}
	if l.timer == nil {
		l.timer = time.AfterFunc(l.start.Add(l.lim.Window).Sub(now), func() { l.flush(time.Now(), true) })
		if log, ok := l.w.(*Log); ok {
			log.impl.setPending(l, true)
		}
	}
	return false
}

// forget starts the counts of a new window. The caller holds l.mu.
func (l *Limiter) forget() {
	clear(l.repeats)
	clear(l.dests)
}

// pay takes the tokens for a record. It returns false when the limiter has no
// token more than keep. The tokens can go below zero, so a large record also
// pays its full size. The caller holds l.mu.
func (l *Limiter) pay(r Record, now time.Time, keep float64) bool {
	if dt := now.Sub(l.refill).Seconds(); dt > 0 && !l.refill.IsZero() {
		l.tokens = min(l.lim.Burst, l.tokens+dt*l.lim.Rate)
	}
	l.refill = now
	if l.tokens < keep+1 {
		return false
	}
	l.charge(r)
	return true
}

// charge takes the tokens for a record. The caller holds l.mu.
func (l *Limiter) charge(r Record) {
	line, _ := json.Marshal(clean(r))
	l.tokens -= max(1, float64(len(line))/tokenBytes)
}

// addKind counts records in the summary of their kind. The caller holds
// l.mu.
func (l *Limiter) addKind(o held) {
	k := kindOf(o.last)
	h := l.kinds[k]
	if h == nil && len(l.kinds) >= maxKinds {
		// Too many kinds: count the records in one summary for all kinds with
		// this decision.
		k = kindKey{decision: k.decision}
		h = l.kinds[k]
	}
	if h == nil {
		h = &held{}
		l.kinds[k] = h
	}
	h.add(o)
}

// Flush writes the summaries of the records that the limiter counted, and
// starts a new window. Call it when the sandbox stops.
func (l *Limiter) Flush() { l.flush(time.Now(), true) }

// flushForQuery writes the open summaries before a query of the log. The
// window continues.
func (l *Limiter) flushForQuery(now time.Time) {
	l.mu.Lock()
	early := now.Sub(l.queried) < queryFlushGap
	if !early {
		l.queried = now
	}
	l.mu.Unlock()
	if !early {
		l.flush(now, false)
	}
}

func (l *Limiter) flush(now time.Time, end bool) {
	l.mu.Lock()
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
		if log, ok := l.w.(*Log); ok {
			log.impl.setPending(l, false)
		}
	}
	var out []Record
	for _, h := range inOrder(maps.Values(l.repeats), maps.Values(l.dests)) {
		// The summaries also need tokens. With no token, the summary of the
		// kind counts the records.
		if r := h.repeatSummary(now); l.pay(r, now, l.lim.Reserve/2) {
			out = append(out, r)
		} else {
			l.addKind(*h)
		}
		*h = held{full: h.full}
	}
	over, sandbox := 0, ""
	for k, h := range l.kinds {
		if k.pathType == "" {
			h.last.PathType, h.last.RuleID, h.last.Kind = PathTCP, "", ""
		}
		over, sandbox = over+h.n, h.last.Sandbox
	}
	for _, h := range inOrder(maps.Values(l.kinds)) {
		// The limiter always writes these summaries: maxKinds bounds them.
		// Their size counts for the next records.
		r := h.kindSummary(now)
		l.charge(r)
		out = append(out, r)
	}
	clear(l.kinds)
	if end {
		l.start = time.Time{}
		l.forget()
	}
	l.mu.Unlock()
	for _, r := range out {
		l.w.Write(r)
	}
	if over > 0 && l.over != nil {
		l.over(sandbox, over)
	}
}

// inOrder returns the entries with records, the oldest first. Entries of the
// same time are in the order of their path type, rule, destination and
// request.
func inOrder(lists ...iter.Seq[*held]) []*held {
	var out []*held
	for _, list := range lists {
		for h := range list {
			if h.n > 0 {
				out = append(out, h)
			}
		}
	}
	slices.SortFunc(out, func(a, b *held) int {
		return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.last.PathType, b.last.PathType),
			cmp.Compare(a.last.RuleID, b.last.RuleID), cmp.Compare(a.last.Host, b.last.Host), cmp.Compare(a.last.Port, b.last.Port),
			cmp.Compare(a.last.Method, b.last.Method), cmp.Compare(a.last.Path, b.last.Path), cmp.Compare(a.n, b.n))
	})
	return out
}

// repeatSummary is the record for the records with the same destination and
// rule: the last one of them, with the count and with no field that is not the
// same in all of them. The reason tells when it is only the reason of the last
// one.
func (h *held) repeatSummary(now time.Time) Record {
	r := h.last
	r.Time, r.BytesSent, r.BytesReceived, r.DurationMS = time.Time{}, 0, 0, 0 // Log.Write sets the time.
	r.Count, r.Since = h.n, h.since.UTC()
	if h.diff.ip && r.Host != "" {
		r.IP = ""
	}
	if h.diff.status {
		r.Status = 0
	}
	like, last := "like this", ""
	if h.diff.reason {
		last = "The last one: "
	}
	if h.diff.request {
		like, last = "for this destination", "They have more than one method or path. The last one: "
		r.Method, r.Path = "", ""
	}
	r.Reason = fmt.Sprintf("%s %s in the last %s. %s%s", moreRecords(h.n), like, h.age(now), last, r.Reason)
	return r
}

// kindSummary is the record for the records over the rate.
func (h *held) kindSummary(now time.Time) Record {
	r := Record{
		Sandbox:  h.last.Sandbox,
		Host:     h.last.Host,
		IP:       h.last.IP,
		Port:     h.last.Port,
		PathType: h.last.PathType,
		Decision: h.last.Decision,
		RuleID:   h.last.RuleID,
		Kind:     h.last.Kind,
		Count:    h.n,
		Since:    h.since.UTC(),
	}
	what := moreRecords(h.n)
	if r.RuleID != "" {
		what += " with this rule"
	}
	r.Reason = fmt.Sprintf("%s in the last %s. The sandbox makes too many records, so Sandpit only counted them.", what, h.age(now))
	switch {
	case h.diff.dest:
		r.Reason += fmt.Sprintf(" They are for more than one destination. The last one was for %s.", cmp.Or(r.Host, r.IP, "an unknown host"))
		r.Host, r.IP, r.Port = ManyHosts, "", 0
	case h.diff.ip && r.Host != "":
		r.IP = ""
	}
	return r
}

func moreRecords(n int) string {
	if n == 1 {
		return "1 more record"
	}
	return fmt.Sprintf("%d more records", n)
}

func (h *held) age(now time.Time) time.Duration {
	return max(now.Sub(h.since).Round(time.Second), time.Second)
}

// Idle tells if a new limiter would do the same as this one, so that its
// owner can drop it.
func (l *Limiter) Idle(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.timer == nil && now.Sub(l.start) >= l.lim.Window && l.tokens+now.Sub(l.refill).Seconds()*l.lim.Rate >= l.lim.Burst
}
