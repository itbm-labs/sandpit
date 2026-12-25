//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of this file check the event sinks (docs/event-sinks.md)
// against a real daemon. The collectors run in the test process on
// loopback addresses: a syslog server over TCP, an OTLP collector over
// HTTP and over gRPC, and an HTTP endpoint for JSON lines. The jsonl sink
// writes a file of the test.

// sinkTimeout is the longest wait for a record at a collector. A sink
// sends a batch 1 second after its first event.
const sinkTimeout = 30 * time.Second

// sinkHTTPRequest is one request that an HTTP collector got.
type sinkHTTPRequest struct {
	path        string
	contentType string
	header      http.Header
	body        []byte
}

// sinkHTTPCollector is a TLS server that keeps each POST request. It
// answers OTLP requests with an empty answer of the same encoding, and
// each other request with 200.
type sinkHTTPCollector struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []sinkHTTPRequest
}

func newSinkHTTPCollector(t *testing.T) *sinkHTTPCollector {
	t.Helper()
	c := &sinkHTTPCollector{}
	c.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil || r.Method != http.MethodPost {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		c.got = append(c.got, sinkHTTPRequest{path: r.URL.Path, contentType: r.Header.Get("Content-Type"), header: r.Header.Clone(), body: body})
		c.mu.Unlock()
		switch r.Header.Get("Content-Type") {
		case "application/x-protobuf":
			w.Header().Set("Content-Type", "application/x-protobuf")
		case "application/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{}"))
		}
	}))
	c.srv.StartTLS()
	t.Cleanup(c.srv.Close)
	return c
}

// url returns the https URL of the collector with path.
func (c *sinkHTTPCollector) url(path string) string { return c.srv.URL + path }

// requests returns a copy of the requests to path.
func (c *sinkHTTPCollector) requests(path string) []sinkHTTPRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []sinkHTTPRequest
	for _, r := range c.got {
		if r.path == path {
			out = append(out, r)
		}
	}
	return out
}

// count returns the number of requests.
func (c *sinkHTTPCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.got)
}

// writeCA writes the certificate of the collector to a PEM file for
// tls_ca_file. httptest gives each TLS server the same self-signed
// certificate for 127.0.0.1.
func (c *sinkHTTPCollector) writeCA(t *testing.T, path string) {
	t.Helper()
	b := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.srv.Certificate().Raw})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// sinkGRPCCall is one Export call that the gRPC collector got.
type sinkGRPCCall struct {
	md      metadata.MD
	records []*logspb.LogRecord
}

// sinkGRPCCollector is a gRPC server with the OTLP logs service, with no
// TLS (the sink uses http:// for a loopback address).
type sinkGRPCCollector struct {
	collogspb.UnimplementedLogsServiceServer
	addr string
	mu   sync.Mutex
	got  []sinkGRPCCall
}

func newSinkGRPCCollector(t *testing.T) *sinkGRPCCollector {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &sinkGRPCCollector{addr: ln.Addr().String()}
	srv := grpc.NewServer()
	collogspb.RegisterLogsServiceServer(srv, c)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return c
}

// Export implements the LogsService.
func (c *sinkGRPCCollector) Export(ctx context.Context, req *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	c.mu.Lock()
	c.got = append(c.got, sinkGRPCCall{md: md.Copy(), records: otlpRecords(req)})
	c.mu.Unlock()
	return &collogspb.ExportLogsServiceResponse{}, nil
}

// calls returns a copy of the calls.
func (c *sinkGRPCCollector) calls() []sinkGRPCCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got)
}

// sinkSyslogCollector is a syslog server over TCP with octet counting
// (RFC 6587).
type sinkSyslogCollector struct {
	addr string
	mu   sync.Mutex
	got  []string
}

func newSinkSyslogCollector(t *testing.T) *sinkSyslogCollector {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &sinkSyslogCollector{addr: ln.Addr().String()}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go c.serve(conn)
		}
	}()
	return c
}

