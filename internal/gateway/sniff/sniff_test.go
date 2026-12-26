package sniff

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/waittest"
)

// clientHello returns the first flight of a crypto/tls client for the
// server name.
func clientHello(t testing.TB, serverName string) []byte {
	t.Helper()
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() {
		cfg := &tls.Config{ServerName: serverName, InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}}
		_ = tls.Client(c1, cfg).Handshake()
	}()
	_ = c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	hdr := make([]byte, 5)
	if _, err := io.ReadFull(c2, hdr); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint16(hdr[3:]))
	if _, err := io.ReadFull(c2, body); err != nil {
		t.Fatal(err)
	}
	return append(hdr, body...)
}

// fragment puts the handshake message of one record into records of at
// most size bytes.
func fragment(rec []byte, size int) []byte {
	msg := rec[5:]
	var out []byte
	for len(msg) > 0 {
		n := min(size, len(msg))
		out = append(out, 0x16, 3, 1, byte(n>>8), byte(n))
		out = append(out, msg[:n]...)
		msg = msg[n:]
	}
	return out
}

// buildHello makes a minimal ClientHello record with the given extensions
// block (with its length prefix). A nil block means no extensions.
func buildHello(exts []byte) []byte {
	var body []byte
	body = append(body, 3, 3)
	body = append(body, make([]byte, 32)...)
	body = append(body, 0)                // session ID
	body = append(body, 0, 2, 0x13, 0x01) // one cipher suite
	body = append(body, 1, 0)             // one compression method
	body = append(body, exts...)
	msg := append([]byte{1, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
	return append([]byte{0x16, 3, 1, byte(len(msg) >> 8), byte(len(msg))}, msg...)
}

func sniExt(names ...string) []byte {
	var list []byte
	for _, n := range names {
		list = append(list, 0, byte(len(n)>>8), byte(len(n)))
		list = append(list, n...)
	}
	ext := []byte{0, 0, byte((len(list) + 2) >> 8), byte(len(list) + 2), byte(len(list) >> 8), byte(len(list))}
	return append(ext, list...)
}

func extBlock(exts ...[]byte) []byte {
	var all []byte
	for _, e := range exts {
		all = append(all, e...)
	}
	return append([]byte{byte(len(all) >> 8), byte(len(all))}, all...)
}

func TestParseClientHello(t *testing.T) {
	real := clientHello(t, "API.Example.COM")
	noSNI := clientHello(t, "192.0.2.1") // crypto/tls sends no SNI for an IP.
	cases := []struct {
		name string
		b    []byte
		host string
		ok   bool
	}{
		{"real", real, "api.example.com", true},
		{"no sni", noSNI, "", true},
		{"fragmented", fragment(real, 50), "api.example.com", true},
		{"one byte records", fragment(real, 1), "api.example.com", true},
		{"extra data after", append(append([]byte(nil), real...), 0x17, 3, 3, 0, 1, 0), "api.example.com", true},
		{"minimal", buildHello(nil), "", true},
		{"minimal sni", buildHello(extBlock(sniExt("a.b"))), "a.b", true},
		{"trailing dot", buildHello(extBlock(sniExt("a.b."))), "a.b", true},
		{"truncated", real[:len(real)-1], "", false},
		{"truncated header", real[:3], "", false},
		{"empty", nil, "", false},
		{"not handshake", append([]byte{0x17}, real[1:]...), "", false},
		{"bad record version", append([]byte{0x16, 2, 0}, real[3:]...), "", false},
		{"zero record", []byte{0x16, 3, 1, 0, 0}, "", false},
		{"huge record", []byte{0x16, 3, 1, 0x40, 0x01}, "", false},
		{"not client hello", func() []byte { b := buildHello(nil); b[5] = 2; return b }(), "", false},
		{"two host names", buildHello(extBlock(sniExt("a.b", "c.d"))), "", false},
		{"duplicate extension", buildHello(extBlock(sniExt("a.b"), sniExt("a.b"))), "", false},
		{"bad host chars", buildHello(extBlock(sniExt("a b.c"))), "", false},
		{"empty label", buildHello(extBlock(sniExt("a..b"))), "", false},
		{"empty name", buildHello(extBlock(sniExt(""))), "", false},
		{"utf8 name", buildHello(extBlock(sniExt("bücher.example"))), "", false},
		{"bad ext length", func() []byte { b := buildHello(extBlock(sniExt("a.b"))); b[len(b)-8]++; return b }(), "", false},
		{"ext block too long", buildHello([]byte{0, 9, 0, 0, 0, 0}), "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			host, ok := ParseClientHello(c.b)
			if host != c.host || ok != c.ok {
				t.Fatalf("ParseClientHello = %q, %v; want %q, %v", host, ok, c.host, c.ok)
			}
		})
	}
}

func TestParseClientHelloLimit(t *testing.T) {
	// A ClientHello larger than one TLS record parses.
	pad := make([]byte, 4+17000)
	binary.BigEndian.PutUint16(pad[0:], 21) // padding extension
	binary.BigEndian.PutUint16(pad[2:], 17000)
	// fragment reads the message from the record, so the record length
	// that buildHello writes does not matter.
	b := fragment(buildHello(extBlock(sniExt("a.b"), pad)), 16000)
	if host, ok := ParseClientHello(b); !ok || host != "a.b" {
		t.Fatalf("a ClientHello of 17 KiB: %q %v", host, ok)
	}
	// A ClientHello larger than MaxPeek is not valid.
	body := []byte{3, 3}
	body = append(body, make([]byte, 32)...)
	body = append(body, 0, 0xff, 0xfe) // session ID, cipher suites
	body = append(body, make([]byte, 0xfffe)...)
	body = append(body, 1, 0)
	body = append(body, extBlock(sniExt("a.b"), pad)...)
	msg := append([]byte{1, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
	b = fragment(append([]byte{0x16, 3, 1, 0, 0}, msg...), 16000)
	if _, ok := ParseClientHello(b); ok {
		t.Fatal("a ClientHello over MaxPeek was accepted")
	}
	if got, _ := sniffBytes(b); got != (Result{Protocol: TLS, Partial: true}) {
		t.Fatalf("Sniff = %+v", got)
	}
}

func TestParseHTTPHead(t *testing.T) {
	cases := []struct {
		name               string
		head               string
		method, path, host string
		ok                 bool
	}{
		{"simple", "GET /a?b=c HTTP/1.1\r\nHost: Example.COM\r\n\r\n", "GET", "/a?b=c", "example.com", true},
		{"port", "POST / HTTP/1.1\r\nHost: example.com:8080\r\nContent-Length: 0\r\n\r\n", "POST", "/", "example.com", true},
		{"ipv6", "GET / HTTP/1.1\r\nHost: [2001:DB8::1]:443\r\n\r\n", "GET", "/", "2001:db8::1", true},
		{"ipv4", "GET / HTTP/1.1\r\nhost: 1.2.3.4\r\n\r\n", "GET", "/", "1.2.3.4", true},
		{"http10 no host", "GET / HTTP/1.0\r\n\r\n", "GET", "/", "", true},
		{"absolute", "GET http://Other.example:81/x HTTP/1.1\r\nHost: example.com\r\n\r\n", "GET", "/x", "other.example", true},
		{"absolute no path", "GET http://other.example HTTP/1.1\r\nHost: other.example\r\n\r\n", "GET", "/", "other.example", true},
		{"connect", "CONNECT api.example.com:443 HTTP/1.1\r\nHost: api.example.com:443\r\n\r\n", "CONNECT", "", "api.example.com", true},
		{"options star", "OPTIONS * HTTP/1.1\r\nHost: a.b\r\n\r\n", "OPTIONS", "*", "a.b", true},
		{"trailing body", "GET / HTTP/1.1\r\nHost: a.b\r\n\r\nGARBAGE", "GET", "/", "a.b", true},
		{"tab value", "GET / HTTP/1.1\r\nHost:\ta.b\t\r\nX:\r\n\r\n", "GET", "/", "a.b", true},

		{"lower method", "get / HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"unknown method", "BREW / HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"http2", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n", "", "", "", false},
		{"http09", "GET /\r\n\r\n", "", "", "", false},
		{"no host 1.1", "GET / HTTP/1.1\r\n\r\n", "", "", "", false},
		{"two hosts", "GET / HTTP/1.1\r\nHost: a.b\r\nHost: c.d\r\n\r\n", "", "", "", false},
		{"bare lf", "GET / HTTP/1.1\nHost: a.b\r\n\r\n", "", "", "", false},
		{"lf in header", "GET / HTTP/1.1\r\nHost: a.b\nX-Evil: 1\r\n\r\n", "", "", "", false},
		{"cr in header", "GET / HTTP/1.1\r\nHost: a.b\rX-Evil: 1\r\n\r\n", "", "", "", false},
		{"nul in header", "GET / HTTP/1.1\r\nHost: a.b\r\nX: a\x00b\r\n\r\n", "", "", "", false},
		{"folding", "GET / HTTP/1.1\r\nHost: a.b\r\nX: a\r\n b\r\n\r\n", "", "", "", false},
		{"space before colon", "GET / HTTP/1.1\r\nHost : a.b\r\n\r\n", "", "", "", false},
		{"no colon", "GET / HTTP/1.1\r\nHost a.b\r\n\r\n", "", "", "", false},
		{"bad host", "GET / HTTP/1.1\r\nHost: a b\r\n\r\n", "", "", "", false},
		{"userinfo host", "GET / HTTP/1.1\r\nHost: u@a.b\r\n\r\n", "", "", "", false},
		{"bad port", "GET / HTTP/1.1\r\nHost: a.b:99999\r\n\r\n", "", "", "", false},
		{"empty port", "GET / HTTP/1.1\r\nHost: a.b:\r\n\r\n", "", "", "", false},
		{"two colons", "GET / HTTP/1.1\r\nHost: a:b:c\r\n\r\n", "", "", "", false},
		{"bad v6", "GET / HTTP/1.1\r\nHost: [1.2.3.4]\r\n\r\n", "", "", "", false},
		{"v6 zone", "GET / HTTP/1.1\r\nHost: [fe80::1%25eth0]\r\n\r\n", "", "", "", false},
		{"space in target", "GET /a b HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"utf8 target", "GET /ü HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"double space", "GET  / HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"fragment", "GET /a#b HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"connect no port", "CONNECT a.b HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"star with get", "GET * HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"ftp scheme", "GET ftp://a.b/ HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"absolute userinfo", "GET http://u:p@a.b/ HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
		{"incomplete", "GET / HTTP/1.1\r\nHost: a.b\r\n", "", "", "", false},
		{"leading crlf", "\r\nGET / HTTP/1.1\r\nHost: a.b\r\n\r\n", "", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, p, h, ok := ParseHTTPHead([]byte(c.head))
			if m != c.method || p != c.path || h != c.host || ok != c.ok {
				t.Fatalf("ParseHTTPHead = %q %q %q %v; want %q %q %q %v", m, p, h, ok, c.method, c.path, c.host, c.ok)
			}
		})
	}
}

func sniffBytes(b []byte) (Result, *bufio.Reader) {
	r := bufio.NewReaderSize(bytes.NewReader(b), MaxPeek)
	return Sniff(r, nil, time.Second), r
}

func TestSniff(t *testing.T) {
	hello := clientHello(t, "sni.example")
	cases := []struct {
		name string
		b    []byte
		want Result
	}{
		{"tls", hello, Result{Protocol: TLS, Host: "sni.example"}},
		{"tls fragmented", fragment(hello, 7), Result{Protocol: TLS, Host: "sni.example"}},
		{"http", []byte("GET /x HTTP/1.1\r\nHost: h.example\r\n\r\n"), Result{Protocol: HTTP, Host: "h.example", Method: "GET", Path: "/x"}},
		{"http bad header", []byte("GET /x HTTP/1.1\r\nHost: h.example\r\nX y\r\n\r\n"), Result{Protocol: HTTP, Method: "GET", Path: "/x"}},
		{"http head incomplete", []byte("GET /x HTTP/1.1\r\nHost: h.example\r\n"), Result{Protocol: HTTP, Method: "GET", Path: "/x"}},
		{"tls big", fragment(clientHello(t, "big.example"), 1000), Result{Protocol: TLS, Host: "big.example"}},
		{"ssh", []byte("SSH-2.0-OpenSSH_9.6\r\n"), Result{}},
		{"ssh comment", []byte("SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.5\r\n"), Result{}},
		{"git", []byte("0033git-upload-pack /x.git\x00host=a\x00"), Result{}},
		{"irc", []byte("NICK me\r\nUSER me 0 * :me\r\n"), Result{}},
		{"redis inline", []byte("GET key\r\n"), Result{}},
		{"http09", []byte("GET /\r\n"), Result{}},
		{"binary", []byte{0, 1, 2, 3}, Result{}},
		{"empty", nil, Result{}},

		// Data that a TLS or HTTP server can read is never Unknown.
		{"partial method", []byte("GE"), Result{Protocol: HTTP, Partial: true}},
		{"partial line", []byte("GET /x HTTP/1."), Result{Protocol: HTTP, Partial: true}},
		{"bare lf", []byte("GET / HTTP/1.1\nHost: a.b\n\n"), Result{Protocol: HTTP, Partial: true}},
		{"leading crlf", []byte("\r\nGET / HTTP/1.1\r\nHost: a.b\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"unknown method", []byte("BREW / HTTP/1.1\r\nHost: a.b\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"long method", []byte(strings.Repeat("A", 40) + " / HTTP/1.1\r\nHost: a.b\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"lower method", []byte("get / HTTP/1.1\r\nHost: a.b\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"double space", []byte("GET  / HTTP/1.1\r\nHost: a.b\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"tab", []byte("GET\t/ HTTP/1.1\r\nHost: a.b\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"absolute unknown method", []byte("BREW HTTPS://a.b/ HTTP/1.1\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"connect", []byte("CONNECT a.b:443 HTTP/1.1\r\nHost: a.b:443\r\n\r\n"), Result{Protocol: HTTP, Host: "a.b", Method: "CONNECT"}},
		{"h2 preface", []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"), Result{Protocol: HTTP, Partial: true}},
		{"bad tls", []byte{0x16, 9, 9, 9, 9, 9}, Result{Protocol: TLS, Partial: true}},
		{"truncated tls", hello[:100], Result{Protocol: TLS, Partial: true}},
		{"tls byte only", []byte{0x16}, Result{Protocol: TLS, Partial: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, r := sniffBytes(c.b)
			if got != c.want {
				t.Fatalf("Sniff = %+v; want %+v", got, c.want)
			}
			rest, _ := io.ReadAll(r)
			if !bytes.Equal(rest, c.b) {
				t.Fatal("Sniff consumed data")
			}
		})
	}
}

func TestSniffLongHead(t *testing.T) {
	// A head larger than the peek limit is HTTP with no host.
	b := []byte("GET / HTTP/1.1\r\nX-Big: " + strings.Repeat("a", MaxPeek) + "\r\nHost: a.b\r\n\r\n")
	got, _ := sniffBytes(b)
	if got != (Result{Protocol: HTTP, Method: "GET", Path: "/"}) {
		t.Fatalf("Sniff = %+v", got)
	}
	// A request line larger than the limit is HTTP, but partial.
	b = []byte("GET /" + strings.Repeat("a", MaxPeek) + " HTTP/1.1\r\n\r\n")
	if got, _ := sniffBytes(b); got != (Result{Protocol: HTTP, Partial: true}) {
		t.Fatalf("Sniff = %+v", got)
	}
}

// TestSniffSlowClient sends the data in small parts and checks that Sniff
// waits for it.
func TestSniffSlowClient(t *testing.T) {
	for _, data := range [][]byte{
		fragment(clientHello(t, "slow.example"), 64),
		[]byte("POST /upload HTTP/1.1\r\nHost: slow.example\r\nContent-Length: 3\r\n\r\nabc"),
	} {
		c1, c2 := net.Pipe()
		go func() {
			for i := 0; i < len(data); i += 5 {
				if _, err := c1.Write(data[i:min(i+5, len(data))]); err != nil {
					return
				}
			}
		}()
		r := bufio.NewReaderSize(c2, MaxPeek)
		got := Sniff(r, c2.SetReadDeadline, 3*time.Second)
		if got.Host != "slow.example" {
			t.Fatalf("Sniff = %+v", got)
		}
		buf := make([]byte, len(data))
		if _, err := io.ReadFull(r, buf); err != nil || !bytes.Equal(buf, data) {
			t.Fatalf("read after Sniff: %v", err)
		}
		c1.Close()
		c2.Close()
	}
}

// TestSniffSlowPartial checks that a client that stops in the middle of a
// ClientHello or a request line gives a partial result, not Unknown, after
// the timeout (review finding: the sniffer failed open).
func TestSniffSlowPartial(t *testing.T) {
	hello := clientHello(t, "slow.example")
	for _, c := range []struct {
		data []byte
		want Result
	}{
		{hello[:1], Result{Protocol: TLS, Partial: true}},
		{hello[:len(hello)-1], Result{Protocol: TLS, Partial: true}},
		{[]byte("G"), Result{Protocol: HTTP, Partial: true}},
		{[]byte("GET / HTTP/1.1"), Result{Protocol: HTTP, Partial: true}},
		{[]byte("GET / HTTP/1.1\r\nHost: a.b\r\n"), Result{Protocol: HTTP, Method: "GET", Path: "/"}},
		{[]byte("SSH-2.0-x\r\n"), Result{}},
		// A token with no line end can still be a method.
		{[]byte("SSH-2.0-x"), Result{Protocol: HTTP, Partial: true}},
	} {
		c1, c2 := net.Pipe()
		go func() { _, _ = c1.Write(c.data) }()
		r := bufio.NewReaderSize(c2, MaxPeek)
		got := Sniff(r, c2.SetReadDeadline, 200*time.Millisecond)
		if got != c.want {
			t.Errorf("Sniff(%q) = %+v; want %+v", c.data, got, c.want)
		}
		c1.Close()
		c2.Close()
	}
}

// TestSniffServerFirst checks that a silent client gives Unknown after the
// timeout, and that the deadline is cleared.
func TestSniffServerFirst(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	r := bufio.NewReaderSize(c2, MaxPeek)
	start := time.Now()
	got := Sniff(r, c2.SetReadDeadline, 100*time.Millisecond)
	if got.Protocol != Unknown {
		t.Fatalf("Sniff = %+v", got)
	}
	if d := time.Since(start); d < 100*time.Millisecond-waittest.ClockStep || d > 20*time.Second {
		t.Fatalf("Sniff took %v", d)
	}
	go func() { _, _ = c1.Write([]byte("hello")) }()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(r, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("read after timeout: %q %v", buf, err)
	}
}

func FuzzParseClientHello(f *testing.F) {
	hello := clientHello(f, "fuzz.example")
	f.Add(hello)
	f.Add(fragment(hello, 33))
	f.Add(buildHello(nil))
	f.Add(buildHello(extBlock(sniExt("a.b"))))
	f.Add(buildHello(extBlock(sniExt("a.b", "c.d"))))
	f.Fuzz(func(t *testing.T, b []byte) {
		orig := append([]byte(nil), b...)
		host, ok := ParseClientHello(b)
		if !bytes.Equal(b, orig) {
			t.Fatal("ParseClientHello changed its input")
		}
		if !ok && host != "" {
			t.Fatal("host without ok")
		}
		if host != strings.ToLower(host) || len(host) > maxHostNameLen {
			t.Fatalf("bad host %q", host)
		}
	})
}

func FuzzParseHTTPHead(f *testing.F) {
	for _, s := range []string{
		"GET / HTTP/1.1\r\nHost: a.b\r\n\r\n",
		"GET http://a.b:80/x HTTP/1.1\r\nHost: a.b\r\n\r\n",
		"CONNECT a.b:443 HTTP/1.1\r\nHost: a.b:443\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: [::1]:80\r\n\r\n",
		"GET / HTTP/1.0\r\n\r\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		m, p, h, ok := ParseHTTPHead(b)
		if !ok {
			if m != "" || p != "" || h != "" {
				t.Fatal("values without ok")
			}
			return
		}
		if !methods[m] {
			t.Fatalf("bad method %q", m)
		}
		if h != strings.ToLower(h) || strings.ContainsAny(h, " \r\n\t@/") {
			t.Fatalf("bad host %q", h)
		}
		if strings.ContainsAny(p, " \r\n\t\x00") {
			t.Fatalf("bad path %q", p)
		}
	})
}

func FuzzSniff(f *testing.F) {
	f.Add(clientHello(f, "fuzz.example"))
	f.Add([]byte("GET / HTTP/1.1\r\nHost: a.b\r\n\r\n"))
	f.Add([]byte("SSH-2.0-x\r\n"))
	f.Add([]byte{0x16, 3, 1, 0, 1, 1})
	f.Add([]byte("GET / HTTP/1.1\nHost: a.b\n\n"))
	f.Add([]byte("\r\nBREW http://a.b/ HTTP/1.1\r\n\r\n"))
	f.Add([]byte("SSH-2.0-OpenSSH_9.6p1 Ubuntu\r\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, r := sniffBytes(b)
		rest, _ := io.ReadAll(r)
		if !bytes.Equal(rest, b) {
			t.Fatal("Sniff consumed data")
		}
		if got.Partial && (got.Host != "" || got.Method != "" || got.Path != "") {
			t.Fatalf("partial result with fields: %+v", got)
		}
		switch got.Protocol {
		case TLS:
			if b[0] != 0x16 {
				t.Fatalf("TLS result for data that is not a handshake record: %+v", got)
			}
			if got.Method != "" || got.Path != "" {
				t.Fatalf("TLS result with HTTP fields: %+v", got)
			}
			if h, ok := ParseClientHello(b); ok == got.Partial || h != got.Host {
				t.Fatalf("Sniff and ParseClientHello differ: %+v, %q %v", got, h, ok)
			}
		case HTTP:
			if got.Method == "" && !got.Partial {
				t.Fatalf("HTTP result with no method: %+v", got)
			}
		case Unknown:
			if got != (Result{}) {
				t.Fatalf("Unknown result with fields: %+v", got)
			}
			if len(b) > 0 && b[0] == 0x16 {
				t.Fatal("a handshake record gave Unknown")
			}
			// Data that the strict parser reads as a request line is
			// never Unknown.
			if i := bytes.Index(b, []byte("\r\n")); i >= 0 {
				if _, ok := parseRequestLine(b[:i]); ok {
					t.Fatalf("a valid request line gave Unknown: %q", b[:i])
				}
			}
		}
	})
}
