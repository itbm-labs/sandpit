package sinks

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/neterr"
)

// The syslog sink (type syslog) sends each record as one RFC 5424
// message:
//
//	<PRI>1 TIMESTAMP HOSTNAME sandpitd PROCID MSGID - MSG
//
// PRI is the facility local0 (16) and the severity of the record. MSGID is
// the event type. There is no structured data. MSG is the JSON record,
// with no byte order mark.
//
// The network of the sink sets the transport and the framing:
//
//   - udp: one message in each datagram, at most maxDatagram bytes.
//   - tcp and tls: octet counting (RFC 6587 and RFC 5425): the length of
//     the message in decimal digits, a space and the message. tls uses TLS
//     1.2 or later and always checks the certificate of the server.
//   - unix: a local socket. A datagram socket gets one message in each
//     datagram. A stream socket gets each message followed by a line
//     break (the JSON record has no line break). With no address, the
//     sink uses the first socket of defaultSyslogSockets that it can
//     connect to.

// Values of the syslog messages.
const (
	// syslogFacility is the facility local0.
	syslogFacility = 16
	// syslogApp is the APP-NAME of the messages.
	syslogApp = "sandpitd"
	// maxDatagram is the largest message in one datagram: the largest
	// UDP payload over IPv4.
	maxDatagram = 65507
	// maxHostname and maxMsgID are the limits of RFC 5424.
	maxHostname = 255
	maxMsgID    = 32
	// syslogDialTimeout is the longest time to connect.
	syslogDialTimeout = 10 * time.Second
	// syslogWriteTimeout is the longest time of one write.
	syslogWriteTimeout = 30 * time.Second
	// maxCAFile is the largest tls_ca_file.
	maxCAFile = 1 << 20
	// maxServerData is the most data that the sink reads from a syslog
	// server before it closes the connection. A server must not send
	// data.
	maxServerData = 64 << 10
	// streamChunk is the size of the writes on a stream.
	streamChunk = 256 << 10
)

// defaultSyslogSockets are the usual paths of the local syslog socket:
// Linux, macOS and the BSD systems.
var defaultSyslogSockets = []string{"/dev/log", "/var/run/syslog", "/var/run/log"}

// framing is the way that a transport separates messages.
type framing int

const (
	// frameOctet: the length of the message, a space and the message.
	frameOctet framing = iota
	// frameDatagram: one message in each datagram.
	frameDatagram
	// frameLine: the message and a line break.
	frameLine
)

// syslogSender is the Sender of a syslog sink.
type syslogSender struct {
	network string
	address string
	caFile  string
	host    string
	pid     int

	conn  *syslogConn
	frame framing
	buf   []byte
}

// syslogConn is a connection to a syslog server.
type syslogConn struct {
	net.Conn
	// dead is set when the server closed a stream or sent too much
	// data. The next send connects again.
	dead atomic.Bool
}

// newSyslog makes the sender of a syslog sink. host is the HOSTNAME of
// the messages. The sender connects at the first send.
func newSyslog(s Spec, host string) (Sender, error) {
	network := s.SyslogNetwork()
	switch network {
	case config.SyslogUDP, config.SyslogTCP, config.SyslogTLS:
		if _, _, err := net.SplitHostPort(s.Address); err != nil {
			return nil, errors.New("the address of a syslog sink must be host:port")
		}
	case config.SyslogUnix:
	default:
		return nil, fmt.Errorf("the network of a syslog sink must be udp, tcp, tls or unix, not %q", cleanText(network, 16))
	}
	return &syslogSender{
		network: network,
		address: s.Address,
		caFile:  s.TLSCAFile,
		host:    syslogField(host, maxHostname),
		pid:     os.Getpid(),
	}, nil
}

// Send sends one message for each record. On an error, it closes the
// connection, and the next send connects again.
func (s *syslogSender) Send(ctx context.Context, batch []Record) (int, error) {
	if s.conn != nil && s.conn.dead.Load() {
		s.drop()
	}
	if s.conn == nil {
		if err := s.dial(ctx); err != nil {
			return 0, err
		}
	}
	c := s.conn
	// A stop of the worker ends a write at once.
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	var n int
	var err error
	if s.frame == frameDatagram {
		n, err = s.sendDatagrams(ctx, c, batch)
	} else {
		n, err = s.sendStream(ctx, c, batch)
	}
	if err != nil {
		s.drop()
		return n, fmt.Errorf("send to the syslog server: %w", err)
	}
	return n, nil
}