// serve reads the frames of one connection: the length in decimal
// digits, a space and the message.
func (c *sinkSyslogCollector) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		digits, err := r.ReadString(' ')
		if err != nil {
			return
		}
		n, err := strconv.Atoi(strings.TrimSuffix(digits, " "))
		if err != nil || n <= 0 || n > 1<<20 {
			return
		}
		msg := make([]byte, n)
		if _, err := io.ReadFull(r, msg); err != nil {
			return
		}
		c.mu.Lock()
		c.got = append(c.got, string(msg))
		c.mu.Unlock()
	}
}

// messages returns a copy of the messages.
func (c *sinkSyslogCollector) messages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got)
}

// syslogMessage is an RFC 5424 message of a syslog sink.
type syslogMessage struct {
	pri, app, msgID string
	msg             string
}

// parseSyslog splits an RFC 5424 message of the sink: "<PRI>1 TIMESTAMP
// HOSTNAME APP-NAME PROCID MSGID - MSG".
func parseSyslog(s string) (syslogMessage, error) {
	f := strings.SplitN(s, " ", 8)
	if len(f) != 8 || !strings.HasSuffix(f[0], ">1") || f[6] != "-" {
		return syslogMessage{}, fmt.Errorf("not an RFC 5424 message of the sink: %q", s)
	}
	return syslogMessage{pri: strings.TrimSuffix(f[0], "1"), app: f[3], msgID: f[5], msg: f[7]}, nil
}

// otlpRecords returns the log records of an OTLP request.
func otlpRecords(req *collogspb.ExportLogsServiceRequest) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, rl := range req.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			out = append(out, sl.GetLogRecords()...)
		}
	}
	return out
}

// otlpAttr returns the string value of an attribute of a log record.
func otlpAttr(lr *logspb.LogRecord, key string) string {
	for _, kv := range lr.GetAttributes() {
		if kv.GetKey() == key {
			return kv.GetValue().GetStringValue()
		}
	}
	return ""
}

// decodeOTLPRequest decodes the body of an OTLP request over HTTP.
func decodeOTLPRequest(r sinkHTTPRequest) (*collogspb.ExportLogsServiceRequest, error) {
	var req collogspb.ExportLogsServiceRequest
	var err error
	switch r.contentType {
	case "application/x-protobuf":
		err = proto.Unmarshal(r.body, &req)
	case "application/json":
		err = protojson.Unmarshal(r.body, &req)
	default:
		err = fmt.Errorf("content type %q", r.contentType)
	}
	return &req, err
}

// sinkRecord is a record of the sandpit format.
type sinkRecord struct {
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	Sandbox string          `json:"sandbox"`
	Data    json.RawMessage `json:"data"`
}

// tokenRecord tells if a record of the sandpit format is the token event
// of the token name.
func tokenRecord(line, name string) bool {
	var r sinkRecord
	if json.Unmarshal([]byte(line), &r) != nil || r.Type != "token" {
		return false
	}
	var d struct {
		Name string `json:"name"`
	}
	return json.Unmarshal(r.Data, &d) == nil && d.Name == name
}

// decisionRecord tells if a record of the sandpit format is a denied
// network decision for host.
func decisionRecord(line, host string) bool {
	var r sinkRecord
	if json.Unmarshal([]byte(line), &r) != nil || r.Type != "network.decision" {
		return false
	}
	var d struct {
		Host     string `json:"host"`
		Decision string `json:"decision"`
	}
	return json.Unmarshal(r.Data, &d) == nil && d.Host == host && d.Decision == "deny"
}

// sinkSecretValue returns a value that the test can find in any output.
func sinkSecretValue(t *testing.T, prefix string) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return prefix + hex.EncodeToString(b)
}

// eventSinks returns the sinks of GET /v1/system/sinks by name.
func (d *Daemon) eventSinks(t *testing.T) map[string]api.EventSink {
	t.Helper()
	list, err := d.Client().EventSinks(Context(t))
	if err != nil {
		t.Fatalf("list the event sinks: %v", err)
	}
	out := make(map[string]api.EventSink, len(list))
	for _, s := range list {
		out[s.Name] = s
	}
	return out
}

