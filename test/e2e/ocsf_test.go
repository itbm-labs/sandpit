//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of this file check the OCSF export (docs/network-policy.md,
// "OCSF export") against a real daemon. The unit tests of internal/ocsf
// check each record against the OCSF schema.

// ocsfRecord holds the OCSF fields that the tests read.
type ocsfRecord struct {
	ClassUID      int    `json:"class_uid"`
	ActivityID    int    `json:"activity_id"`
	TypeUID       int    `json:"type_uid"`
	Time          int64  `json:"time"`
	ActionID      int    `json:"action_id"`
	DispositionID int    `json:"disposition_id"`
	StatusDetail  string `json:"status_detail"`
	RcodeID       *int   `json:"rcode_id"`
	Metadata      struct {
		Version string `json:"version"`
		LogName string `json:"log_name"`
		Code    string `json:"event_code"`
		Seq     int64  `json:"sequence"`
		Product struct {
			Name string `json:"name"`
		} `json:"product"`
		Profiles []string `json:"profiles"`
	} `json:"metadata"`
	Device struct {
		Hostname string `json:"hostname"`
	} `json:"device"`
	Src struct {
		Name string `json:"name"`
	} `json:"src_endpoint"`
	Dst struct {
		Hostname string `json:"hostname"`
		IP       string `json:"ip"`
		Port     int    `json:"port"`
	} `json:"dst_endpoint"`
	Rule struct {
		UID string `json:"uid"`
	} `json:"firewall_rule"`
	Query struct {
		Hostname string `json:"hostname"`
	} `json:"query"`
	Answers []struct {
		Rdata string `json:"rdata"`
	} `json:"answers"`
	Application struct {
		Name string `json:"name"`
	} `json:"application"`
}

// parseOCSFLine decodes one line of OCSF output, and checks the fields
// that all records have.
func parseOCSFLine(t testing.TB, line string) ocsfRecord {
	t.Helper()
	var r ocsfRecord
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		t.Fatalf("a line is not an OCSF record: %v\n%s", err, line)
	}
	if r.Metadata.Version != "1.10.0" || r.Metadata.Product.Name != "Sandpit" || r.Time <= 0 || r.TypeUID != r.ClassUID*100+r.ActivityID {
		t.Errorf("record with bad common fields: %s", line)
	}
	if r.Device.Hostname == "" {
		t.Errorf("record without device.hostname: %s", line)
	}
	for _, c := range line {
		if unicode.IsControl(c) {
			t.Errorf("record with a raw control character: %q", line)
			break
		}
	}
	return r
}

// ocsfPolicyLog returns the records of "sandpit policy log --format ocsf".
func (d *Daemon) ocsfPolicyLog(t testing.TB, args ...string) []ocsfRecord {
	t.Helper()
	r := d.MustRun(t, append([]string{"policy", "log", "--format", "ocsf", "--limit", "5000"}, args...)...)
	var recs []ocsfRecord
	for _, l := range strings.Split(r.Stdout, "\n") {
		if l != "" {
			recs = append(recs, parseOCSFLine(t, l))
		}
	}
	return recs
}