// setDeadline sets the deadline of the next write. It returns the error of
// ctx when ctx ended: the stop function of Send sets a deadline in the
// past when ctx ends, and this deadline must not replace it.
func setDeadline(ctx context.Context, c net.Conn) error {
	_ = c.SetWriteDeadline(time.Now().Add(syslogWriteTimeout))
	return ctx.Err()
}

// sendDatagrams sends one datagram for each record.
func (s *syslogSender) sendDatagrams(ctx context.Context, c net.Conn, batch []Record) (int, error) {
	for i, r := range batch {
		msg := syslogMessage(s.buf[:0], r, s.host, s.pid, maxDatagram)
		s.buf = msg
		if err := setDeadline(ctx, c); err != nil {
			return i, err
		}
		_, err := c.Write(msg)
		if neterr.Is(err, syscall.EMSGSIZE) {
			// The socket takes smaller datagrams, for example the local
			// socket of macOS. Send the short record in place of it.
			short := r
			short.JSON = truncated(r, len(r.JSON))
			msg = syslogMessage(s.buf[:0], short, s.host, s.pid, maxDatagram)
			s.buf = msg
			_, err = c.Write(msg)
		}
		if err != nil {
			return i, err
		}
	}
	return len(batch), nil
}

// sendStream sends the framed messages in writes of about streamChunk
// bytes.
func (s *syslogSender) sendStream(ctx context.Context, c net.Conn, batch []Record) (int, error) {
	sent := 0
	for sent < len(batch) {
		buf := s.buf[:0]
		var ends []int
		for _, r := range batch[sent:] {
			if len(buf) >= streamChunk {
				break
			}
			buf = appendFrame(buf, r, s.host, s.pid, s.frame)
			ends = append(ends, len(buf))
		}
		s.buf = buf
		if err := setDeadline(ctx, c); err != nil {
			return sent, err
		}
		w, err := c.Write(buf)
		if err != nil {
			// Count the messages that the write completed.
			for _, end := range ends {
				if end > w {
					break
				}
				sent++
			}
			return sent, err
		}
		sent += len(ends)
	}
	return sent, nil
}

// dial connects to the syslog server.
func (s *syslogSender) dial(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, syslogDialTimeout)
	defer cancel()
	var d net.Dialer
	var conn net.Conn
	var err error
	switch s.network {
	case config.SyslogUDP:
		conn, err = d.DialContext(ctx, "udp", s.address)
		s.frame = frameDatagram
	case config.SyslogTCP:
		conn, err = d.DialContext(ctx, "tcp", s.address)
		s.frame = frameOctet
	case config.SyslogTLS:
		var cfg *tls.Config
		if cfg, err = s.tlsConfig(); err != nil {
			return err
		}
		td := tls.Dialer{NetDialer: &d, Config: cfg}
		conn, err = td.DialContext(ctx, "tcp", s.address)
		s.frame = frameOctet
	case config.SyslogUnix:
		conn, s.frame, err = dialUnix(ctx, s.address)
	}
	if err != nil {
		return fmt.Errorf("connect to the syslog server: %w", err)
	}
	s.conn = &syslogConn{Conn: conn}
	if s.frame != frameDatagram {
		go s.conn.watch()
	}
	return nil
}

// dialUnix connects to a local syslog socket: the socket at path, or the
// first socket of defaultSyslogSockets when path is empty. It tries a
// datagram socket first, and then a stream socket.
func dialUnix(ctx context.Context, path string) (net.Conn, framing, error) {
	paths := defaultSyslogSockets
	if path != "" {
		paths = []string{path}
	}
	var d net.Dialer
	var first error
	for _, p := range paths {
		conn, err := d.DialContext(ctx, "unixgram", p)
		if err == nil {
			return conn, frameDatagram, nil
		}
		if first == nil {
			first = err
		}
		conn, err = d.DialContext(ctx, "unix", p)
		if err == nil {
			return conn, frameLine, nil
		}
	}
	return nil, frameDatagram, first
}