// newToken makes an API token, so that each sink gets a token event.
func (d *Daemon) newToken(t *testing.T) string {
	t.Helper()
	name := UniqueName("sinks")
	eph := true
	if _, err := d.Client().CreateToken(Context(t), api.TokenCreate{Name: name, Scope: api.TokenScopeRead, Ephemeral: &eph}); err != nil {
		t.Fatalf("create the token %s: %v", name, err)
	}
	return name
}

// sinkFileLines returns the lines of a file, or none when it does not exist.
func sinkFileLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestEventSinks(t *testing.T) {
	dir := t.TempDir()
	otlpHTTP := newSinkHTTPCollector(t)
	web := newSinkHTTPCollector(t)
	grpcColl := newSinkGRPCCollector(t)
	syslog := newSinkSyslogCollector(t)
	ca := filepath.Join(dir, "collector-ca.pem")
	otlpHTTP.writeCA(t, ca)
	jsonl := filepath.Join(dir, "sinks", "events.jsonl")

	sinks := []any{
		map[string]any{"name": "file", "type": "jsonl", "path": jsonl},
		map[string]any{"name": "syslog", "type": "syslog", "network": "tcp", "address": syslog.addr,
			"types": []string{"token", "network.decision"}},
		map[string]any{"name": "otel", "type": "otlp", "endpoint": otlpHTTP.url(""), "tls_ca_file": ca},
		map[string]any{"name": "otel-grpc", "type": "otlp", "protocol": "grpc", "endpoint": "http://" + grpcColl.addr},
		map[string]any{"name": "web", "type": "http", "endpoint": web.url("/ingest"), "tls_ca_file": ca, "format": "ocsf"},
	}
	var opts []DaemonOption
	opts = append(opts, WithSettings(map[string]any{"event_sinks": sinks}))
	// The organisation policy folder of a test build (-tags e2e). It does
	// not exist yet, so there is no organisation policy at the start. Only
	// root can own the folder as the owner check wants.
	orgDir := filepath.Join(dir, "org-policy")
	if IsRoot() {
		opts = append(opts, WithEnv("SANDPIT_ORG_POLICY_DIR="+orgDir))
	}
	d := NewDaemon(t, opts...)

	// The secrets of the sink credentials. No output may show them.
	bearer := sinkSecretValue(t, "Bearer e2e-sink-")
	scope := sinkSecretValue(t, "team-")
	apiKey := sinkSecretValue(t, "key-")
	orgBearer := sinkSecretValue(t, "Bearer e2e-org-sink-")
	secrets := []string{bearer, strings.TrimPrefix(bearer, "Bearer "), scope, apiKey, orgBearer, strings.TrimPrefix(orgBearer, "Bearer ")}
	noSecret := func(t *testing.T, what, s string) {
		t.Helper()
		for _, v := range secrets {
			if strings.Contains(s, v) {
				t.Errorf("%s shows a credential value", what)
			}
		}
	}

	Poll(t, sinkTimeout, "the sinks start", func() error {
		got := d.eventSinks(t)
		for _, n := range []string{"file", "syslog", "otel", "otel-grpc", "web"} {
			if s, ok := got[n]; !ok || s.State != api.EventSinkStateOk || s.Locked {
				return fmt.Errorf("sink %s: %+v", n, s)
			}
		}
		return nil
	})

	t.Run("credential", func(t *testing.T) {
		// Two headers from stdin with the CLI, one header with the SDK.
		r := d.RunWith(t, RunOptions{Stdin: strings.NewReader(bearer + "\n" + scope + "\n")},
			"system", "sinks", "credential", "web", "--header", "Authorization", "--header", "X-Scope-OrgID", "--value-stdin")
		if r.Code != 0 || !strings.Contains(r.Stderr, "Set the credential of the event sink web") {
			t.Fatalf("%s", r)
		}
		noSecret(t, "the output of sinks credential", r.Stdout+r.Stderr)
		if err := d.Client().PutEventSinkCredential(Context(t), "otel-grpc", api.EventSinkCredential{Headers: map[string]string{"X-Api-Key": apiKey}}); err != nil {
			t.Fatalf("set the credential of otel-grpc: %v", err)
		}
		// A sink of type jsonl sends no headers.
		r = d.RunWith(t, RunOptions{Stdin: strings.NewReader("x\n")}, "system", "sinks", "credential", "file", "--value-stdin")
		if r.Code != 125 || !strings.Contains(r.Stderr, "only sinks of type otlp and http") {
			t.Errorf("credential of a jsonl sink: %s", r)
		}
		r = d.RunWith(t, RunOptions{Stdin: strings.NewReader("x\n")}, "system", "sinks", "credential", "no-such-sink", "--value-stdin")
		if r.Code != 125 || !strings.Contains(r.Stderr, "no-such-sink") {
			t.Errorf("credential of an unknown sink: %s", r)
		}
	})

	token := d.newToken(t)

	t.Run("jsonl", func(t *testing.T) {
		Poll(t, sinkTimeout, "the token event in the file", func() error {
			if slices.ContainsFunc(sinkFileLines(t, jsonl), func(l string) bool { return tokenRecord(l, token) }) {
				return nil
			}
			return errors.New("no token event yet")
		})
		fi, err := os.Stat(jsonl)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("mode of the file = %v, want 0600", fi.Mode().Perm())
		}
	})

	t.Run("syslog", func(t *testing.T) {
		Poll(t, sinkTimeout, "the token event at the syslog server", func() error {
			for _, s := range syslog.messages() {
				m, err := parseSyslog(s)
				if err != nil {
					return err
				}
				if m.msgID == "token" && tokenRecord(m.msg, token) {
					// local0 (16) and the severity info (6).
					if m.pri != "<134>" || m.app != "sandpitd" {
						return fmt.Errorf("header of the message: %q", s)
					}
					return nil
				}
			}
			return errors.New("no token event yet")
		})
	})

	t.Run("otlp-http", func(t *testing.T) {
		Poll(t, sinkTimeout, "the token event at the OTLP collector", func() error {
			for _, r := range otlpHTTP.requests("/v1/logs") {
				req, err := decodeOTLPRequest(r)
				if err != nil {
					return err
				}
				for _, rl := range req.GetResourceLogs() {
					for _, kv := range rl.GetResource().GetAttributes() {
						if kv.GetKey() == "service.name" && kv.GetValue().GetStringValue() != "sandpitd" {
							return fmt.Errorf("service.name = %q", kv.GetValue().GetStringValue())
						}
					}
				}
				for _, lr := range otlpRecords(req) {
					if otlpAttr(lr, "sandpit.event.type") == "token" && tokenRecord(lr.GetBody().GetStringValue(), token) {
						if r.contentType != "application/x-protobuf" {
							return fmt.Errorf("content type %q", r.contentType)
						}
						return nil
					}
				}
			}
			return errors.New("no token event yet")
		})
	})

	t.Run("otlp-grpc", func(t *testing.T) {
		Poll(t, sinkTimeout, "the token event and the credential at the gRPC collector", func() error {
			for _, c := range grpcColl.calls() {
				for _, lr := range c.records {
					if otlpAttr(lr, "sandpit.event.type") != "token" || !tokenRecord(lr.GetBody().GetStringValue(), token) {
						continue
					}
					if got := c.md.Get("x-api-key"); len(got) != 1 || got[0] != apiKey {
						return errors.New("the call has no x-api-key metadata with the credential")
					}
					return nil
				}
			}
			return errors.New("no token event yet")
		})
	})

	t.Run("http", func(t *testing.T) {
		Poll(t, sinkTimeout, "an OCSF record and the credential at the HTTP endpoint", func() error {
			for _, r := range web.requests("/ingest") {
				if r.contentType != "application/x-ndjson" {
					return fmt.Errorf("content type %q", r.contentType)
				}
				if r.header.Get("Authorization") != bearer || r.header.Get("X-Scope-OrgID") != scope {
					continue
				}
				for _, l := range strings.Split(strings.TrimSuffix(string(r.body), "\n"), "\n") {
					var rec struct {
						ClassUID int `json:"class_uid"`
					}
					if err := json.Unmarshal([]byte(l), &rec); err != nil {
						return fmt.Errorf("a line is not JSON: %v", err)
					}
					// 3002 Authentication: the token event.
					if rec.ClassUID == 3002 {
						return nil
					}
				}
			}
			return errors.New("no token record with the credential yet")
		})
	})

	t.Run("decision", func(t *testing.T) {
		sb := d.CreateShell(t, NewWorkspace(t))
		host := UniqueName("sink-deny") + ".example.com"
		d.Get(t, sb.Name, fetch{URL: "https://" + host + "/"})
		Poll(t, recordTimeout, "the denied connection in the file and at the syslog server", func() error {
			if !slices.ContainsFunc(sinkFileLines(t, jsonl), func(l string) bool { return decisionRecord(l, host) }) {
				return errors.New("not in the file yet")
			}
			for _, s := range syslog.messages() {
				m, err := parseSyslog(s)
				if err != nil {
					return err
				}
				if m.msgID == "network.decision" && decisionRecord(m.msg, host) {
					// local0 (16) and the severity notice (5).
					if m.pri != "<133>" {
						return fmt.Errorf("PRI of a deny = %s", m.pri)
					}
					return nil
				}
			}
			return errors.New("not at the syslog server yet")
		})
		// The syslog sink gets only the types of its types key.
		for _, s := range syslog.messages() {
			if m, err := parseSyslog(s); err == nil && m.msgID != "token" && m.msgID != "network.decision" {
				t.Errorf("the syslog sink got an event of type %s", m.msgID)
			}
		}
	})

	t.Run("ls", func(t *testing.T) {
		got := d.eventSinks(t)
		for _, n := range []string{"file", "syslog", "otel", "otel-grpc", "web"} {
			s := got[n]
			if s.State != api.EventSinkStateOk || s.Delivered == nil || *s.Delivered == 0 {
				t.Errorf("sink %s: state %s, delivered %v, error %q", n, s.State, s.Delivered, str(s.LastError))
			}
		}
		if p := got["otel-grpc"].Protocol; p == nil || *p != "grpc" {
			t.Errorf("protocol of otel-grpc = %v", p)
		}
		r := d.MustRun(t, "system", "sinks", "ls")
		for _, want := range []string{"NAME", "SOURCE", "web", "otlp (grpc)", "settings", "ok"} {
			if !strings.Contains(r.Stdout, want) {
				t.Errorf("sinks ls has no %q:\n%s", want, r.Stdout)
			}
		}
		noSecret(t, "sinks ls", r.Stdout+r.Stderr)
		r = d.MustRun(t, "--format", "json", "system", "sinks", "ls")
		var list api.EventSinkList
		if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil || len(list.Items) != 5 {
			t.Errorf("sinks ls --format json: %v\n%s", err, r.Stdout)
		}
		noSecret(t, "sinks ls --format json", r.Stdout+r.Stderr)
	})

	t.Run("reload", func(t *testing.T) {
		// Remove the syslog sink, and add an OTLP sink with http/json.
		next := slices.Clone(sinks)
		next = slices.DeleteFunc(next, func(s any) bool { return s.(map[string]any)["name"] == "syslog" })
		next = append(next, map[string]any{"name": "otel-json", "type": "otlp", "protocol": "http/json",
			"endpoint": otlpHTTP.url("/json"), "tls_ca_file": ca, "types": []string{"token"}})
		d.WriteSettings(t, map[string]any{"event_sinks": next})
		d.Reload(t)
		Poll(t, sinkTimeout, "the new sinks", func() error {
			got := d.eventSinks(t)
			if _, ok := got["syslog"]; ok {
				return errors.New("the syslog sink is still there")
			}
			if s, ok := got["otel-json"]; !ok || s.State != api.EventSinkStateOk {
				return fmt.Errorf("otel-json: %+v", s)
			}
			return nil
		})
		token := d.newToken(t)
		Poll(t, sinkTimeout, "the token event at the http/json path", func() error {
			for _, r := range otlpHTTP.requests("/json") {
				req, err := decodeOTLPRequest(r)
				if err != nil {
					return err
				}
				for _, lr := range otlpRecords(req) {
					if tokenRecord(lr.GetBody().GetStringValue(), token) {
						return nil
					}
				}
			}
			return errors.New("no token event yet")
		})
	})

	t.Run("org", func(t *testing.T) {
		if !IsRoot() {
			t.Skip("the organisation policy folder must belong to root")
		}
		org, err := d.Client().OrgPolicy(Context(t))
		if err != nil {
			t.Fatalf("get the organisation policy: %v", err)
		}
		if org.Dir != orgDir {
			t.Skipf("the daemon uses the organisation policy folder %s, not %s: it is not a test build; build bin/ with GOFLAGS=-tags=e2e", org.Dir, orgDir)
		}
		orgWeb := newSinkHTTPCollector(t)
		orgFile := filepath.Join(dir, "org", "audit.jsonl")
		writeOrgBundle(t, orgDir, fmt.Sprintf(`apiVersion: sandpit.dev/v1
kind: OrgPolicy
metadata:
  name: e2e-sinks
  serial: 1
  issued: %s
  expires: %s
network:
  mode: open
event_sinks:
  - name: web
    type: http
    endpoint: %s
    tls_ca_file: %s
  - name: org-audit
    type: jsonl
    path: %s
    types: [token, org.policy]
`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(30*24*time.Hour).UTC().Format(time.RFC3339),
			orgWeb.url("/org"), ca, orgFile))
		d.Reload(t)
		Poll(t, sinkTimeout, "the organisation sinks", func() error {
			list, err := d.Client().EventSinks(Context(t))
			if err != nil {
				return err
			}
			names := make([]string, 0, len(list))
			for _, s := range list {
				names = append(names, s.Name)
				if (s.Name == "web" || s.Name == "org-audit") != s.Locked {
					return fmt.Errorf("sink %s: locked %v", s.Name, s.Locked)
				}
			}
			// The organisation sinks come first.
			if len(names) < 2 || names[0] != "web" || names[1] != "org-audit" {
				return fmt.Errorf("sinks %v", names)
			}
			return nil
		})
		if !strings.Contains(d.Log(), "only the sinks of the organisation run") {
			t.Errorf("the daemon log does not tell that the organisation sink web replaces the sink of the settings")
		}
		r := d.MustRun(t, "system", "sinks", "ls")
		if !strings.Contains(r.Stdout, "org") {
			t.Errorf("sinks ls shows no org source:\n%s", r.Stdout)
		}

		// orgRequest waits for the request of the organisation sink with
		// the token event, and returns its Authorization and
		// X-Scope-OrgID headers.
		orgRequest := func(token string) (auth, scope string) {
			t.Helper()
			Poll(t, sinkTimeout, "the token event at the organisation endpoint", func() error {
				for _, r := range orgWeb.requests("/org") {
					for _, l := range strings.Split(strings.TrimSuffix(string(r.body), "\n"), "\n") {
						if tokenRecord(l, token) {
							auth, scope = r.header.Get("Authorization"), r.header.Get("X-Scope-OrgID")
							return nil
						}
					}
				}
				return errors.New("no token event yet")
			})
			return auth, scope
		}

		// The organisation sink web does not use the credential of the
		// sink web of the settings.
		before := web.count()
		token := d.newToken(t)
		if auth, scope := orgRequest(token); auth != "" || scope != "" {
			t.Errorf("the organisation endpoint got the credential of the sink of the settings")
		}
		// A credential set while the organisation sink runs is the
		// credential of the organisation sink.
		r = d.RunWith(t, RunOptions{Stdin: strings.NewReader(orgBearer + "\n")}, "system", "sinks", "credential", "web", "--value-stdin")
		if r.Code != 0 {
			t.Fatalf("%s", r)
		}
		noSecret(t, "the output of sinks credential", r.Stdout+r.Stderr)
		token = d.newToken(t)
		if auth, _ := orgRequest(token); auth != orgBearer {
			t.Errorf("the organisation sink did not send its own credential")
		}
		Poll(t, sinkTimeout, "the token event in the organisation file", func() error {
			if slices.ContainsFunc(sinkFileLines(t, orgFile), func(l string) bool { return tokenRecord(l, token) }) {
				return nil
			}
			return errors.New("no token event yet")
		})
		for _, r := range web.requests("/ingest")[before:] {
			for _, l := range strings.Split(string(r.body), "\n") {
				if strings.Contains(l, token) {
					t.Errorf("the replaced sink of the settings got an event after the organisation sink replaced it")
				}
			}
		}

		// With no bundle, the sinks of the settings come back.
		if err := os.Rename(orgDir, orgDir+".old"); err != nil {
			t.Fatal(err)
		}
		d.Reload(t)
		Poll(t, sinkTimeout, "the sinks of the settings", func() error {
			got := d.eventSinks(t)
			if _, ok := got["org-audit"]; ok {
				return errors.New("org-audit is still there")
			}
			if s := got["web"]; s.Locked {
				return errors.New("web is still locked")
			}
			return nil
		})
		// The sink of the settings uses its own credential again, not the
		// credential of the organisation sink.
		token = d.newToken(t)
		var auth string
		Poll(t, sinkTimeout, "the token event at the endpoint of the settings", func() error {
			for _, r := range web.requests("/ingest") {
				if strings.Contains(string(r.body), token) {
					auth = r.header.Get("Authorization")
					return nil
				}
			}
			return errors.New("no token event yet")
		})
		if auth != bearer {
			t.Errorf("the sink of the settings did not send its own credential after the organisation sink stopped")
		}
	})

	t.Run("remove-credential", func(t *testing.T) {
		r := d.MustRun(t, "system", "sinks", "credential", "web", "--remove")
		if !strings.Contains(r.Stderr, "Removed the credential of the event sink web") {
			t.Errorf("%s", r)
		}
		token := d.newToken(t)
		Poll(t, sinkTimeout, "a request with no credential", func() error {
			for _, r := range web.requests("/ingest") {
				if r.header.Get("Authorization") == "" && strings.Contains(string(r.body), token) {
					return nil
				}
			}
			return errors.New("no such request yet")
		})
	})

	// No log, record or output holds a credential value.
	logText, err := os.ReadFile(d.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	noSecret(t, "the daemon log", string(logText))
	if !strings.Contains(string(logText), "event sink credential set") || !strings.Contains(string(logText), "X-Scope-Orgid") {
		t.Errorf("the daemon log does not name the headers of the credential")
	}
	noSecret(t, "the jsonl file", strings.Join(sinkFileLines(t, jsonl), "\n"))
	noSecret(t, "the syslog messages", strings.Join(syslog.messages(), "\n"))
	for _, r := range append(otlpHTTP.requests("/v1/logs"), web.requests("/ingest")...) {
		noSecret(t, "a request body", string(r.body))
	}
	for _, c := range grpcColl.calls() {
		for _, lr := range c.records {
			noSecret(t, "a gRPC log record", lr.GetBody().GetStringValue())
		}
	}
}

