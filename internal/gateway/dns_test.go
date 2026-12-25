package gateway

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

func streamHeader(dst string) helperproto.StreamHeader {
	return helperproto.StreamHeader{
		Type: helperproto.TypeTCP,
		Src:  netip.AddrPortFrom(netconf.GuestIP, 40000),
		Dst:  netip.MustParseAddrPort(dst),
	}
}

func netipMust(s string) netip.Addr { return netip.MustParseAddr(s) }

func netipFrom(i int) netip.Addr {
	return netip.AddrFrom4([4]byte{34, byte(i >> 16), byte(i >> 8), byte(i)})
}

func newTestLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func question(name string, qtype uint16) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	return m
}

func answers(m *dns.Msg) []string {
	var out []string
	for _, rr := range m.Answer {
		if a, ok := rr.(*dns.A); ok {
			out = append(out, a.A.String())
		}
	}
	return out
}

func TestDNS(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.res.set("allowed.example", ipAllowed, "34.100.0.11")
	h.res.set("mixed.example", "127.0.0.1", "34.100.0.30", "192.168.1.1")
	h.res.set("rebind.example", "10.0.0.1")
	h.res.set("intranet.example", "10.9.0.5")
	h.res.set("denied.example", "34.100.0.31")

	t.Run("allowed", func(t *testing.T) {
		q := question("Allowed.Example", dns.TypeA)
		ans := h.query(q, "udp")
		if ans.Rcode != dns.RcodeSuccess || ans.Id != q.Id || !ans.Response || !ans.RecursionAvailable {
			t.Fatalf("answer %v", ans)
		}
		got := answers(ans)
		if len(got) != 2 || got[0] != ipAllowed || ans.Answer[0].Header().Ttl != dnsTTL || ans.Answer[0].Header().Name != "Allowed.Example." {
			t.Fatalf("answers %v", ans.Answer)
		}
		st := h.gw.impl.state(h.sb.ID)
		if st.dns.lookup(netipMust(ipAllowed), time.Now()) != "allowed.example" {
			t.Fatal("no DNS map entry")
		}
		r := h.waitRecord("dns allow", func(r audit.Record) bool {
			return r.PathType == audit.PathDNS && r.Host == "allowed.example"
		})
		if r.Decision != "allow" || r.RuleID != "main" || r.IP != ipAllowed || r.Port != 53 {
			t.Fatalf("record %+v", r)
		}
	})

	t.Run("not allowed", func(t *testing.T) {
		for name, rule := range map[string]string{"nothere.example": policy.RulePresetDefault, "denied.example": "deny-denied"} {
			ans := h.query(question(name, dns.TypeA), "udp")
			if ans.Rcode != dns.RcodeNameError || len(ans.Answer) != 0 {
				t.Fatalf("%s: %v", name, ans)
			}
			h.waitRecord("dns deny", func(r audit.Record) bool {
				return r.PathType == audit.PathDNS && r.Host == name && r.Decision == "deny" && r.RuleID == rule
			})
		}
		if h.res.looked("nothere.example") || h.res.looked("denied.example") {
			t.Fatal("the gateway resolved a name that is not allowed")
		}
	})

	t.Run("aaaa", func(t *testing.T) {
		for _, qt := range []uint16{dns.TypeAAAA, dns.TypeHTTPS, dns.TypeSVCB, dns.TypeNS} {
			ans := h.query(question("allowed.example", qt), "udp")
			if ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 0 {
				t.Fatalf("type %d: %v", qt, ans)
			}
		}
	})

	t.Run("internal names", func(t *testing.T) {
		for name, ip := range map[string]string{"gateway.sandpit.internal": "192.168.127.1", "HOST.sandpit.internal": "192.168.127.254"} {
			ans := h.query(question(name, dns.TypeA), "udp")
			if got := answers(ans); len(got) != 1 || got[0] != ip {
				t.Fatalf("%s: %v", name, ans)
			}
			ans = h.query(question(name, dns.TypeAAAA), "udp")
			if ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 0 {
				t.Fatalf("%s AAAA: %v", name, ans)
			}
		}
	})

	t.Run("private filtering", func(t *testing.T) {
		ans := h.query(question("mixed.example", dns.TypeA), "udp")
		if got := answers(ans); len(got) != 1 || got[0] != "34.100.0.30" {
			t.Fatalf("mixed: %v", got)
		}
		ans = h.query(question("rebind.example", dns.TypeA), "udp")
		if ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 0 {
			t.Fatalf("rebind: %v", ans)
		}
		h.waitRecord("dns private", func(r audit.Record) bool {
			return r.PathType == audit.PathDNS && r.Host == "rebind.example" && r.Decision == "deny" && r.RuleID == policy.RulePrivateAddress
		})
		// A CIDR rule opens a private address.
		ans = h.query(question("intranet.example", dns.TypeA), "udp")
		if got := answers(ans); len(got) != 1 || got[0] != "10.9.0.5" {
			t.Fatalf("intranet: %v", got)
		}
	})

	t.Run("bad messages", func(t *testing.T) {
		// A header and garbage: FORMERR with the same ID.
		raw := h.queryRaw([]byte{0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff, 0xff}, "udp")
		var m dns.Msg
		if err := m.Unpack(raw); err != nil || m.Id != 0x1234 || m.Rcode != dns.RcodeFormatError || !m.Response {
			t.Fatalf("formerr: %v %v", m, err)
		}
		// Too short, or a response: dropped.
		if raw := h.queryRaw([]byte{1, 2, 3}, "udp"); len(raw) != 0 {
			t.Fatalf("short message: %v", raw)
		}
		resp := question("allowed.example", dns.TypeA)
		resp.Response = true
		b, _ := resp.Pack()
		if raw := h.queryRaw(b, "udp"); len(raw) != 0 {
			t.Fatalf("response: %v", raw)
		}
		// Two questions: refused.
		two := question("allowed.example", dns.TypeA)
		two.Question = append(two.Question, dns.Question{Name: "plain.example.", Qtype: dns.TypeA, Qclass: dns.ClassINET})
		if ans := h.query(two, "udp"); ans.Rcode != dns.RcodeRefused {
			t.Fatalf("two questions: %v", ans)
		}
		// No question.
		none := new(dns.Msg)
		none.Id = 7
		if ans := h.query(none, "udp"); ans.Rcode != dns.RcodeFormatError {
			t.Fatalf("no question: %v", ans)
		}
		// Another class.
		ch := question("version.bind", dns.TypeTXT)
		ch.Question[0].Qclass = dns.ClassCHAOS
		if ans := h.query(ch, "udp"); ans.Rcode != dns.RcodeRefused {
			t.Fatalf("chaos: %v", ans)
		}
		// Another opcode.
		up := question("allowed.example", dns.TypeA)
		up.Opcode = dns.OpcodeUpdate
		if ans := h.query(up, "udp"); ans.Rcode != dns.RcodeNotImplemented {
			t.Fatalf("update: %v", ans)
		}
	})

	t.Run("edns", func(t *testing.T) {
		q := question("allowed.example", dns.TypeA)
		q.SetEdns0(1232, false)
		ans := h.query(q, "udp")
		opt := ans.IsEdns0()
		if opt == nil || opt.UDPSize() != 1232 || len(answers(ans)) != 2 {
			t.Fatalf("edns: %v", ans)
		}
		q = question("allowed.example", dns.TypeA)
		q.SetEdns0(1232, false)
		q.IsEdns0().SetVersion(1)
		if ans := h.query(q, "udp"); ans.Rcode != dns.RcodeBadVers {
			t.Fatalf("bad version: %v", ans)
		}
	})

	t.Run("tcp", func(t *testing.T) {
		ans := h.query(question("allowed.example", dns.TypeA), "tcp")
		if len(answers(ans)) != 2 {
			t.Fatalf("tcp: %v", ans)
		}
	})

	t.Run("lookup failure", func(t *testing.T) {
		ans := h.query(question("plain.example", dns.TypeA), "udp")
		if ans.Rcode != dns.RcodeNameError {
			t.Fatalf("missing name: %v", ans)
		}
	})
}

