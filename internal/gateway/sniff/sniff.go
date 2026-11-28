// Package sniff reads the host name from the first bytes of a connection:
// the SNI of a TLS ClientHello, or the Host header of an HTTP/1.x request.
// The bytes come from the guest, so the parsers are strict and fuzzed.
//
// The classification fails closed. Data that a TLS or HTTP server can read
// is never Unknown: a ClientHello that is slow, too large or not valid, and
// a request line that the strict parser refuses but a lenient server can
// read, give TLS or HTTP with Partial set.
package sniff

import (
	"bufio"
	"time"
)

// Protocol is what the first bytes look like.
type Protocol int

// Protocols.
const (
	Unknown Protocol = iota
	TLS
	HTTP
)

// Result is the outcome of Sniff.
type Result struct {
	Protocol Protocol
	// Host is the SNI or the Host header without a port, in lower case.
	// Empty if not found.
	Host string
	// Method and Path are set for HTTP.
	Method string
	Path   string
	// Partial is true when the data starts as TLS or HTTP, but Sniff did
	// not get a complete and valid ClientHello or HTTP/1.x request line:
	// the client was too slow, the data is larger than MaxPeek, or it is
	// not valid. Host, Method and Path are then empty. A server can still
	// read the data as TLS or HTTP, so the caller must not handle the
	// stream as raw TCP.
	Partial bool
}

// Sniff peeks at the start of r with no consumption. It waits up to timeout
// for the client to send data; a server-speaks-first protocol (such as SMTP)
// gives Unknown after the timeout. It reads at most MaxPeek bytes, and never
// more than the buffer size of r. Use a reader of at least MaxPeek bytes.
//
// Data that starts with a TLS handshake record (the byte 0x16) gives TLS.
// For a complete and valid ClientHello, Host is its server name, or empty
// when it has none. Else Partial is true.
//
// Data that can start an HTTP/1.x request gives HTTP: empty lines, a method
// token, white space and a request target, on a first line that has
// "HTTP/". For a valid HTTP/1.x request line, Method and Path are set, and
// Host is the Host header when the request head is complete and valid in
// MaxPeek bytes. Else Partial is true.
//
// All other data gives Unknown. deadline sets the read deadline of the
// connection under r. It can be nil.
func Sniff(r *bufio.Reader, deadline func(time.Time) error, timeout time.Duration) Result {
	return sniff(r, deadline, timeout)
}

// MaxPeek is the largest number of bytes that Sniff reads. It is the
// largest handshake message that common TLS stacks accept (64 KiB), with
// the headers of the records that carry it.
const MaxPeek = 64<<10 + 5*recordHeaderLen

// ParseClientHello returns the SNI host name of a TLS ClientHello record.
// b starts with the first TLS record. The ClientHello can continue in more
// records. ok is true only for a complete and valid ClientHello that fits
// in MaxPeek bytes; host is empty when it has no server name.
func ParseClientHello(b []byte) (host string, ok bool) { return parseClientHello(b) }

// ParseHTTPHead returns the method, path and Host header of an HTTP/1.x
// request head. b starts with the request line and holds the complete head,
// up to and with the empty line; bytes after the head are ignored. For an
// absolute URL, host is the host of the URL. host has no port and is in
// lower case. It is empty for an HTTP/1.0 request with no Host header.
func ParseHTTPHead(b []byte) (method, path, host string, ok bool) { return parseHTTPHead(b) }