// writeOrgBundle writes a signed organisation policy bundle to dir: the
// document, its signature and a new trusted key. The folders get mode
// 0755 and the files 0644, as the owner check of the daemon wants. It
// writes the bundle to another folder and then renames that folder to
// dir, so that the daemon never sees a half-written bundle and fails
// closed.
func writeOrgBundle(t *testing.T, dir, doc string) {
	t.Helper()
	final := dir
	dir += ".new"
	pub, sec, err := orgpolicy.Keygen("")
	if err != nil {
		t.Fatal(err)
	}
	sig, err := orgpolicy.Sign(sec, "", []byte(doc))
	if err != nil {
		t.Fatalf("sign the organisation policy: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, orgpolicy.KeysDir), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		path string
		data []byte
	}{
		{filepath.Join(dir, orgpolicy.KeysDir, "e2e"+orgpolicy.KeySuffix), pub},
		{filepath.Join(dir, orgpolicy.PolicyFile), []byte(doc)},
		// The signature last, as an administrator does.
		{filepath.Join(dir, orgpolicy.SignatureFile), sig},
	} {
		if err := os.WriteFile(f.path, f.data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{dir, filepath.Join(dir, orgpolicy.KeysDir)} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := orgpolicy.CheckOwner(dir); err != nil {
		t.Fatalf("the owner check refuses the organisation policy folder: %v", err)
	}
	if err := os.Rename(dir, final); err != nil {
		t.Fatal(err)
	}
}
