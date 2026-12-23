package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of the OCSF export: the network decision records
// and the events of the daemon as OCSF 1.10.0 records, one JSON object on
// each line (application/x-ndjson). The records hold data from sandboxes,
// for example host names and paths, so they are untrusted. Show them only
// as escaped text.

// ndjsonType is the media type of the OCSF streams.
const ndjsonType = "application/x-ndjson"

// maxOCSFRecord is the largest OCSF record (one line) that RawEventStream
// reads.
const maxOCSFRecord = 4 << 20

// PolicyLogOCSF returns the network decision records of PolicyLog as OCSF
// records: one record as JSON on each line, oldest first. params can be
// nil. The default limit is 1000 records, and the daemon reads a limit
// above 100000 as 100000. The caller must close the stream.
func (c *Client) PolicyLogOCSF(ctx context.Context, params *api.GetPolicyLogOCSFParams) (io.ReadCloser, error) {
	resp, err := c.api.GetPolicyLogOCSF(ctx, params, acceptNDJSON)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

func acceptNDJSON(_ context.Context, req *http.Request) error {
	req.Header.Set("Accept", ndjsonType)
	return nil
}

// RawEventStream reads the events of the daemon as OCSF records, from GET
// /v1/events?format=ocsf. Next returns each record as raw JSON.
//
// When the connection breaks, the stream connects again, as EventStream
// does. A record with metadata.sequence (the sequence number of the event)
// sets the Last-Event-ID that the stream sends when it connects again, so
// that the daemon can send the records that the stream did not get. When
// the records have no sequence number, the records of the time with no
// connection are lost. Set EventFilter.NoReconnect to stop at the first
// connection error.
type RawEventStream struct {
	c      *Client
	ctx    context.Context
	filter EventFilter

	mu     sync.Mutex
	body   io.ReadCloser
	reader *ndjsonReader
	closed bool

	lastID string
}

// OCSFEvents opens the event stream in the OCSF format. f selects the
// events, as for Events. It returns an error if the first connection
// fails. Call Next to read records, and Close at the end.
func (c *Client) OCSFEvents(ctx context.Context, f EventFilter) (*RawEventStream, error) {
	s := &RawEventStream{c: c, ctx: ctx, filter: f, lastID: f.LastEventID}
	if err := s.connect(); err != nil {
		return nil, err
	}
	return s, nil
}

// LastEventID returns the sequence number of the last record that Next
// returned and that had metadata.sequence, or EventFilter.LastEventID.
func (s *RawEventStream) LastEventID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastID
}

