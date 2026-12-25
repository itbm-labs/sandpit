package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// clusterRecords are the DNS records of a mongodb+srv URL.
func clusterRecords(h *harness) {
	h.res.srv = map[string][]*net.SRV{"_mongodb._tcp.cluster0.abc12.db.example.": {
		{Target: "shard-00.abc12.db.example.", Port: 27017, Priority: 1, Weight: 2},
		{Target: "shard-01.abc12.db.example.", Port: 27018},
	}}
	h.res.txt = map[string][]string{"cluster0.abc12.db.example.": {"authSource=admin&replicaSet=shard-0"}}
	h.res.set("shard-00.abc12.db.example", "34.100.0.80")
	h.res.set("shard-01.abc12.db.example", "34.100.0.81")
}

// A client of a mongodb+srv URL looks up the SRV record of the cluster, the
// TXT record with its options, then the address of each server.
func TestDNSClusterURL(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    id: db\n    hosts: [\"**.abc12.db.example:27017\"]\n")
	clusterRecords(h)

	ans := h.query(question("_mongodb._tcp.cluster0.abc12.db.example", dns.TypeSRV), "udp")
	if ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 2 {
		t.Fatalf("SRV: %v", ans)
	}
	srv, ok := ans.Answer[0].(*dns.SRV)
	if !ok || srv.Target != "shard-00.abc12.db.example." || srv.Port != 27017 || srv.Priority != 1 || srv.Weight != 2 || srv.Hdr.Ttl != dnsTTL {
		t.Fatalf("SRV record %v", ans.Answer[0])
	}
	ans = h.query(question("cluster0.abc12.db.example", dns.TypeTXT), "udp")
	if len(ans.Answer) != 1 || ans.Answer[0].(*dns.TXT).Txt[0] != "authSource=admin&replicaSet=shard-0" {
		t.Fatalf("TXT: %v", ans)
	}
	if ip, ok := h.guestLookup(strings.TrimSuffix(srv.Target, ".")); !ok || ip != "34.100.0.80" {
		t.Fatalf("address of the server: %q %v", ip, ok)
	}
	r := h.waitRecord("SRV", func(r audit.Record) bool {
		return r.PathType == audit.PathDNS && strings.HasPrefix(r.Reason, "SRV query: 2 records")
	})
	if r.Decision != "allow" || r.RuleID != "db" || r.Host != "_mongodb._tcp.cluster0.abc12.db.example" {
		t.Fatalf("record %+v", r)
	}
}

func TestDNSServiceNames(t *testing.T) {
	h := newHarness(t, `default: deny-all
rules:
  - allow: network
    id: exact
    hosts: ["cluster0.abc12.db.example:27017", "narrow.example"]
  - deny: network
    id: no-narrow
    hosts: ["**.narrow.example"]
  - allow: network
    id: host
    hosts: ["host.sandpit.internal:8080"]
`)
	clusterRecords(h)
	for _, tt := range []struct {
		name  string
		rcode int
		rule  string
	}{
		// The rule for the host lets its service names through.
		{"_mongodb._tcp.cluster0.abc12.db.example", dns.RcodeSuccess, "exact"},
		// A deny rule for the complete name wins.
		{"_mongodb._tcp.narrow.example", dns.RcodeNameError, "no-narrow"},
		// These names are not service names, or their host has no rule.
		{"_mongodb._tcp.other.example", dns.RcodeNameError, policy.RulePresetDefault},
		{"_mongodb._http.cluster0.abc12.db.example", dns.RcodeNameError, policy.RulePresetDefault},
		{"_a-name-of-16-char._tcp.cluster0.abc12.db.example", dns.RcodeNameError, policy.RulePresetDefault},
		{"data._mongodb._tcp.cluster0.abc12.db.example", dns.RcodeNameError, policy.RulePresetDefault},
		{"_x._tcp.host.sandpit.internal", dns.RcodeNameError, policy.RulePresetDefault},
	} {
		ans := h.query(question(tt.name, dns.TypeSRV), "udp")
		if ans.Rcode != tt.rcode {
			t.Errorf("%s: %v", tt.name, ans)
		}
		h.waitRecord(tt.name, func(r audit.Record) bool {
			return r.PathType == audit.PathDNS && r.Host == tt.name && r.RuleID == tt.rule && (r.Decision == "allow") == (tt.rcode == dns.RcodeSuccess)
		})
		if tt.rcode != dns.RcodeSuccess && h.res.looked(tt.name+".") {
			t.Errorf("%s: the gateway sent the name to the DNS servers of the host", tt.name)
		}
	}
	// Only an SRV query has a service name.
	if ans := h.query(question("_mongodb._tcp.cluster0.abc12.db.example", dns.TypeTXT), "udp"); ans.Rcode != dns.RcodeNameError {
		t.Errorf("TXT of a service name: %v", ans)
	}
}

