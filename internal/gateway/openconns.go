package gateway

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
)

// MaxOpenListed is the largest number of open connections of one sandbox
// that Connections returns.
const MaxOpenListed = 1000

// openConns holds the open connections of one sandbox (see
// Gateway.Connections). The audit log has a connection only after its end,
// because its record has the bytes and the duration.
type openConns struct {
	mu sync.Mutex
	m  map[*openConn]struct{}
}

// openConn is one open connection, or one request that runs.
type openConn struct {
	// rec has the start of the connection as its time.
	rec audit.Record
	// live writes the state of this moment into a copy of rec: the bytes,
	// and the address when it was not known at the start.
	live func(r *audit.Record)
	// creds are the bindings of the sandbox, to redact the record. They
	// are nil when the record needs no redaction.
	creds *credentials.Sandbox
}

// add adds a connection that started at start. The caller calls the result
// when the connection ends. live must be safe for concurrent use.
func (o *openConns) add(r audit.Record, start time.Time, creds *credentials.Sandbox, live func(*audit.Record)) (remove func()) {
	r.Time = start
	c := &openConn{rec: r, live: live, creds: creds}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[*openConn]struct{}{}
	}
	o.m[c] = struct{}{}
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.m, c)
	}
}

// list returns at most MaxOpenListed connections, the oldest first. A
// sandbox name that is not empty selects the connections of that sandbox.
// values gives the secret values of the bindings of a sandbox: list calls it
// one time for all connections with the same bindings, because it can run a
// credential helper.
func (o *openConns) list(sandbox string, now time.Time, values func(*credentials.Sandbox) *credentials.Values) []audit.Record {
	o.mu.Lock()
	conns := make([]*openConn, 0, len(o.m))
	for c := range o.m {
		if sandbox == "" || c.rec.Sandbox == sandbox {
			conns = append(conns, c)
		}
	}
	o.mu.Unlock()
	slices.SortFunc(conns, func(a, b *openConn) int { return a.rec.Time.Compare(b.rec.Time) })
	conns = conns[:min(len(conns), MaxOpenListed)]
	loaded := map[*credentials.Sandbox]*credentials.Values{}
	out := make([]audit.Record, 0, len(conns))
	for _, c := range conns {
		vals, ok := loaded[c.creds]
		if !ok {
			vals = values(c.creds)
			loaded[c.creds] = vals
		}
		r := c.rec
		c.live(&r)
		r.DurationMS = max(now.Sub(r.Time).Milliseconds(), 0)
		out = append(out, redactRecord(vals, r))
	}
	return out
}

// connections is Gateway.Connections.
func (g *gw) connections(sandbox string) []audit.Record {
	g.mu.Lock()
	states := make([]*sbState, 0, len(g.sandbox))
	for _, st := range g.sandbox {
		states = append(states, st)
	}
	g.mu.Unlock()
	now := time.Now()
	out := []audit.Record{}
	for _, st := range states {
		out = append(out, st.open.list(sandbox, now, g.redactValues)...)
	}
	slices.SortStableFunc(out, func(a, b audit.Record) int { return a.Time.Compare(b.Time) })
	return out
}

// opened adds a connection or a request of the flow to the open connections
// of the sandbox. The list never has a secret value (see openConns.list).
func (f *flow) opened(r audit.Record, start time.Time, live func(*audit.Record)) (remove func()) {
	return f.st.open.add(r, start, f.sb.Creds, live)
}

// byteCount counts the bytes of a connection that is open.
type byteCount struct{ sent, received atomic.Int64 }

func (c *byteCount) live(r *audit.Record) {
	r.BytesSent, r.BytesReceived = c.sent.Load(), c.received.Load()
}