func TestDNSAllowAll(t *testing.T) {
	h := newHarness(t, "default: allow-all\nrules:\n  - deny: network\n    id: d\n    hosts: [\"blocked.example\"]\n")
	h.res.set("any.example", "34.100.0.60")
	if ip, ok := h.guestLookup("any.example"); !ok || ip != "34.100.0.60" {
		t.Fatalf("allow-all lookup: %q %v", ip, ok)
	}
	h.waitRecord("allow-all", func(r audit.Record) bool {
		return r.PathType == audit.PathDNS && r.Host == "any.example" && r.RuleID == policy.RulePresetAllowAll
	})
	if ans := h.query(question("blocked.example", dns.TypeA), "udp"); ans.Rcode != dns.RcodeNameError {
		t.Fatalf("deny rule: %v", ans)
	}
}

func TestDNSTruncate(t *testing.T) {
	// A long name, so that 16 records with compression need more than
	// 512 bytes.
	m := question(strings.Repeat("a", 63)+"."+strings.Repeat("b", 63)+"."+strings.Repeat("c", 63)+"."+strings.Repeat("d", 50), dns.TypeA)
	reply := func() *dns.Msg {
		resp := new(dns.Msg)
		resp.SetReply(m)
		resp.Compress = true
		for i := 0; i < 16; i++ {
			resp.Answer = append(resp.Answer, aRecord(m.Question[0].Name, netipFrom(i)))
		}
		return resp
	}
	b := pack(reply(), 512, true)
	if len(b) > 512 {
		t.Fatalf("%d bytes", len(b))
	}
	var out dns.Msg
	if err := out.Unpack(b); err != nil || !out.Truncated || len(out.Answer) >= 16 {
		t.Fatalf("truncated answer: %v %v", out, err)
	}
	// TCP has no limit.
	b = pack(reply(), 512, false)
	if err := out.Unpack(b); err != nil || out.Truncated || len(out.Answer) != 16 {
		t.Fatalf("tcp answer: %v %v", out, err)
	}
}