func TestServiceHost(t *testing.T) {
	for name, want := range map[string]string{
		"_mongodb._tcp.db.example.com": "db.example.com",
		"_xmpp-client._tcp.example":    "example",
		"_sips._tls.example.com":       "example.com",
		"_h323ls._udp.example.com":     "example.com",
		"_a23456789012345._tcp.a.b":    "a.b",
		"_a234567890123456._tcp.a.b":   "",
		"_123._tcp.a.b":                "",
		"_a--b._tcp.a.b":               "",
		"_-a._tcp.a.b":                 "",
		"_a-._tcp.a.b":                 "",
		"_a_b._tcp.a.b":                "",
		"__tcp._tcp.a.b":               "",
		"_._tcp.a.b":                   "",
		"_a._tcp":                      "",
		"_a._tcp.":                     "",
		"_a._quic.a.b":                 "",
		"a._tcp.a.b":                   "",
		"example.com":                  "",
		"":                             "",
	} {
		if got, ok := serviceHost(name); got != want || ok != (want != "") {
			t.Errorf("serviceHost(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
}

func TestDNSRecords(t *testing.T) {
	h := newHarness(t, testPolicy)
	long := strings.Repeat("a", 254) + `\` + strings.Repeat("b", 300)
	h.res.txt = map[string][]string{
		"allowed.example.": {"v=spf1 -all", "", "quote\" slash\\ zero\x00 high\xff", long},
		"plain.example.":   {strings.Repeat("x", dnsMaxText), "more"},
	}
	h.res.mx = map[string][]*net.MX{
		"allowed.example.": {{Host: "mail.example.", Pref: 5}, {Host: "bad name\n.example.", Pref: 6}},
		"plain.example.":   {{Host: ".", Pref: 0}},
	}
	h.res.cname = map[string]string{"allowed.example.": "edge.example.net.", "plain.example.": "plain.example."}

	text := func(rr dns.RR) string {
		t.Helper()
		// Pack the record again to get the bytes of the strings.
		b := make([]byte, 64<<10)
		n, err := dns.PackRR(rr, b, 0, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		_, off, err := dns.UnpackDomainName(b, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []byte
		for data := b[off+10 : n]; len(data) > 0; data = data[1+int(data[0]):] {
			out = append(out, data[1:1+int(data[0])]...)
		}
		return string(out)
	}

	ans := h.query(question("Allowed.Example", dns.TypeTXT), "tcp")
	if len(ans.Answer) != 4 {
		t.Fatalf("TXT: %v", ans)
	}
	for i, want := range h.res.txt["allowed.example."] {
		if got := text(ans.Answer[i]); got != want || ans.Answer[i].Header().Name != "Allowed.Example." {
			t.Errorf("TXT %d: %q, want %q", i, got, want)
		}
	}
	// A large answer: UDP cuts it with the TC bit, so the client uses TCP.
	if ans := h.query(question("plain.example", dns.TypeTXT), "udp"); !ans.Truncated {
		t.Errorf("large TXT over UDP: %d records, truncated %v", len(ans.Answer), ans.Truncated)
	}
	ans = h.query(question("plain.example", dns.TypeTXT), "tcp")
	if len(ans.Answer) != 1 || len(text(ans.Answer[0])) != dnsMaxText {
		t.Errorf("large TXT over TCP: %d records", len(ans.Answer))
	}
	h.waitRecord("cut", func(r audit.Record) bool {
		return r.Host == "plain.example" && strings.Contains(r.Reason, "over its limits")
	})

	ans = h.query(question("allowed.example", dns.TypeMX), "udp")
	if len(ans.Answer) != 1 || ans.Answer[0].(*dns.MX).Mx != "mail.example." || ans.Answer[0].(*dns.MX).Preference != 5 {
		t.Errorf("MX: %v", ans)
	}
	ans = h.query(question("plain.example", dns.TypeMX), "udp")
	if len(ans.Answer) != 1 || ans.Answer[0].(*dns.MX).Mx != "." {
		t.Errorf("null MX: %v", ans)
	}
	ans = h.query(question("allowed.example", dns.TypeCNAME), "udp")
	if len(ans.Answer) != 1 || ans.Answer[0].(*dns.CNAME).Target != "edge.example.net." {
		t.Errorf("CNAME: %v", ans)
	}
	for name, qt := range map[string]uint16{"plain.example": dns.TypeCNAME, "github.com": dns.TypeTXT} {
		// No record of the type: an empty answer, not NXDOMAIN, because the
		// name can have an address.
		if ans := h.query(question(name, qt), "udp"); ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 0 {
			t.Errorf("%s type %d: %v", name, qt, ans)
		}
	}
	// A name with no rule is not looked up.
	for _, qt := range []uint16{dns.TypeSRV, dns.TypeTXT, dns.TypeMX, dns.TypeCNAME} {
		if ans := h.query(question("secret-data.evil.example", qt), "udp"); ans.Rcode != dns.RcodeNameError {
			t.Errorf("type %d of a name with no rule: %v", qt, ans)
		}
	}
	if h.res.looked("secret-data.evil.example.") {
		t.Error("the gateway sent a name with no rule to the DNS servers of the host")
	}
}

func TestDNSRecordCount(t *testing.T) {
	h := newHarness(t, testPolicy)
	var list []*net.SRV
	for i := range 3 * dnsMaxRecords {
		list = append(list, &net.SRV{Target: fmt.Sprintf("n%d.allowed.example.", i), Port: 1})
	}
	h.res.srv = map[string][]*net.SRV{"_db._tcp.allowed.example.": list}
	if ans := h.query(question("_db._tcp.allowed.example", dns.TypeSRV), "tcp"); len(ans.Answer) != dnsMaxRecords {
		t.Fatalf("%d records", len(ans.Answer))
	}
}

// With approvals on, a name with no rule never goes to the DNS servers of
// the host, for no record type.
func TestDNSRecordsApprovals(t *testing.T) {
	h := newHarness(t, "default: balanced\nrules:\n  - allow: network\n    id: db\n    hosts: [\"cluster0.abc12.db.example\"]\n")
	h.approvalOn.Store(true)
	clusterRecords(h)
	for _, qt := range []uint16{dns.TypeSRV, dns.TypeTXT, dns.TypeMX, dns.TypeCNAME} {
		if ans := h.query(question("_x._tcp.data.evil.example", qt), "udp"); ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 0 {
			t.Errorf("type %d: %v", qt, ans)
		}
	}
	if h.res.looked("_x._tcp.data.evil.example.") {
		t.Error("the gateway sent a name with no rule to the DNS servers of the host")
	}
	h.waitRecord("approvals", func(r audit.Record) bool {
		return r.RuleID == ruleDNSApprovals && strings.HasPrefix(r.Reason, "TXT query: no rule allows the name")
	})
	if ans := h.query(question("_mongodb._tcp.cluster0.abc12.db.example", dns.TypeSRV), "udp"); len(ans.Answer) != 2 {
		t.Errorf("SRV of an allowed host: %v", ans)
	}
}

func TestDNSRecordLimit(t *testing.T) {
	oldRate, oldBurst := recordRate, recordBurst
	recordRate, recordBurst = 0, 3
	h := newHarness(t, testPolicy)
	t.Cleanup(func() { recordRate, recordBurst = oldRate, oldBurst })
	h.res.set("allowed.example", ipAllowed)
	h.res.txt = map[string][]string{"allowed.example.": {"x"}}
	for i := range 4 {
		ans := h.query(question("allowed.example", dns.TypeTXT), "udp")
		if want := map[bool]int{true: dns.RcodeSuccess, false: dns.RcodeRefused}[i < 3]; ans.Rcode != want {
			t.Errorf("query %d: %v", i, ans)
		}
	}
	h.waitRecord("limit", func(r audit.Record) bool {
		return r.Host == "allowed.example" && r.Decision == "deny" && r.RuleID == policy.RuleDNSLimit
	})
	// The limit does not apply to addresses.
	if _, ok := h.guestLookup("allowed.example"); !ok {
		t.Error("the A query failed")
	}
}

// addrResolver gives only addresses.
type addrResolver struct{}

func (addrResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, errors.New("no address")
}

func TestDNSAddressResolver(t *testing.T) {
	h := newHarness(t, testPolicy, func(_ *harness, o *Options) { o.Resolver = addrResolver{} })
	if ans := h.query(question("allowed.example", dns.TypeTXT), "udp"); ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 0 {
		t.Fatalf("answer %v", ans)
	}
}
