package sinks

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// syslogMsg is a parsed RFC 5424 message.
type syslogMsg struct {
	pri                          int
	time                         string
	host, app, procID, msgID, sd string
	body                         []byte
}

// parseSyslog parses an RFC 5424 message strictly: the header fields of
// the messages of this package, and the rest as MSG.
func parseSyslog(b []byte) (syslogMsg, error) {
	var m syslogMsg
	if len(b) < 2 || b[0] != '<' {
		return m, errors.New("no PRI")
	}
	end := bytes.IndexByte(b, '>')
	if end < 2 || end > 4 {
		return m, errors.New("bad PRI")
	}
	pri, err := strconv.Atoi(string(b[1:end]))
	if err != nil || pri < 0 || pri > 191 || strconv.Itoa(pri) != string(b[1:end]) {
		return m, fmt.Errorf("bad PRI %q", b[1:end])
	}
	m.pri = pri
	rest := b[end+1:]
	parts := bytes.SplitN(rest, []byte{' '}, 8)
	if len(parts) != 8 {
		return m, fmt.Errorf("%d header fields", len(parts))
	}
	if string(parts[0]) != "1" {
		return m, fmt.Errorf("version %q", parts[0])
	}
	m.time = string(parts[1])
	if m.time != "-" {
		if _, err := time.Parse(time.RFC3339Nano, m.time); err != nil {
			return m, fmt.Errorf("timestamp %q: %v", m.time, err)
		}
	}
	m.host, m.app, m.procID, m.msgID, m.sd = string(parts[2]), string(parts[3]), string(parts[4]), string(parts[5]), string(parts[6])
	for _, f := range []struct {
		name, v string
		max     int
	}{{"HOSTNAME", m.host, 255}, {"APP-NAME", m.app, 48}, {"PROCID", m.procID, 128}, {"MSGID", m.msgID, 32}} {
		if f.v == "" || len(f.v) > f.max {
			return m, fmt.Errorf("%s %q has a bad length", f.name, f.v)
		}
		for _, c := range []byte(f.v) {
			if c < 33 || c > 126 {
				return m, fmt.Errorf("%s %q has a bad byte", f.name, f.v)
			}
		}
	}
	if m.sd != "-" {
		return m, fmt.Errorf("structured data %q", m.sd)
	}
	m.body = parts[7]
	return m, nil
}

// readOctetFrame reads one octet-counted frame.
func readOctetFrame(r *bufio.Reader) ([]byte, error) {
	n, err := r.ReadString(' ')
	if err != nil {
		return nil, err
	}
	size, err := strconv.Atoi(strings.TrimSuffix(n, " "))
	if err != nil || size <= 0 {
		return nil, fmt.Errorf("bad length %q", n)
	}
	b := make([]byte, size)
	_, err = io.ReadFull(r, b)
	return b, err
}

func syslogSpec(network, address string) Spec {
	return Spec{EventSink: config.EventSink{Name: "s", Type: config.SinkSyslog, Network: network, Address: address}}
}

func newTestSyslog(t *testing.T, sp Spec) *syslogSender {
	t.Helper()
	s, err := newSyslog(sp, "test-host")
	if err != nil {
		t.Fatal(err)
	}
	ss := s.(*syslogSender)
	t.Cleanup(func() { ss.Close() })
	return ss
}

