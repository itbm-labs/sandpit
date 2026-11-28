package sniff

import (
	"bufio"
	"bytes"
	"time"
)

func sniff(r *bufio.Reader, deadline func(time.Time) error, timeout time.Duration) Result {
	if r == nil {
		return Result{}
	}
	limit := min(MaxPeek, r.Size())
	if deadline != nil && timeout > 0 {
		_ = deadline(time.Now().Add(timeout))
		defer func() { _ = deadline(time.Time{}) }()
	}
	var hs httpScan
	need := 1
	for {
		b, err := r.Peek(need)
		if n := min(r.Buffered(), limit); n > len(b) {
			b, _ = r.Peek(n)
		}
		if len(b) == 0 {
			return Result{}
		}
		var res Result
		var next int
		if b[0] == recordTypeHandshake {
			res, next = classifyTLS(b, limit)
		} else {
			res, next = hs.classify(b, limit)
		}
		if next == 0 {
			return res
		}
		// res is the answer for the data that is here. More data can
		// change it only if the client sends more in time.
		if err != nil || next > limit || len(b) >= limit {
			return res
		}
		need = next
	}
}

// classifyTLS looks at the data of a TLS candidate. next is 0 when the
// result is final, else the length of data that the next step needs.
func classifyTLS(b []byte, limit int) (Result, int) {
	host, st, need := scanClientHello(b, limit)
	switch st {
	case statusDone:
		return Result{Protocol: TLS, Host: host}, 0
	case statusMore:
		return Result{Protocol: TLS, Partial: true}, need
	default:
		return Result{Protocol: TLS, Partial: true}, 0
	}
}

// States of the scan of the first line of an HTTP candidate.
const (
	lineLead  = iota // empty lines before the request line
	lineToken        // the method token
	lineSpace        // white space after the method
	lineAbs          // the scheme of an absolute target
	lineRest         // the rest of the line
)

// Results of scanLine.
const (
	lineNo   = iota // the data is not HTTP
	lineMore        // the data can be HTTP; more data is necessary
	lineDone        // the first line is complete
)

// httpScan holds the state of an HTTP classification across calls, so
// that a slow client does not make the scan quadratic.
type httpScan struct {
	st  int
	pos int // the next byte to scan
	// lineAt is the offset of the request line, after empty lines.
	lineAt int
	// tokEnd is the offset of the end of the method token.
	tokEnd int
	// absAt is the offset of an absolute target.
	absAt int
	// lineEnd is the offset of the LF at the end of the request line, or
	// 0 when it is not found yet.
	lineEnd int
	rl      requestLine
	// scanned is the offset where the search for the end of the head
	// continues.
	scanned int
}

// scanLine checks the first line as a lenient HTTP server reads it: empty
// lines, a token, spaces or tabs, a target, and a line end. The target
// must start with "/", "*" or an http or https URL, unless the token is a
// known method. A control character other than a tab or a CR ends the
// check with lineNo, because no server reads it in a request line.
func (s *httpScan) scanLine(b []byte) int {
	for ; s.pos < len(b); s.pos++ {
		c := b[s.pos]
		switch s.st {
		case lineLead:
			if c == '\r' || c == '\n' {
				continue
			}
			if !isTokenChar(c) {
				return lineNo
			}
			s.lineAt, s.st = s.pos, lineToken
		case lineToken:
			if isTokenChar(c) {
				continue
			}
			if c != ' ' && c != '\t' {
				return lineNo
			}
			s.tokEnd, s.st = s.pos, lineSpace
		case lineSpace:
			switch {
			case c == ' ' || c == '\t':
				continue
			case methods[string(b[s.lineAt:s.tokEnd])], c == '/', c == '*':
				s.st = lineRest
			case c == 'h' || c == 'H':
				s.absAt, s.st = s.pos, lineAbs
			default:
				return lineNo
			}
		case lineAbs:
			// "http://" or "https://", in any case.
			t := lower(b[s.absAt : s.pos+1])
			if !bytes.HasPrefix([]byte("http://"), t) && !bytes.HasPrefix([]byte("https://"), t) {
				return lineNo
			}
			if bytes.HasSuffix(t, []byte("://")) {
				s.st = lineRest
			}
		case lineRest:
			if c == '\n' {
				s.lineEnd = s.pos
				return lineDone
			}
			if c < 0x20 && c != '\t' && c != '\r' || c == 0x7f {
				return lineNo
			}
		}
	}
	return lineMore
}

func lower(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

func (s *httpScan) classify(b []byte, limit int) (Result, int) {
	partial := Result{Protocol: HTTP, Partial: true}
	if s.lineEnd == 0 {
		switch s.scanLine(b) {
		case lineNo:
			return Result{}, 0
		case lineMore:
			return partial, len(b) + 1
		}
		line := b[s.lineAt:s.lineEnd]
		if !bytes.Contains(lower(line), []byte("http/")) {
			// No version: not HTTP/1.x. An HTTP/0.9 request has no Host
			// header either.
			return Result{}, 0
		}
		// The strict parser takes only a request line at the start that
		// ends with CRLF.
		ok := s.lineAt == 0 && line[len(line)-1] == '\r'
		if ok {
			s.rl, ok = parseRequestLine(line[:len(line)-1])
		}
		if !ok {
			return partial, 0
		}
		s.scanned = s.lineEnd - 1
	}
	res := Result{Protocol: HTTP, Method: s.rl.method, Path: s.rl.path}
	// The head ends with an empty line. The CRLF of the request line can
	// be the start of the CRLFCRLF.
	from := s.scanned
	i := bytes.Index(b[from:], []byte("\r\n\r\n"))
	if i < 0 {
		s.scanned = max(len(b)-3, from)
		return res, len(b) + 1
	}
	end := from + i + 4
	if _, _, host, ok := parseHTTPHead(b[:end]); ok {
		res.Host = host
	}
	return res, 0
}