func (s *RawEventStream) connect() error {
	format := api.GetEventsParamsFormatOcsf
	params := &api.GetEventsParams{Format: &format}
	if len(s.filter.Types) > 0 {
		t := strings.Join(s.filter.Types, ",")
		params.Types = &t
	}
	if s.filter.Sandbox != "" {
		sb := s.filter.Sandbox
		params.Sandbox = &sb
	}
	s.mu.Lock()
	if s.lastID != "" {
		id := s.lastID
		params.LastEventID = &id
	}
	s.mu.Unlock()
	resp, err := s.c.api.GetEvents(s.ctx, params, acceptNDJSON)
	if err != nil {
		return s.c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return readError(resp)
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != ndjsonType {
		resp.Body.Close()
		return fmt.Errorf("%w: the answer has the type %q, not %s", errNotOCSF, mt, ndjsonType)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		resp.Body.Close()
		return ErrStreamClosed
	}
	s.body = resp.Body
	s.reader = newNDJSONReader(resp.Body)
	return nil
}

// Next returns the next OCSF record. It blocks until a record comes, the
// context ends, or Close is called. A line that is not a JSON object, or
// that is larger than 4 MiB, gives an error, and the next call reads the
// next line. When the connection breaks, Next connects again (unless
// NoReconnect is set). When the daemon refuses the new connection (HTTP
// 4xx), or its answer is not an OCSF stream, Next returns the error and
// the stream does not connect again.
func (s *RawEventStream) Next() (json.RawMessage, error) {
	backoff := 200 * time.Millisecond
	for {
		s.mu.Lock()
		r, closed := s.reader, s.closed
		s.mu.Unlock()
		if closed {
			return nil, ErrStreamClosed
		}
		var err error
		if r != nil {
			var (
				rec json.RawMessage
				seq string
			)
			rec, seq, err = r.next()
			if err == nil {
				if seq != "" {
					s.mu.Lock()
					s.lastID = seq
					s.mu.Unlock()
				}
				return rec, nil
			}
			if errors.Is(err, errBadOCSFRecord) {
				return nil, err
			}
		}
		if cerr := s.ctx.Err(); cerr != nil {
			s.Close()
			return nil, cerr
		}
		s.mu.Lock()
		closed = s.closed
		if s.body != nil {
			s.body.Close()
			s.body, s.reader = nil, nil
		}
		s.mu.Unlock()
		if closed {
			return nil, ErrStreamClosed
		}
		if s.filter.NoReconnect {
			if err == nil {
				err = io.EOF
			}
			return nil, fmt.Errorf("event stream ended: %w", err)
		}
		if s.filter.OnReconnect != nil {
			s.filter.OnReconnect(err)
		}
		t := time.NewTimer(backoff)
		select {
		case <-s.ctx.Done():
			t.Stop()
			s.Close()
			return nil, s.ctx.Err()
		case <-t.C:
		}
		backoff = min(backoff*2, 5*time.Second)
		if cerr := s.connect(); cerr != nil {
			var ae *Error
			if errors.As(cerr, &ae) && ae.Status >= 400 && ae.Status < 500 {
				return nil, cerr
			}
			if errors.Is(cerr, ErrStreamClosed) || errors.Is(cerr, errNotOCSF) {
				return nil, cerr
			}
			continue
		}
		backoff = 200 * time.Millisecond
	}
}

// Close ends the stream. A blocked Next returns ErrStreamClosed.
func (s *RawEventStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.body != nil {
		s.body.Close()
		s.body, s.reader = nil, nil
	}
	return nil
}

// errNotOCSF is the error of an answer that is not an OCSF stream, for
// example from an older daemon that does not know format=ocsf. The stream
// does not connect again after it.
var errNotOCSF = errors.New("the daemon did not send OCSF records")

// errBadOCSFRecord is the error of one line that is not an OCSF record.
// The stream can go on after it.
var errBadOCSFRecord = errors.New("bad OCSF record from the daemon")

// ndjsonReader reads JSON lines. Each line that is not empty must be a
// JSON object of at most maxOCSFRecord bytes.
type ndjsonReader struct {
	r *bufio.Reader
}

func newNDJSONReader(r io.Reader) *ndjsonReader {
	return &ndjsonReader{r: bufio.NewReaderSize(r, 32<<10)}
}

// next returns the next record, and its metadata.sequence as text, or "".
// A line that is not a record gives an error that wraps errBadOCSFRecord.
// An error of the stream, for example io.EOF, ends the reader.
func (n *ndjsonReader) next() (json.RawMessage, string, error) {
	for {
		line, err := n.readLine()
		if err != nil {
			return nil, "", err
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if line[0] != '{' {
			return nil, "", fmt.Errorf("%w: a line is not a JSON object", errBadOCSFRecord)
		}
		// Unmarshal checks that the whole line is valid JSON.
		var head struct {
			Metadata json.RawMessage `json:"metadata"`
		}
		if err := json.Unmarshal(line, &head); err != nil {
			return nil, "", fmt.Errorf("%w: %v", errBadOCSFRecord, err)
		}
		return json.RawMessage(line), sequenceOf(head.Metadata), nil
	}
}

// sequenceOf returns metadata.sequence of an OCSF record as text, when it
// is a positive integer, or "".
func sequenceOf(metadata json.RawMessage) string {
	if len(metadata) == 0 || metadata[0] != '{' {
		return ""
	}
	var m struct {
		Sequence json.RawMessage `json:"sequence"`
	}
	if json.Unmarshal(metadata, &m) != nil {
		return ""
	}
	v, err := strconv.ParseInt(string(m.Sequence), 10, 64)
	if err != nil || v <= 0 {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

// readLine returns the next line with no line end. A line that is larger
// than maxOCSFRecord gives an error that wraps errBadOCSFRecord, and the
// reader drops the rest of the line. The last line can have no line end.
func (n *ndjsonReader) readLine() ([]byte, error) {
	var (
		buf  []byte
		over bool
	)
	for {
		chunk, err := n.r.ReadSlice('\n')
		if !over {
			buf = append(buf, chunk...)
			if len(bytes.TrimSuffix(buf, []byte{'\n'})) > maxOCSFRecord {
				over, buf = true, nil
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && (err != io.EOF || (len(buf) == 0 && !over)) {
			return nil, err
		}
		if over {
			return nil, fmt.Errorf("%w: a record is larger than %d MiB", errBadOCSFRecord, maxOCSFRecord>>20)
		}
		return bytes.TrimSuffix(buf, []byte{'\n'}), nil
	}
}