func FuzzDNS(f *testing.F) {
	for _, m := range []*dns.Msg{
		question("allowed.example", dns.TypeA),
		question("gateway.sandpit.internal", dns.TypeA),
		question("nothere.example", dns.TypeAAAA),
		question("mixed.example", dns.TypeA),
	} {
		b, _ := m.Pack()
		f.Add(b, true)
	}
	for _, m := range []*dns.Msg{
		question("_db._tcp.allowed.example", dns.TypeSRV),
		question("allowed.example", dns.TypeTXT),
		question("allowed.example", dns.TypeMX),
		question("allowed.example", dns.TypeCNAME),
		question("allowed.example", dns.TypeHTTPS),
	} {
		b, _ := m.Pack()
		f.Add(b, false)
	}
	q := question("allowed.example", dns.TypeA)
	q.SetEdns0(4096, true)
	b, _ := q.Pack()
	f.Add(b, false)
	f.Add([]byte{0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, true)

	h := newFuzzGateway(f)
	sb := &Sandbox{ID: "fuzz", Name: "fuzz-box"}
	st := h.state(sb.ID)
	f.Fuzz(func(t *testing.T, b []byte, udp bool) {
		ans := h.answerDNS(context.Background(), sb, st, b, udp)
		if len(ans) == 0 {
			return
		}
		var m dns.Msg
		if err := m.Unpack(ans); err != nil {
			t.Fatalf("the answer does not parse: %v", err)
		}
		if !m.Response {
			t.Fatal("the answer is not a response")
		}
		if udp && len(ans) > dnsUDPMax {
			t.Fatalf("UDP answer of %d bytes", len(ans))
		}
		for _, rr := range m.Answer {
			if rr.Header().Rrtype != m.Question[0].Qtype {
				t.Fatalf("answer record %v for %v", rr, m.Question[0])
			}
			a, ok := rr.(*dns.A)
			if !ok {
				continue
			}
			ip, _ := netip.AddrFromSlice(a.A)
			ip = ip.Unmap()
			if policy.IsPrivate(ip) && ip != netconf.GatewayIP && ip != netconf.HostServicesIP {
				t.Fatalf("private address %s in an answer", ip)
			}
		}
	})
}

// newFuzzGateway makes a gateway with a policy and a fake resolver, with no
// session.
func newFuzzGateway(f *testing.F) *gw {
	dir := f.TempDir()
	path := dir + "/policy.yaml"
	if err := os.WriteFile(path, []byte(testPolicy), 0o600); err != nil {
		f.Fatal(err)
	}
	e, err := policy.NewEngine(policy.Options{Path: path})
	if err != nil {
		f.Fatal(err)
	}
	res := &fakeResolver{m: map[string][]netip.Addr{}}
	res.set("allowed.example", ipAllowed)
	res.set("mixed.example", "127.0.0.1", "34.100.0.30")
	res.srv = map[string][]*net.SRV{"_db._tcp.allowed.example.": {{Target: "allowed.example.", Port: 27017}}}
	res.txt = map[string][]string{"allowed.example.": {"v=1", "\\\x00"}}
	res.mx = map[string][]*net.MX{"allowed.example.": {{Host: "mail.allowed.example.", Pref: 10}}}
	res.cname = map[string]string{"allowed.example.": "other.example."}
	g, err := New(Options{Policy: e, Resolver: res})
	if err != nil {
		f.Fatal(err)
	}
	return g.impl
}

// A DNS query that the organisation policy refuses gets the rule of the
// organisation in its record, not the default of the preset.
func TestDNSOrgRuleID(t *testing.T) {
	h := newHarness(t, "default: allow-all\n")
	h.res.set("allowed.example", "34.100.0.60")
	h.res.set("other.example", "34.100.0.61")
	h.res.set("bad.example", "34.100.0.62")
	wantRecord := func(name, ruleID, reason string) {
		t.Helper()
		if ans := h.query(question(name, dns.TypeA), "udp"); ans.Rcode != dns.RcodeNameError {
			t.Fatalf("%s: %v", name, ans)
		}
		r := h.waitRecord(name, func(r audit.Record) bool {
			return r.PathType == audit.PathDNS && r.Host == name && r.Decision == "deny" && r.RuleID == ruleID
		})
		if !strings.Contains(r.Reason, reason) {
			t.Errorf("%s: reason %q", name, r.Reason)
		}
	}

	if err := h.engine.SetOrg(&policy.Org{State: policy.OrgInvalid}); err != nil {
		t.Fatal(err)
	}
	wantRecord("allowed.example", policy.RuleOrgInvalid, "organisation policy is not valid")

	if err := h.engine.SetOrg(&policy.Org{State: policy.OrgActive, Mode: policy.OrgModeClosed, Rules: []policy.Rule{
		{ID: "allowed", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"allowed.example"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if ip, ok := h.guestLookup("allowed.example"); !ok || ip != "34.100.0.60" {
		t.Fatalf("org allow rule: %q %v", ip, ok)
	}
	wantRecord("other.example", policy.RuleOrgNotAllowed, "no rule of the organisation policy")

	if err := h.engine.SetOrg(&policy.Org{State: policy.OrgActive, Mode: policy.OrgModeOpen, Rules: []policy.Rule{
		{ID: "bad", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"bad.example"}},
	}}); err != nil {
		t.Fatal(err)
	}
	wantRecord("bad.example", "org-bad", "rule org-bad denies")
	if ip, ok := h.guestLookup("other.example"); !ok || ip != "34.100.0.61" {
		t.Fatalf("open mode: %q %v", ip, ok)
	}
}
