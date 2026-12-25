package audit

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"
)

// ManyHosts is the host of a summary record that stands for records of more
// than one host.
const ManyHosts = "*"

// Limits are the limits of a Limiter.
type Limits struct {
	// Repeats is the number of records with the same destination and rule
	// that the limiter writes in full in each Window. One summary record at
	// the end of the window stands for the others.
	Repeats int
	Window  time.Duration
	// Rate and Burst limit all records of the limiter. The limiter holds at
	// most Burst tokens, and gets Rate tokens each second. One token pays
	// for tokenBytes of the log file.
	Rate, Burst float64
}

// DefaultLimits returns the limits of the daemon. The log keeps two files of
// Options.MaxBytes for all sandboxes. With these limits, a sandbox needs more
// than one day to push the records of the other sandboxes out.
func DefaultLimits() Limits {
	return Limits{Repeats: 10, Window: time.Minute, Rate: 1, Burst: 500}
}

const (
	// tokenBytes is the size of a usual record.
	tokenBytes = 512
	// maxRepeats is the number of different records that a limiter
	// remembers in a window. For more of them, only the rate counts.
	maxRepeats = 128
	// maxKinds is the number of summary records for the records over the
	// rate in a window.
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
// The limiter writes the first records for a destination and a rule in full,
// and then one summary record for the others (see Limits). Records over the
// rate of the sandbox get one summary record for each path type, decision and
// rule. Record.Count of a summary is the number of the records that it stands
// for, so no record is lost without a count. When the writer is a *Log, a
// query and the end of the log write the open summaries first.
//
// It is safe for concurrent use.
type Limiter struct {
	w    Writer
	lim  Limits
	over func(sandbox string, n int)

	mu      sync.Mutex
	tokens  float64
	refill  time.Time // the time of the last change of tokens
	start   time.Time // the start of the window
	repeats map[repeatKey]*held
	kinds   map[kindKey]*held
	// timer ends the window. It is nil when the limiter holds no record.
	timer   *time.Timer
	queried time.Time // the last flush for a query
}

// repeatKey tells which records are the same for the user.
type repeatKey struct {
	kindKey
	host, path string
	port       uint16
	mcpServer  string
	mcpMethod  string
	mcpTool    string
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
	many  bool // the records are for more than one host or port
}

func (h *held) add(r Record, n int, since time.Time) {
	if h.n == 0 {
		h.since = since
	} else if h.last.Host != r.Host || h.last.IP != r.IP || h.last.Port != r.Port {
		h.many = true
	}
	h.n += n
	h.last = r
}

// NewLimiter returns a Limiter that writes to w. It calls over, if it is not
// nil, after it wrote summaries of n records over the rate.
func NewLimiter(w Writer, lim Limits, over func(sandbox string, n int)) *Limiter {
	return &Limiter{w: w, lim: lim, over: over, tokens: lim.Burst, repeats: map[repeatKey]*held{}, kinds: map[kindKey]*held{}}
}

// Write writes a record, or counts it for a summary.
func (l *Limiter) Write(r Record) {
	if l.admit(r, time.Now()) {
		l.w.Write(r)
	}
}

// admit tells if the caller writes the record. If not, the limiter counts
// it.
func (l *Limiter) admit(r Record, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := now.Sub(l.start); l.timer == nil && (d < 0 || d >= l.lim.Window) {
		l.start = now
		clear(l.repeats)
	}
	k := repeatKey{kindKey: kindOf(r), host: cmp.Or(r.Host, r.IP), port: r.Port, mcpServer: r.MCPServer, mcpMethod: r.MCPMethod, mcpTool: r.MCPTool}
	if r.Decision == "allow" {
		// The path tells what the sandbox got, for example a layer from the
		// cache of the registry mirror.
		k.path = r.Path
	}
	rep := l.repeats[k]
	if rep == nil && len(l.repeats) < maxRepeats {
		rep = &held{}
		l.repeats[k] = rep
	}
	switch {
	case (rep == nil || rep.full < l.lim.Repeats) && l.pay(r, now):
		if rep != nil {
			rep.full++
		}
		return true
	case rep != nil && rep.full > 0:
		rep.add(r, 1, now)
	default:
		l.addKind(r, 1, now)
	}
	if l.timer == nil {
		l.timer = time.AfterFunc(l.start.Add(l.lim.Window).Sub(now), func() { l.flush(time.Now(), true) })
		if log, ok := l.w.(*Log); ok {
			log.impl.setPending(l, true)
		}
	}
	return false
}

// pay takes the tokens for a record. It returns false when the limiter has no
// token. The tokens can go below zero, so a large record also pays its full
// size. The caller holds l.mu.
func (l *Limiter) pay(r Record, now time.Time) bool {
	if dt := now.Sub(l.refill).Seconds(); dt > 0 && !l.refill.IsZero() {
		l.tokens = min(l.lim.Burst, l.tokens+dt*l.lim.Rate)
	}
	l.refill = now
	if l.tokens < 1 {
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

// addKind counts n records in the summary of their kind. The caller holds
// l.mu.
func (l *Limiter) addKind(r Record, n int, since time.Time) {
	k := kindOf(r)
	h := l.kinds[k]
	if h == nil && len(l.kinds) >= maxKinds {
		// Too many kinds: count the record in one summary for all of them.
		k = kindKey{}
		h = l.kinds[k]
	}
	if h == nil {
		h = &held{}
		l.kinds[k] = h
	}
	h.add(r, n, since)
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
	for _, h := range inOrder(l.repeats) {
		// The summaries also need tokens. With no token, the summary of the
		// kind counts the records.
		if r := h.repeatSummary(now); l.pay(r, now) {
			out = append(out, r)
		} else {
			l.addKind(h.last, h.n, h.since)
		}
		h.n, h.last = 0, Record{}
	}
	over, sandbox := 0, ""
	for k, h := range l.kinds {
		if k == (kindKey{}) {
			h.last.PathType, h.last.Decision, h.last.RuleID, h.last.Kind = PathTCP, "deny", "", ""
		}
		over, sandbox = over+h.n, h.last.Sandbox
	}
	for _, h := range inOrder(l.kinds) {
		// The limiter always writes these summaries: maxKinds bounds them.
		// Their size counts for the next records.
		r := h.kindSummary(now)
		l.charge(r)
		out = append(out, r)
	}
	clear(l.kinds)
	if end {
		l.start = time.Time{}
		clear(l.repeats)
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
// same time are in the order of their path type, rule and host.
func inOrder[K comparable](m map[K]*held) []*held {
	var out []*held
	for _, h := range m {
		if h.n > 0 {
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b *held) int {
		return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.last.PathType, b.last.PathType),
			cmp.Compare(a.last.RuleID, b.last.RuleID), cmp.Compare(a.last.Host, b.last.Host))
	})
	return out
}

// repeatSummary is the record for the records with the same destination and
// rule: the last one of them, with the count.
func (h *held) repeatSummary(now time.Time) Record {
	r := h.last
	r.Time, r.BytesSent, r.BytesReceived, r.DurationMS = time.Time{}, 0, 0, 0 // Log.Write sets the time.
	r.Count, r.Since = h.n, h.since.UTC()
	r.Reason = fmt.Sprintf("%s like this in the last %s. %s", moreRecords(h.n), h.age(now), r.Reason)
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
	if h.many {
		r.Reason += fmt.Sprintf(" They are for more than one destination. The last one was for %s.", cmp.Or(r.Host, r.IP, "an unknown host"))
		r.Host, r.IP, r.Port = ManyHosts, "", 0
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