func TestPolicyLogOCSF(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	id := strings.TrimPrefix(UniqueName("x"), "x-")
	proxyHost := "ocsf-proxy-" + id + ".example.com"
	dnsHost := "ocsf-dns-" + id + ".example.com"

	// A denied request through the proxy, a denied DNS name and an
	// allowed DNS name.
	d.Get(t, sb.Name, fetch{URL: "https://" + proxyHost + "/"})
	d.wantNXDOMAIN(t, sb.Name, dnsHost)
	rule := d.addRule(t, "allow", "network", "www.example.com", "--sandbox", sb.Name)
	// The allow record does not need an answer from the upstream DNS
	// server.
	d.nslookup(t, sb.Name, "www.example.com")
	d.waitRecord(t, sb.Name, recordMatch{Host: proxyHost, Decision: "deny", RuleID: "preset:default-deny", PathType: "forward"})
	d.waitRecord(t, sb.Name, recordMatch{Host: dnsHost, Decision: "deny", RuleID: "preset:default-deny", PathType: "dns"})
	d.waitRecord(t, sb.Name, recordMatch{Host: "www.example.com", Decision: "allow", RuleID: rule.Id, PathType: "dns"})

	recs := d.ocsfPolicyLog(t, "--sandbox", sb.Name)
	var proxyDeny, dnsDeny, dnsAllow bool
	for _, r := range recs {
		if r.Src.Name != sb.Name {
			t.Errorf("policy log --sandbox %s gave a record of %q", sb.Name, r.Src.Name)
		}
		if r.Metadata.LogName != "policy-log" || !slices.Contains(r.Metadata.Profiles, "security_control") {
			t.Errorf("record metadata = %+v", r.Metadata)
		}
		switch {
		case r.Dst.Hostname == proxyHost:
			proxyDeny = true
			if (r.ClassUID != 4001 && r.ClassUID != 4002) || r.ActionID != 2 || r.DispositionID != 2 || r.Rule.UID != "preset:default-deny" || r.Dst.Port != 443 {
				t.Errorf("proxy deny record = %+v", r)
			}
		case r.ClassUID == 4003 && r.Query.Hostname == dnsHost:
			dnsDeny = true
			if r.ActionID != 2 || r.RcodeID == nil || *r.RcodeID != 3 || r.Rule.UID != "preset:default-deny" {
				t.Errorf("DNS deny record = %+v", r)
			}
		case r.ClassUID == 4003 && r.Query.Hostname == "www.example.com" && r.ActionID == 1:
			dnsAllow = true
			if r.RcodeID == nil || *r.RcodeID != 0 || r.Rule.UID != rule.Id {
				t.Errorf("DNS allow record = %+v", r)
			}
			for _, a := range r.Answers {
				if net.ParseIP(a.Rdata) == nil {
					t.Errorf("DNS allow record with a bad answer: %+v", r)
				}
			}
		}
	}
	if !proxyDeny || !dnsDeny || !dnsAllow {
		t.Errorf("records: proxy deny %v, DNS deny %v, DNS allow %v; %d records", proxyDeny, dnsDeny, dnsAllow, len(recs))
	}

	// The decision filter.
	for _, r := range d.ocsfPolicyLog(t, "--sandbox", sb.Name, "--decision", "deny") {
		if r.ActionID != 2 {
			t.Errorf("--decision deny gave a record with action_id %d", r.ActionID)
		}
	}
	// The limit keeps the newest records.
	if recs := d.ocsfPolicyLog(t, "--sandbox", sb.Name, "--limit", "1"); len(recs) != 1 {
		t.Errorf("--limit 1 gave %d records", len(recs))
	}

	// The SDK gives the same stream.
	sandbox := sb.Name
	rc, err := d.Client().PolicyLogOCSF(context.Background(), &api.GetPolicyLogOCSFParams{Sandbox: &sandbox})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	n := 0
	sc := bufio.NewScanner(rc)
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		if sc.Text() != "" {
			parseOCSFLine(t, sc.Text())
			n++
		}
	}
	if err := sc.Err(); err != nil || n == 0 {
		t.Errorf("SDK stream: %d records, %v", n, err)
	}

	// A bad format is a usage error.
	if r := d.Run(t, "policy", "log", "--format", "xml"); r.Code != 125 {
		t.Errorf("policy log --format xml: %s", r)
	}
}

// eventsCommand is a "sandpit system events" command that runs in the
// background. It sends each output line to lines. Stop it with stop.
type eventsCommand struct {
	cmd    *exec.Cmd
	lines  chan string
	stderr *lockedBuilder
	done   chan struct{}
}

