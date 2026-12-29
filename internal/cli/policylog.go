package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/recordrule"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// maxLogRecords is the largest number of records that the daemon gives in
// one answer of GET /v1/policy/log.
const maxLogRecords = 10000

// logFilter is the filter of policy log --dest and --rule. The daemon
// filters the history. The CLI filters the records of the event stream, and
// the history of a daemon that is older than these filters.
type logFilter struct {
	dest func(host, ip string, port uint16) bool
	rule string
}

// newLogFilter returns the filter for --dest and --rule. It returns dest as
// a host pattern: a URL gives its host and port.
func newLogFilter(dest, rule string) (*logFilter, string, error) {
	f := &logFilter{rule: strings.TrimSpace(rule)}
	if dest = strings.TrimSpace(dest); dest != "" {
		if h, _, err := urlTarget(dest); err != nil {
			return nil, "", fmt.Errorf("bad --dest: %w", err)
		} else if h != "" {
			dest = h
		}
		var err error
		if f.dest, err = policy.DestMatcher(dest); err != nil {
			return nil, "", fmt.Errorf("bad --dest: %w", err)
		}
	}
	return f, dest, nil
}

func (f *logFilter) match(host, ip string, port int, rule string) bool {
	if f.rule != "" && rule != f.rule {
		return false
	}
	return f.dest == nil || f.dest(host, ip, uint16(port))
}

func (f *logFilter) record(r api.NetworkRecord) bool {
	return f.match(r.Host, str(r.Ip), r.Port, r.RuleId)
}