// tlsConfig returns the TLS settings for the server: the certificates of
// the system and of tls_ca_file. It reads tls_ca_file again for each
// connection, so a new file applies at the next connection.
func (s *syslogSender) tlsConfig() (*tls.Config, error) {
	host, _, err := net.SplitHostPort(s.address)
	if err != nil {
		return nil, errors.New("the address of a syslog sink must be host:port")
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if s.caFile != "" {
		pem, err := readFileLimit(s.caFile, maxCAFile)
		if err != nil {
			return nil, fmt.Errorf("read tls_ca_file: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("tls_ca_file has no PEM certificate")
		}
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: pool}, nil
}

// readFileLimit reads a file of at most limit bytes.
func readFileLimit(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("the file has more than %d bytes", limit)
	}
	return b, nil
}

// watch reads from a stream until it ends. A syslog server sends no data,
// so the data is discarded. When the server closes the stream, or sends
// more than maxServerData bytes, watch marks the connection dead.
func (c *syslogConn) watch() {
	buf := make([]byte, 512)
	total := 0
	for {
		n, err := c.Read(buf)
		total += n
		if total > maxServerData {
			c.dead.Store(true)
			c.Close()
			return
		}
		if err != nil {
			c.dead.Store(true)
			return
		}
	}
}

// drop closes the connection.
func (s *syslogSender) drop() {
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
}

// Close closes the connection.
func (s *syslogSender) Close() error {
	if s.conn == nil {
		return nil
	}
	err := s.conn.Close()
	s.conn = nil
	return err
}

// appendFrame appends the framed message of a record to dst.
func appendFrame(dst []byte, r Record, host string, pid int, f framing) []byte {
	switch f {
	case frameOctet:
		// The length comes first, so make the message, then move it.
		start := len(dst)
		dst = syslogMessage(dst, r, host, pid, 0)
		n := len(dst) - start
		prefix := strconv.AppendInt(nil, int64(n), 10)
		prefix = append(prefix, ' ')
		dst = append(dst, prefix...)
		copy(dst[start+len(prefix):], dst[start:start+n])
		copy(dst[start:], prefix)
		return dst
	case frameLine:
		dst = syslogMessage(dst, r, host, pid, 0)
		return append(dst, '\n')
	default:
		return syslogMessage(dst, r, host, pid, maxDatagram)
	}
}

// syslogMessage appends the RFC 5424 message of a record to dst. host
// must be a clean HOSTNAME (syslogField). When limit is not 0 and the
// message would be longer than limit bytes, the message has the short
// record of truncated in place of the record.
func syslogMessage(dst []byte, r Record, host string, pid int, limit int) []byte {
	start := len(dst)
	sev := min(max(int(r.Severity), 0), 7)
	dst = append(dst, '<')
	dst = strconv.AppendInt(dst, int64(syslogFacility*8+sev), 10)
	dst = append(dst, ">1 "...)
	if r.Time.IsZero() {
		dst = append(dst, '-')
	} else {
		dst = r.Time.UTC().AppendFormat(dst, "2006-01-02T15:04:05.000000Z07:00")
	}
	dst = append(dst, ' ')
	dst = append(dst, host...)
	dst = append(dst, ' ')
	dst = append(dst, syslogApp...)
	dst = append(dst, ' ')
	dst = strconv.AppendInt(dst, int64(pid), 10)
	dst = append(dst, ' ')
	dst = append(dst, syslogField(r.Type, maxMsgID)...)
	dst = append(dst, " - "...)
	body := oneLine(r.JSON)
	if limit > 0 && len(dst)-start+len(body) > limit {
		body = oneLine(truncated(r, len(r.JSON)))
		if len(dst)-start+len(body) > limit {
			body = body[:max(limit-(len(dst)-start), 0)]
		}
	}
	return append(dst, body...)
}

// oneLine returns b, or a copy of b with each line break replaced by a
// space. A record has no line break, so this is only a guard for the
// framing.
func oneLine(b []byte) []byte {
	if !bytes.ContainsAny(b, "\r\n") {
		return b
	}
	out := bytes.ReplaceAll(b, []byte{'\n'}, []byte{' '})
	return bytes.ReplaceAll(out, []byte{'\r'}, []byte{' '})
}

// syslogField returns s as a header field of RFC 5424: printable US-ASCII
// with no space, at most max bytes. Other bytes become "_". An empty
// field is "-" (the nil value).
func syslogField(s string, max int) string {
	if len(s) > max {
		s = s[:max]
	}
	b := []byte(s)
	for i, c := range b {
		if c < 33 || c > 126 {
			b[i] = '_'
		}
	}
	if len(b) == 0 {
		return "-"
	}
	return string(b)
}