// lockedBuilder is a strings.Builder for the stderr of a running command.
type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuilder) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (d *Daemon) startEvents(t testing.TB, args ...string) *eventsCommand {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	t.Cleanup(cancel)
	cmd := d.Command(ctx, append([]string{"system", "events"}, args...)...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	ec := &eventsCommand{cmd: cmd, lines: make(chan string, 1000), stderr: &lockedBuilder{}, done: make(chan struct{})}
	cmd.Stderr = ec.stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(ec.done)
		defer close(ec.lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			ec.lines <- sc.Text()
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return ec
}

// wait reads lines until match returns true. It calls trigger at the start
// and every 2 seconds, because the command can open the stream after the
// first trigger.
func (ec *eventsCommand) wait(t testing.TB, what string, trigger func(), match func(line string) bool) {
	t.Helper()
	deadline := time.After(recordTimeout)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	trigger()
	for {
		select {
		case l, ok := <-ec.lines:
			if !ok {
				t.Fatalf("system events ended before %s; stderr:\n%s", what, ec.stderr.String())
			}
			if match(l) {
				return
			}
		case <-tick.C:
			trigger()
		case <-deadline:
			t.Fatalf("system events showed no %s in %v; stderr:\n%s", what, recordTimeout, ec.stderr.String())
		}
	}
}

// stop sends SIGINT and returns the exit code. The command must stop in 15
// seconds.
func (ec *eventsCommand) stop(t testing.TB) int {
	t.Helper()
	if err := ec.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	go func() {
		for range ec.lines {
		}
	}()
	select {
	case <-ec.done:
	case <-time.After(15 * time.Second):
		t.Fatalf("system events does not stop at SIGINT; stderr:\n%s", ec.stderr.String())
	}
	err := ec.cmd.Wait()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	default:
		t.Fatalf("system events: %v", err)
		return -1
	}
}

func TestSystemEventsOCSF(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	id := strings.TrimPrefix(UniqueName("x"), "x-")

	t.Run("ocsf", func(t *testing.T) {
		ec := d.startEvents(t, "--format", "ocsf", "--sandbox", sb.Name, "--type", "network.decision,sandbox.state")
		host := "ocsf-event-" + id + ".example.com"
		var lastSeq int64
		ec.wait(t, "the OCSF record of the deny", func() {
			d.Get(t, sb.Name, fetch{URL: "https://" + host + "/"})
		}, func(l string) bool {
			r := parseOCSFLine(t, l)
			if r.Metadata.LogName != "events" || r.Metadata.Seq <= lastSeq {
				t.Errorf("event record metadata = %+v (last sequence %d)", r.Metadata, lastSeq)
			}
			lastSeq = r.Metadata.Seq
			if r.ClassUID != 4001 && r.ClassUID != 4002 && r.ClassUID != 4003 && r.ClassUID != 6002 {
				t.Errorf("--type network.decision,sandbox.state gave class %d: %s", r.ClassUID, l)
			}
			if r.Src.Name != "" && r.Src.Name != sb.Name || r.Application.Name != "" && r.Application.Name != sb.Name {
				t.Errorf("--sandbox %s gave a record of another sandbox: %s", sb.Name, l)
			}
			return r.Dst.Hostname == host && r.ActionID == 2 && r.Metadata.Code == "network.decision" && r.Rule.UID == "preset:default-deny"
		})
		stopped := false
		ec.wait(t, "the OCSF record of the stop", func() {
			if !stopped {
				d.MustRun(t, "stop", sb.Name)
				stopped = true
			}
		}, func(l string) bool {
			r := parseOCSFLine(t, l)
			return r.ClassUID == 6002 && r.ActivityID == 4 && r.Application.Name == sb.Name && r.Metadata.Code == "sandbox.state"
		})
		if code := ec.stop(t); code != 0 {
			t.Errorf("system events --format ocsf: exit %d at SIGINT; stderr:\n%s", code, ec.stderr.String())
		}
		d.MustRun(t, "start", sb.Name)
	})

	t.Run("sandpit", func(t *testing.T) {
		ec := d.startEvents(t, "--sandbox", sb.Name, "--type", "network.decision")
		host := "sandpit-event-" + id + ".example.com"
		ec.wait(t, "the event of the deny", func() {
			d.Get(t, sb.Name, fetch{URL: "https://" + host + "/"})
		}, func(l string) bool {
			var ev api.Event
			if err := json.Unmarshal([]byte(l), &ev); err != nil {
				t.Fatalf("a line is not an event: %v\n%s", err, l)
			}
			if ev.Type != "network.decision" || ev.Seq <= 0 {
				t.Errorf("event = %s", l)
			}
			return fmt.Sprint(ev.Data["host"]) == host
		})
		if code := ec.stop(t); code != 0 {
			t.Errorf("system events: exit %d at SIGINT; stderr:\n%s", code, ec.stderr.String())
		}
	})

	if r := d.Run(t, "system", "events", "--format", "table"); r.Code != 125 {
		t.Errorf("system events --format table: %s", r)
	}
}