func TestSyslogMessage(t *testing.T) {
	r := Record{Seq: 1, Time: time.Date(2026, 12, 14, 10, 11, 12, 345678900, time.UTC), Type: events.TypeNetworkDecision,
		Severity: SeverityNotice, JSON: []byte(`{"seq":1}`)}
	msg := syslogMessage(nil, r, "host.example.com", 1234, 0)
	want := `<133>1 2026-12-14T10:11:12.345678Z host.example.com sandpitd 1234 network.decision - {"seq":1}`
	if string(msg) != want {
		t.Errorf("message\n%s\nwant\n%s", msg, want)
	}
	m, err := parseSyslog(msg)
	if err != nil {
		t.Fatal(err)
	}
	if m.pri != 16*8+5 || string(m.body) != `{"seq":1}` || m.msgID != "network.decision" {
		t.Errorf("parsed %+v", m)
	}
	// A zero time and an empty type give nil values. A severity out of
	// range is clamped.
	r2 := Record{Severity: 99, JSON: []byte(`{}`)}
	m, err = parseSyslog(syslogMessage(nil, r2, syslogField("", maxHostname), 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if m.time != "-" || m.host != "-" || m.msgID != "-" || m.pri != 16*8+7 {
		t.Errorf("parsed %+v", m)
	}
	// A line break in a record becomes a space.
	r3 := Record{Type: "x", JSON: []byte("{\n}")}
	if got := syslogMessage(nil, r3, "h", 1, 0); bytes.ContainsAny(got, "\r\n") {
		t.Errorf("message has a line break: %q", got)
	}
}

func TestSyslogMessageLimit(t *testing.T) {
	r := Record{Seq: 9, Time: time.Unix(1, 0), Type: events.TypeAlert, Sandbox: "box", Severity: SeverityWarning,
		JSON: []byte(`{"m":"` + strings.Repeat("x", 65500) + `"}`)}
	msg := syslogMessage(nil, r, "h", 1, maxDatagram)
	if len(msg) > maxDatagram {
		t.Fatalf("message of %d bytes", len(msg))
	}
	m, err := parseSyslog(msg)
	if err != nil {
		t.Fatal(err)
	}
	var short struct {
		Seq       int64 `json:"seq"`
		Truncated bool  `json:"truncated"`
		Size      int   `json:"size"`
	}
	if err := json.Unmarshal(m.body, &short); err != nil || !short.Truncated || short.Seq != 9 || short.Size != len(r.JSON) {
		t.Errorf("body of %d bytes: %v", len(m.body), err)
	}
	// A record that fits stays.
	r.JSON = []byte(`{"m":"` + strings.Repeat("x", 65000) + `"}`)
	if m, err := parseSyslog(syslogMessage(nil, r, "h", 1, maxDatagram)); err != nil || !bytes.Equal(m.body, r.JSON) {
		t.Errorf("a record that fits changed: %d bytes, %v", len(m.body), err)
	}
	// With a limit smaller than the header, the message has no body.
	if msg := syslogMessage(nil, r, "h", 1, 50); !bytes.HasSuffix(msg, []byte(" - ")) {
		t.Errorf("message with a limit of 50: %q", msg)
	}
}

func TestAppendFrame(t *testing.T) {
	r := Record{Type: "t", JSON: []byte(`{"a":"b c"}`)}
	msg := syslogMessage(nil, r, "h", 7, 0)

	octet := appendFrame([]byte("prefix"), r, "h", 7, frameOctet)
	if !bytes.HasPrefix(octet, []byte("prefix")) {
		t.Fatalf("frame %q lost the prefix", octet)
	}
	got, err := readOctetFrame(bufio.NewReader(bytes.NewReader(octet[len("prefix"):])))
	if err != nil || !bytes.Equal(got, msg) {
		t.Errorf("octet frame %q: %q, %v", octet, got, err)
	}
	if want := strconv.Itoa(len(msg)) + " "; !bytes.HasPrefix(octet[len("prefix"):], []byte(want)) {
		t.Errorf("octet frame %q does not start with %q", octet, want)
	}

	line := appendFrame(nil, r, "h", 7, frameLine)
	if !bytes.Equal(line, append(append([]byte(nil), msg...), '\n')) {
		t.Errorf("line frame %q", line)
	}

	dgram := appendFrame(nil, r, "h", 7, frameDatagram)
	if !bytes.Equal(dgram, msg) {
		t.Errorf("datagram frame %q", dgram)
	}
}

func TestSyslogField(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"host.example.com", 255, "host.example.com"},
		{"", 255, "-"},
		{"a b\nc\x7fé", 255, "a_b_c___"},
		{"network.decision", 8, "network."},
	} {
		if got := syslogField(tc.in, tc.max); got != tc.want {
			t.Errorf("syslogField(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

func TestNewSyslogErrors(t *testing.T) {
	for _, sp := range []Spec{
		syslogSpec(config.SyslogUDP, "no-port"),
		syslogSpec(config.SyslogTCP, ""),
		syslogSpec("sctp", "a:1"),
	} {
		if _, err := newSyslog(sp, "h"); err == nil {
			t.Errorf("newSyslog(%+v) did not fail", sp.EventSink)
		}
	}
	// A wrong type gives an empty network.
	if _, err := newSyslog(Spec{EventSink: config.EventSink{Type: config.SinkJSONL}}, "h"); err == nil {
		t.Error("newSyslog() of a jsonl spec did not fail")
	}
}

func TestSyslogUDP(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s := newTestSyslog(t, syslogSpec(config.SyslogUDP, pc.LocalAddr().String()))
	batch := []Record{rec(1), rec(2), rec(3)}
	batch[0].Type, batch[0].Severity = events.TypeAlert, SeverityWarning
	if n, err := s.Send(context.Background(), batch); n != 3 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	buf := make([]byte, 70000)
	for i := int64(1); i <= 3; i++ {
		_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		m, err := parseSyslog(buf[:n])
		if err != nil {
			t.Fatalf("datagram %q: %v", buf[:n], err)
		}
		if want := fmt.Sprintf(`{"seq":%d}`, i); string(m.body) != want || m.host != "test-host" || m.app != "sandpitd" {
			t.Errorf("datagram %d: %+v", i, m)
		}
		if i == 1 && (m.pri != 16*8+4 || m.msgID != events.TypeAlert) {
			t.Errorf("datagram 1: %+v", m)
		}
		if m.procID != strconv.Itoa(os.Getpid()) {
			t.Errorf("PROCID %q", m.procID)
		}
	}
}

// tcpServer accepts connections and sends the octet-counted frames that it
// reads to frames. The connections go to conns.
func tcpServer(t *testing.T, ln net.Listener) (frames chan []byte, conns chan net.Conn) {
	t.Helper()
	frames, conns = make(chan []byte, 100), make(chan net.Conn, 10)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c
			go func(c net.Conn) {
				r := bufio.NewReader(c)
				for {
					f, err := readOctetFrame(r)
					if err != nil {
						return
					}
					frames <- f
				}
			}(c)
		}
	}()
	return frames, conns
}

func recvFrame(t *testing.T, frames chan []byte) syslogMsg {
	t.Helper()
	select {
	case f := <-frames:
		m, err := parseSyslog(f)
		if err != nil {
			t.Fatalf("frame %q: %v", f, err)
		}
		return m
	case <-time.After(10 * time.Second):
		t.Fatal("no frame")
	}
	return syslogMsg{}
}

func TestSyslogTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	frames, conns := tcpServer(t, ln)
	s := newTestSyslog(t, syslogSpec(config.SyslogTCP, ln.Addr().String()))
	if n, err := s.Send(context.Background(), []Record{rec(1), rec(2)}); n != 2 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	for i := 1; i <= 2; i++ {
		if m := recvFrame(t, frames); string(m.body) != fmt.Sprintf(`{"seq":%d}`, i) {
			t.Errorf("frame %d: %+v", i, m)
		}
	}
	// The server closes the connection. The sender sees it and connects
	// again.
	(<-conns).Close()
	waitFor(t, "the sender sees the close", func() bool { return s.conn != nil && s.conn.dead.Load() })
	if n, err := s.Send(context.Background(), []Record{rec(3)}); n != 1 || err != nil {
		t.Fatalf("Send() after the close = %d, %v", n, err)
	}
	if m := recvFrame(t, frames); string(m.body) != `{"seq":3}` {
		t.Errorf("frame after the close: %+v", m)
	}
	select {
	case <-conns:
	case <-time.After(5 * time.Second):
		t.Error("no second connection")
	}
	// A large batch goes in more than one write.
	var batch []Record
	payload := strings.Repeat("y", 60000)
	for i := 0; i < 10; i++ {
		batch = append(batch, Record{Type: "t", JSON: []byte(`{"p":"` + payload + `"}`)})
	}
	if n, err := s.Send(context.Background(), batch); n != 10 || err != nil {
		t.Fatalf("Send() of a large batch = %d, %v", n, err)
	}
	for i := 0; i < 10; i++ {
		if m := recvFrame(t, frames); len(m.body) != len(batch[i].JSON) {
			t.Errorf("large frame %d: %d bytes", i, len(m.body))
		}
	}
}

func TestSyslogConnectFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	s := newTestSyslog(t, syslogSpec(config.SyslogTCP, addr))
	n, err := s.Send(context.Background(), []Record{rec(1)})
	if n != 0 || err == nil || !strings.Contains(err.Error(), "connect to the syslog server") {
		t.Errorf("Send() = %d, %v", n, err)
	}
}

