// Package sniff reads the host name from the first bytes of a connection:
// the SNI of a TLS ClientHello, or the Host header of an HTTP/1.x request.
// The bytes come from the guest, so the parsers are strict and fuzzed.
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
}

// Sniff peeks at the start of r with no consumption. It waits up to timeout
// for the client to send data; a server-speaks-first protocol (such as SSH)
// gives Unknown after the timeout. It reads at most 16 KiB.
func Sniff(r *bufio.Reader, deadline func(time.Time) error, timeout time.Duration) Result {
	return sniff(r, deadline, timeout)
}

// ParseClientHello returns the SNI host name of a TLS ClientHello record.
func ParseClientHello(b []byte) (host string, ok bool) { return parseClientHello(b) }

// ParseHTTPHead returns the method, path and Host header of an HTTP/1.x
// request head.
func ParseHTTPHead(b []byte) (method, path, host string, ok bool) { return parseHTTPHead(b) }
