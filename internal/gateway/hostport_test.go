package gateway

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
)

// hostPortRec returns a host port record of the test sandbox.
func hostPortRec(port uint16, decision, rule, reason string) audit.Record {
	return audit.Record{Sandbox: sandboxName, Host: "127.0.0.1", IP: "127.0.0.1", Port: port,
		Decision: decision, RuleID: rule, Reason: reason, BytesSent: 3, BytesReceived: 4}
}

// TestAuditHostPort checks the audit records of host ports: the path
// type, the time, the clean reason, the rate limit of denied and failed
// connections, and no limit for allowed connections.
func TestAuditHostPort(t *testing.T) {
	oldRate, oldBurst := auditRate, auditBurst
	auditRate, auditBurst = 5, 5
	defer func() { auditRate, auditBurst = oldRate, oldBurst }()
	h := newHarness(t, testPolicy)
	// The gateway limits the records of a sandbox that it knows. The
	// harness connects the sandbox in the background.
	deadline := time.Now().Add(10 * time.Second)
	for known := false; !known; time.Sleep(time.Millisecond) {
		h.gw.impl.mu.Lock()
		_, known = h.gw.impl.sandbox[h.sb.ID]
		h.gw.impl.mu.Unlock()
		if !known && time.Now().After(deadline) {
			t.Fatal("the gateway does not know the sandbox")
		}
	}

	// An allowed connection: the path type and the time come from the
	// gateway, and the reason is clean text.
	h.gw.AuditHostPort(h.sb.ID, hostPortRec(5432, "allow", "kit:host-port", "first\x1b[31m line\nsecond"), false)
	r := h.waitRecord("allowed", func(r audit.Record) bool { return r.Port == 5432 })
	if r.PathType != audit.PathHostPort || r.Time.IsZero() || r.Decision != "allow" || r.BytesSent != 3 || r.BytesReceived != 4 {
		t.Fatalf("record %+v", r)
	}
	if strings.ContainsAny(r.Reason, "\x1b\n") {
		t.Errorf("reason %q has control characters", r.Reason)
	}

	// A flood of denied connections: the limit writes some records, and a
	// summary counts the others.
	for range 40 {
		h.gw.AuditHostPort(h.sb.ID, hostPortRec(6000, "deny", "kit:host-port-removed", "removed"), false)
	}
	sum := h.waitRecord("summary", func(r audit.Record) bool {
		return r.PathType == audit.PathHostPort && strings.Contains(r.Reason, "did not write")
	})
	if sum.Decision != "deny" || sum.RuleID != "kit:host-port-removed" {
		t.Fatalf("summary %+v", sum)
	}
	var written, summarised int
	for _, r := range h.records(func(r audit.Record) bool { return r.PathType == audit.PathHostPort && r.Decision == "deny" }) {
		if strings.Contains(r.Reason, "did not write") {
			var n int
			_, _ = fmt.Sscanf(r.Reason[strings.Index(r.Reason, "did not write "):], "did not write %d", &n)
			summarised += n
			continue
		}
		written++
	}
	if written+summarised != 40 || written > 10 {
		t.Fatalf("%d denied records and %d in summaries", written, summarised)
	}

	// The connections that could not start have the limit too. The
	// allowed connections that started have no limit.
	for range 20 {
		h.gw.AuditHostPort(h.sb.ID, hostPortRec(6001, "allow", "kit:host-port", "could not start"), true)
		h.gw.AuditHostPort(h.sb.ID, hostPortRec(6002, "allow", "kit:host-port", "ok"), false)
	}
	h.waitRecord("allowed after the flood", func(r audit.Record) bool { return r.Port == 6002 })
	if n := len(h.records(func(r audit.Record) bool { return r.Port == 6002 })); n != 20 {
		t.Errorf("%d records of allowed connections, want 20", n)
	}
	if n := len(h.records(func(r audit.Record) bool { return r.Port == 6001 && !strings.Contains(r.Reason, "did not write") })); n > 10 {
		t.Errorf("%d records of connections that could not start, want the limit", n)
	}

	// A record of a sandbox that the gateway does not know is written,
	// and the gateway keeps no state for it.
	h.gw.AuditHostPort("unknown-sandbox", hostPortRec(6003, "deny", "kit:host-port-removed", "late"), false)
	h.waitRecord("unknown sandbox", func(r audit.Record) bool { return r.Port == 6003 })
	h.gw.impl.mu.Lock()
	_, kept := h.gw.impl.sandbox["unknown-sandbox"]
	h.gw.impl.mu.Unlock()
	if kept {
		t.Error("the gateway keeps state for a sandbox that it does not know")
	}
}

// TestAuditHostPortNoLog checks that AuditHostPort does nothing when the
// gateway has no audit log.
func TestAuditHostPortNoLog(t *testing.T) {
	h := newHarness(t, testPolicy, func(_ *harness, o *Options) { o.Audit = nil })
	h.gw.AuditHostPort(h.sb.ID, hostPortRec(5432, "deny", "kit:host-port-removed", "removed"), false)
	h.gw.AuditHostPort(h.sb.ID, hostPortRec(5432, "allow", "kit:host-port", "ok"), false)
	if recs := h.records(func(r audit.Record) bool { return r.PathType == audit.PathHostPort }); len(recs) != 0 {
		t.Fatalf("records %+v", recs)
	}
}