// ocsf tells if an OCSF record of a network decision matches. A record of a
// DNS query has the name in query, and no destination.
func (f *logFilter) ocsf(raw []byte) bool {
	if f.rule == "" && f.dest == nil {
		return true
	}
	var r struct {
		Dst struct {
			Hostname string `json:"hostname"`
			IP       string `json:"ip"`
			Port     int    `json:"port"`
		} `json:"dst_endpoint"`
		Query struct {
			Hostname string `json:"hostname"`
		} `json:"query"`
		Rule struct {
			UID string `json:"uid"`
		} `json:"firewall_rule"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return false
	}
	host, port := r.Dst.Hostname, r.Dst.Port
	if r.Query.Hostname != "" {
		host, port = r.Query.Hostname, 53
	}
	return f.match(host, r.Dst.IP, port, r.Rule.UID)
}

// ocsfHistory filters the history of policy log --format ocsf.
type ocsfHistory struct {
	filter *logFilter
	// skip shows no record of the history (--limit 0).
	skip bool
	// records counts the records that the daemon sent and that match.
	records int
}

// lines returns a function that gives each record that matches to fn.
func (h *ocsfHistory) lines(fn func([]byte) error) func([]byte) error {
	return func(line []byte) error {
		if !h.filter.ocsf(line) {
			return nil
		}
		h.records++
		if h.skip {
			return nil
		}
		return fn(line)
	}
}

// parseDays reads a duration that can start with a number of days, for
// example 2d or 1d12h.
func parseDays(s string) (time.Duration, error) {
	n, rest, ok := strings.Cut(s, "d")
	if !ok {
		return time.ParseDuration(s)
	}
	days, err := strconv.ParseFloat(n, 64)
	if err != nil || !(days >= 0 && days <= 36500) {
		return 0, fmt.Errorf("bad number of days %q", n)
	}
	d := time.Duration(days * float64(24*time.Hour))
	if rest == "" {
		return d, nil
	}
	r, err := time.ParseDuration(rest)
	if err != nil || r < 0 {
		return 0, fmt.Errorf("bad duration %q", rest)
	}
	return d + r, nil
}

// recordTime returns the time of a record for a table: the time of day, with
// the date when the record is of another day.
func recordTime(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() != now.Year() || t.YearDay() != now.YearDay() {
		return t.Format("2006-01-02 15:04:05")
	}
	return t.Format("15:04:05")
}

// warnNoSandbox tells that no sandbox has the name, for a log with no
// record. The user can have made a typing error.
func (a *app) warnNoSandbox(ctx context.Context, c *client.Client, name string) {
	if noSandbox(ctx, c, name) {
		a.warnf("no sandbox has the name %s, and the log has no record of it. List the sandboxes: %s", clean(name), a.sandpitCmd("ls"))
	}
}

// noSandbox tells if the daemon has no sandbox with the name. An empty name
// is for all sandboxes.
func noSandbox(ctx context.Context, c *client.Client, name string) bool {
	if name == "" {
		return false
	}
	_, err := c.GetSandbox(ctx, name)
	return client.IsNotFound(err)
}

// noteManyHosts tells that the log has records with only a number, and not
// the host, for the same query. A record that the user looks for with --dest
// can be one of them.
func (a *app) noteManyHosts(ctx context.Context, c *client.Client, p api.GetPolicyLogParams, f *logFilter) {
	if a.quiet || f.dest == nil || f.dest(audit.ManyHosts, "", 0) {
		return // With "**" and "*", the output has them.
	}
	dest := str(p.Host)
	p.Host, p.Limit = ptr(audit.ManyHosts), ptr(maxLogRecords)
	records, err := c.PolicyLog(ctx, &p)
	if err != nil {
		return // A daemon that is older than these records refuses the host.
	}
	n := 0
	for _, r := range records {
		// A daemon that is older than the filter gives all records.
		if r.Host == audit.ManyHosts && (f.rule == "" || r.RuleId == f.rule) {
			n += recordCount(r)
		}
	}
	if n == 0 {
		return
	}
	stands := fmt.Sprintf("%d records", n)
	if n == 1 {
		stands = "1 record"
	}
	a.infof("\nThe log also has only the number of %s, and not the hosts, because a sandbox made too many. Some can be for %s. To see them, run: %s",
		stands, clean(dest), a.sandpitCmd("policy log --dest '"+audit.ManyHosts+"'"))
}

// logGroup is a line of policy log --summary: the records with the same
// sandbox, decision, destination and rule. A summary record of the daemon
// counts for all records that it stands for.
type logGroup struct {
	Sandbox       string    `json:"sandbox"`
	Decision      string    `json:"decision"`
	Host          string    `json:"host"`
	Port          int       `json:"port"`
	RuleID        string    `json:"rule_id"`
	Count         int       `json:"count"`
	First         time.Time `json:"first"`
	Last          time.Time `json:"last"`
	BytesSent     int64     `json:"bytes_sent"`
	BytesReceived int64     `json:"bytes_received"`

	// rec is the newest record of the group.
	rec api.NetworkRecord
}

// recordHost returns the host of a record, or its address.
func recordHost(r api.NetworkRecord) string {
	if r.Host != "" {
		return r.Host
	}
	return str(r.Ip)
}

// groupRecords puts the records into groups: the denied ones first, then the
// ones with the most records.
func groupRecords(records []api.NetworkRecord) []*logGroup {
	type key struct {
		sandbox, decision, host string
		port                    int
		rule                    string
	}
	byKey := map[key]*logGroup{}
	out := []*logGroup{}
	for _, r := range records {
		k := key{r.Sandbox, string(r.Decision), recordHost(r), r.Port, r.RuleId}
		g := byKey[k]
		if g == nil {
			g = &logGroup{Sandbox: k.sandbox, Decision: k.decision, Host: k.host, Port: k.port, RuleID: k.rule, First: recordStart(r), Last: r.Time, rec: r}
			byKey[k] = g
			out = append(out, g)
		}
		g.Count += recordCount(r)
		g.BytesSent += num(r.BytesSent)
		g.BytesReceived += num(r.BytesReceived)
		if t := recordStart(r); t.Before(g.First) {
			g.First = t
		}
		if !r.Time.Before(g.Last) {
			g.Last, g.rec = r.Time, r
		}
	}
	slices.SortStableFunc(out, func(a, b *logGroup) int {
		if a.Decision != b.Decision {
			return -strings.Compare(a.Decision, b.Decision)
		}
		return b.Count - a.Count
	})
	return out
}

// recordCount returns the number of records that a record stands for: more
// than one for some summary records.
func recordCount(r api.NetworkRecord) int {
	if r.Count == nil {
		return 1
	}
	return max(*r.Count, 1)
}

// recordStart returns the time of a record, or of the first record that a
// summary record stands for.
func recordStart(r api.NetworkRecord) time.Time {
	if r.Since == nil || r.Since.After(r.Time) {
		return r.Time
	}
	return *r.Since
}

func num(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// maxAllowHints is the largest number of commands under a summary.
const maxAllowHints = 5

// printLogSummary writes the summary of the policy log.
func (a *app) printLogSummary(records []api.NetworkRecord) error {
	groups := groupRecords(records)
	if a.jsonOut() {
		return a.printJSON(groups)
	}
	now := time.Now()
	t := newTable(a.out, "COUNT", "DECISION", "SANDBOX", "HOST", "PORT", "RULE", "LAST", "SENT", "RECEIVED")
	for _, g := range groups {
		t.row(strconv.Itoa(g.Count), g.Decision, g.Sandbox, g.Host, strconv.Itoa(g.Port), g.RuleID, recordTime(g.Last, now), humanSize(g.BytesSent), humanSize(g.BytesReceived))
	}
	if err := t.flush(); err != nil {
		return err
	}
	if slices.ContainsFunc(groups, func(g *logGroup) bool { return g.Host == audit.ManyHosts }) {
		a.infof("\nThe host %s stands for more than one host. The sandbox made too many records, so the log has only their number.", audit.ManyHosts)
	}
	// A denied name and the denied connection to it need one command: the
	// one of the connection, which has the port.
	type dest struct{ sandbox, host string }
	connected := map[dest]bool{}
	// The last time that a rule allowed a connection to a host and port.
	type port struct {
		dest
		port int
	}
	allowed := map[port]time.Time{}
	for _, g := range groups {
		if p := (port{dest{g.Sandbox, g.Host}, g.Port}); g.Decision == string(api.NetworkRecordDecisionAllow) && g.Last.After(allowed[p]) {
			allowed[p] = g.Last
		}
		if g.Decision == string(api.NetworkRecordDecisionDeny) && g.rec.PathType != api.PathTypeDns && a.allowHint(g.rec).isCommand {
			connected[dest{g.Sandbox, g.Host}] = true
		}
	}
	n := 0
	seen := map[string]bool{}
	for _, g := range groups {
		h := a.allowHint(g.rec)
		if g.Decision != string(api.NetworkRecordDecisionDeny) || !h.isCommand || seen[h.text] || n == maxAllowHints ||
			g.rec.PathType == api.PathTypeDns && connected[dest{g.Sandbox, g.Host}] {
			continue
		}
		// The user allowed the host after the last denied connection. For a
		// request that the gateway denied in an allowed connection, the
		// command stays necessary.
		if g.rec.RuleId != policy.RuleHTTPNarrowed && !strings.HasPrefix(g.rec.RuleId, "r-") && g.rec.PathType != api.PathTypeIntercepted &&
			allowed[port{dest{g.Sandbox, g.Host}, g.Port}].After(g.Last) {
			continue
		}
		if n == 0 {
			a.infof("\nTo allow a destination, run one of these commands:")
		}
		seen[h.text] = true
		n++
		a.infof("  %s", h.text)
	}
	return nil
}

// allowHint tells what the user can do about a denied record.
type allowHint struct {
	// text is a command, or a sentence when no command can help.
	text      string
	isCommand bool
	// group is the command that allows a group of hosts, or empty.
	group string
	// groupName is the name of this group.
	groupName string
}

// allowHint returns the command that allows the destination of a denied
// record. The rules are the ones of the block page of the gateway. The guest
// chooses the host, so a host with a character that has a meaning in a shell
// gives no command.
func (a *app) allowHint(r api.NetworkRecord) allowHint {
	scope := ""
	if r.Sandbox != "" {
		scope = " --sandbox " + shellquote.Word(r.Sandbox)
	}
	host, port := recordHost(r), r.Port
	dns := r.PathType == api.PathTypeDns
	target := hostArgument(host, port, dns)
	network := allowHint{text: a.sandpitCmd("policy allow network " + target + scope), isCommand: true}
	switch id := r.RuleId; {
	case str(r.Kind) != "" && str(r.Kind) != "network":
		return allowHint{text: "See the record: " + a.sandpitCmd("policy log --decision deny"+scope)}
	case r.PathType == api.PathTypeUdp || r.PathType == api.PathTypeIcmp:
		return allowHint{text: "No rule can allow UDP or ping."}
	case strings.HasPrefix(id, "org:") || strings.HasPrefix(id, "org-"):
		return allowHint{text: "The organisation policy denies it. Ask your administrator."}
	case host == audit.ManyHosts:
		return allowHint{text: "The log has only the number of these records, because the sandbox made too many."}
	case target == "":
		return allowHint{text: "The name of the host is not valid for a rule."}
	case id == policy.RuleHTTPNarrowed:
		cmd := "policy allow http " + target + " --method " + httpMethod(str(r.Method))
		if p := policy.PathPattern(str(r.Path)); p != "" {
			cmd += " --path " + shellquote.Word(p)
		}
		return allowHint{text: a.sandpitCmd(cmd + scope), isCommand: true}
	case id == policy.RulePrivateAddress:
		ip, _ := netip.ParseAddr(host)
		ip = ip.Unmap()
		switch {
		case r.PathType == api.PathTypeMcp && ip.IsLoopback():
			// The MCP gateway connects from the host.
			return network
		case r.PathType == api.PathTypeMcp && ip.IsUnspecified():
			loop := "127.0.0.1"
			if ip.Is6() {
				loop = "::1"
			}
			addr := hostArgument(loop, port, false)
			return allowHint{text: "No rule can allow this address. Use " + addr + " in the URL of the MCP server, and run: " + a.sandpitCmd("policy allow network "+addr+scope)}
		case host == "localhost" || strings.HasSuffix(host, ".localhost") || ip.IsLoopback() || ip.IsUnspecified():
			return allowHint{text: "The address is the sandbox itself. For a service on the host, use " + netconf.HostName + "."}
		case !policy.AnyRuleHelps(str(r.Reason)):
			return allowHint{text: "The DNS server or the hosts file of your computer gives an address for this name that no rule can allow. A block list often does this. To use the name, change it there."}
		case ip.IsPrivate():
			return network
		}
		return allowHint{text: "The address is in a blocked range. Only a rule with the IP address can allow it."}
	case policy.AllowRuleHelps(id):
		if g := recordrule.AllowGroup(r); g != "" {
			network.groupName = g
			network.group = a.sandpitCmd("policy allow group " + g + scope)
		}
		return network
	case id == policy.RuleHostServices:
		return network
	case strings.HasPrefix(id, "r-"):
		return allowHint{text: a.sandpitCmd("policy rm " + shellquote.Word(id)), isCommand: true}
	}
	return allowHint{text: "See the reason: " + a.sandpitCmd("policy log --decision deny"+scope)}
}

// httpMethod returns a method for a rule. ANY stands for a method that a
// rule cannot have.
func httpMethod(m string) string {
	if slices.Contains([]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE"}, m) {
		return m
	}
	return "ANY"
}

// hostArgument returns the host and the port as an argument for a rule, or
// "" when a rule cannot have the host. The record of a DNS query does not
// have the port of the destination.
func hostArgument(host string, port int, dns bool) string {
	if _, err := netip.ParseAddr(host); err != nil && (strings.Trim(host, hostNameChars) != "" || host == "" || host[0] == '-') {
		return ""
	}
	if dns || port == 0 {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// hostNameChars are the characters of a host name in a rule. A shell does
// not change them.
const hostNameChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_"

// optSize returns a size of a record, or "" when the record has none.
func optSize(n *int64) string {
	if n == nil {
		return ""
	}
	return humanSize(*n)
}

// optDuration returns the duration of a record, or "" when the record has
// none.
func optDuration(ms *int64) string {
	if ms == nil {
		return ""
	}
	return openTime(*ms)
}