// A stop of the worker ends a send that waits.
func TestSyslogSendStops(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// The server accepts and never reads, so the writes fill the
	// buffers and wait.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close()
			<-stop
		}
	}()
	s := newTestSyslog(t, syslogSpec(config.SyslogTCP, ln.Addr().String()))
	var batch []Record
	for i := 0; i < 200; i++ {
		batch = append(batch, Record{Type: "t", JSON: []byte(`{"p":"` + strings.Repeat("z", 60000) + `"}`)})
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := s.Send(ctx, batch)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Send() did not fail after the stop")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Send() did not stop")
	}
}

// testCA makes a CA and a server certificate for 127.0.0.1. It returns the
// server TLS settings and the path of the CA file.
func testCA(t *testing.T) (*tls.Config, string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "syslog"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	return cfg, path
}

func TestSyslogTLS(t *testing.T) {
	cfg, caFile := testCA(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	frames, _ := tcpServer(t, ln)

	// With no CA file, the sender does not trust the server.
	untrusted := newTestSyslog(t, syslogSpec(config.SyslogTLS, ln.Addr().String()))
	if _, err := untrusted.Send(context.Background(), []Record{rec(1)}); err == nil {
		t.Fatal("Send() to an untrusted server did not fail")
	} else if !strings.Contains(err.Error(), "certificate") {
		t.Errorf("error %v does not tell about the certificate", err)
	}

	sp := syslogSpec(config.SyslogTLS, ln.Addr().String())
	sp.TLSCAFile = caFile
	s := newTestSyslog(t, sp)
	if n, err := s.Send(context.Background(), []Record{rec(1), rec(2)}); n != 2 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	for i := 1; i <= 2; i++ {
		if m := recvFrame(t, frames); string(m.body) != fmt.Sprintf(`{"seq":%d}`, i) {
			t.Errorf("frame %d: %+v", i, m)
		}
	}
	if state := s.conn.Conn.(*tls.Conn).ConnectionState(); state.Version < tls.VersionTLS12 {
		t.Errorf("TLS version %x", state.Version)
	}
}

func TestSyslogCAFileErrors(t *testing.T) {
	dir := t.TempDir()
	noPEM := filepath.Join(dir, "no.pem")
	if err := os.WriteFile(noPEM, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "large.pem")
	if err := os.WriteFile(large, bytes.Repeat([]byte("x"), maxCAFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ file, want string }{
		{filepath.Join(dir, "missing.pem"), "read tls_ca_file"},
		{noPEM, "no PEM certificate"},
		{large, "more than"},
	} {
		sp := syslogSpec(config.SyslogTLS, "127.0.0.1:1")
		sp.TLSCAFile = tc.file
		s := newTestSyslog(t, sp)
		if _, err := s.Send(context.Background(), []Record{rec(1)}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("CA file %s: error %v, want %q", filepath.Base(tc.file), err, tc.want)
		}
	}
}

func TestSyslogUnixDatagram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix datagram sockets")
	}
	path := filepath.Join(t.TempDir(), "log")
	pc, err := net.ListenPacket("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s := newTestSyslog(t, syslogSpec(config.SyslogUnix, path))
	if n, err := s.Send(context.Background(), []Record{rec(1)}); n != 1 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if s.frame != frameDatagram {
		t.Errorf("framing %d, want datagram", s.frame)
	}
	buf := make([]byte, 70000)
	_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := parseSyslog(buf[:n]); err != nil || string(m.body) != `{"seq":1}` {
		t.Errorf("datagram %q: %v", buf[:n], err)
	}
}

func TestSyslogUnixStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("no Unix stream sockets: %v", err)
	}
	defer ln.Close()
	lines := make(chan string, 10)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	s := newTestSyslog(t, syslogSpec(config.SyslogUnix, path))
	if n, err := s.Send(context.Background(), []Record{rec(1), rec(2)}); n != 2 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if s.frame != frameLine {
		t.Errorf("framing %d, want line", s.frame)
	}
	for i := 1; i <= 2; i++ {
		select {
		case l := <-lines:
			if m, err := parseSyslog([]byte(l)); err != nil || string(m.body) != fmt.Sprintf(`{"seq":%d}`, i) {
				t.Errorf("line %q: %v", l, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no line")
		}
	}
}

func TestSyslogUnixDefaultSockets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix datagram sockets")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "second")
	pc, err := net.ListenPacket("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	old := defaultSyslogSockets
	defaultSyslogSockets = []string{filepath.Join(dir, "missing"), path}
	defer func() { defaultSyslogSockets = old }()
	s := newTestSyslog(t, syslogSpec("", ""))
	if n, err := s.Send(context.Background(), []Record{rec(1)}); n != 1 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	defaultSyslogSockets = []string{filepath.Join(dir, "missing")}
	s2 := newTestSyslog(t, syslogSpec("", ""))
	if _, err := s2.Send(context.Background(), []Record{rec(1)}); err == nil {
		t.Error("Send() with no socket did not fail")
	}
}

// A server that sends data gets its connection closed.
func TestSyslogServerData(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c := &syslogConn{Conn: a}
	done := make(chan struct{})
	go func() {
		c.watch()
		close(done)
	}()
	go func() {
		chunk := make([]byte, 4096)
		for i := 0; i < 20; i++ {
			if _, err := b.Write(chunk); err != nil {
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watch did not end")
	}
	if !c.dead.Load() {
		t.Error("the connection is not dead")
	}
}

// The manager sends the records of the bus to a syslog server.
func TestManagerSyslog(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	frames, _ := tcpServer(t, ln)
	bus := events.NewBus(100)
	m, err := New(Options{Bus: bus, Hostname: "my host", timing: fastTiming(time.Now)})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	m.Apply([]Spec{syslogSpec(config.SyslogTCP, ln.Addr().String())})
	bus.Alert("box", events.Alert{Kind: events.AlertCredentialMisuse, Message: "misuse"})
	msg := recvFrame(t, frames)
	if msg.pri != 16*8+3 || msg.host != "my_host" || msg.msgID != events.TypeAlert {
		t.Errorf("message %+v", msg)
	}
	var rec struct {
		Type    string `json:"type"`
		Sandbox string `json:"sandbox"`
	}
	if err := json.Unmarshal(msg.body, &rec); err != nil || rec.Type != events.TypeAlert || rec.Sandbox != "box" {
		t.Errorf("body %s: %v", msg.body, err)
	}
	waitFor(t, "delivered", func() bool { return status(t, m, "s").Delivered == 1 })
}
