package gateway

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// TestDropRecords checks the records of the UDP and ICMP packets that the
// network stack dropped.
func TestDropRecords(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.res.set("allowed.example", ipAllowed)
	if _, ok := h.guestLookup("allowed.example"); !ok {
		t.Fatal("lookup")
	}
	report := func(transport, dst string, count uint64) {
		t.Helper()
		c, err := h.helper.Open(helperproto.StreamHeader{
			Type: helperproto.TypeDrop, Src: netip.MustParseAddrPort("192.168.127.2:40000"), Dst: netip.MustParseAddrPort(dst), Transport: transport, Count: count,
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
	}
	report("udp", ipAllowed+":443", 1)
	r := h.waitRecord("udp", func(r audit.Record) bool { return r.PathType == audit.PathUDP })
	if r.Host != "allowed.example" || r.IP != ipAllowed || r.Port != 443 || r.Decision != "deny" || r.RuleID != "builtin:udp-blocked" || strings.Contains(r.Reason, "since the last record") {
		t.Errorf("record %+v", r)
	}
	report("udp", "192.168.127.254:123", 7)
	r = h.waitRecord("udp host", func(r audit.Record) bool { return r.PathType == audit.PathUDP && r.Port == 123 })
	if r.Host != "host.sandpit.internal" || !strings.Contains(r.Reason, "7 packets") {
		t.Errorf("record %+v", r)
	}
	report("icmp", "1.1.1.1:0", 3)
	r = h.waitRecord("icmp", func(r audit.Record) bool { return r.PathType == audit.PathICMP })
	if r.IP != "1.1.1.1" || r.Host != "" || r.Port != 0 || r.RuleID != "builtin:icmp-blocked" {
		t.Errorf("record %+v", r)
	}
	// A bad report makes no record.
	n := len(h.records(func(audit.Record) bool { return true }))
	report("sctp\x1b", "1.1.1.1:1", 1)
	report("udp", "1.1.1.2:5", 1)
	h.waitRecord("next", func(r audit.Record) bool { return r.IP == "1.1.1.2" })
	if m := len(h.records(func(audit.Record) bool { return true })); m != n+1 {
		t.Errorf("%d new records, want 1", m-n)
	}
}
