package mcpserve

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// maxBadLines is the number of lines in a row with no JSON-RPC message that
// ends a session: the program on the other side is then no MCP client.
const maxBadLines = 20

// errBadLines is the error of a session that maxBadLines ended.
var errBadLines = fmt.Errorf("the client sent %d lines in a row that are not JSON-RPC messages, so the server stopped", maxBadLines)

// The answers to a line with no JSON-RPC message.
const (
	notJSON    = "The line is not valid JSON. Send one JSON-RPC message on each line."
	notMessage = "The line is not a JSON-RPC message."
	tooLong    = "The line is too long."
)

// messageLines passes the lines of a client that hold a JSON-RPC message or
// a batch of messages. The transport of the go-sdk ends the session at
// another line. messageLines answers such a line with a JSON-RPC error and
// the ID null, and goes on with the next line. It ends with errBadLines
// after maxBadLines such lines in a row. It drops empty lines. It never puts
// the text of a line in the log or in an answer.
type messageLines struct {
	r   *bufio.Reader
	w   io.Writer
	max int
	log *slog.Logger

	line []byte
	// out is the rest of the line for Read. It uses the memory of line.
	out []byte
	bad int
	// logged tells that the log has a line about the first bad line.
	logged bool
	err    error
}

func newMessageLines(r io.Reader, w io.Writer, max int, log *slog.Logger) *messageLines {
	return &messageLines{r: bufio.NewReaderSize(r, 32<<10), w: w, max: max, log: log}
}

// Read implements io.Reader.
func (m *messageLines) Read(p []byte) (int, error) {
	for len(m.out) == 0 {
		if m.err != nil {
			return 0, m.err
		}
		m.err = m.next()
	}
	n := copy(p, m.out)
	m.out = m.out[n:]
	return n, nil
}

// next reads one line. It sets out, or answers the line. The last line of
// the input can have no "\n".
func (m *messageLines) next() error {
	m.line = m.line[:0]
	long := false
	var rerr error
	for {
		part, err := m.r.ReadSlice('\n')
		if long = long || len(m.line)+len(part) > m.max; !long {
			m.line = append(m.line, part...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		rerr = err
		break
	}
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return rerr
	}
	line := bytes.TrimSpace(m.line)
	code, text := int64(0), ""
	switch {
	case long:
		code, text = jsonrpc.CodeInvalidRequest, tooLong
	case len(line) == 0:
		return rerr
	case !json.Valid(line):
		code, text = jsonrpc.CodeParseError, notJSON
	case !isMessage(line):
		code, text = jsonrpc.CodeInvalidRequest, notMessage
	default:
		m.bad = 0
		m.line = append(line, '\n')
		m.out = m.line
		return rerr
	}
	if err := m.refuse(code, text); err != nil {
		return err
	}
	return rerr
}

// refuse answers a line with no JSON-RPC message.
func (m *messageLines) refuse(code int64, text string) error {
	m.bad++
	if !m.logged {
		m.logged = true
		m.log.Warn("the client sent a line that is not a JSON-RPC message", "reason", text)
	}
	if m.bad >= maxBadLines {
		return errBadLines
	}
	// The go-sdk does not write the ID null, so write the answer here.
	if _, err := fmt.Fprintf(m.w, `{"jsonrpc":"2.0","id":null,"error":{"code":%d,"message":%q}}`+"\n", code, text); err != nil {
		return err
	}
	return nil
}

// isMessage tells if valid JSON is a JSON-RPC message or a batch of
// messages.
func isMessage(line []byte) bool {
	if line[0] != '[' {
		_, err := jsonrpc.DecodeMessage(line)
		return err == nil
	}
	var batch []json.RawMessage
	if json.Unmarshal(line, &batch) != nil || len(batch) == 0 {
		return false
	}
	for _, msg := range batch {
		if _, err := jsonrpc.DecodeMessage(msg); err != nil {
			return false
		}
	}
	return true
}

// lockedWriter lets the session and messageLines write whole lines to the
// same output.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// Close does nothing: the caller owns the output.
func (l *lockedWriter) Close() error { return nil }
