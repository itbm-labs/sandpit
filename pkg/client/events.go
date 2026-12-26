package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// EventFilter selects events and controls the event stream.
type EventFilter struct {
	// Types selects event types, for example "network.decision". Empty
	// selects all types.
	Types []string
	// Sandbox selects the events of one sandbox.
	Sandbox string
	// LastEventID continues after this sequence number.
	LastEventID string
	// NoReconnect stops the stream at the first connection error. By
	// default, the stream connects again with a backoff and sends
	// Last-Event-ID, so that no event is lost.
	NoReconnect bool
	// OnReconnect, if set, is called before each new connection, with the
	// error that ended the last one.
	OnReconnect func(err error)
	// ShowsNotifications tells the daemon that this program shows the
	// "notification" events to the user. While the stream is open, the
	// daemon does not show desktop notifications itself. An older daemon
	// ignores it.
	ShowsNotifications bool
}

// ErrStreamClosed is returned by EventStream.Next after Close.
var ErrStreamClosed = errors.New("the event stream is closed")

// Limits of the SSE reader.
const (
	maxSSELine = 1 << 20
	maxSSEData = 4 << 20
)

// EventStream reads server-sent events from GET /v1/events.
type EventStream struct {
	c      *Client
	ctx    context.Context
	filter EventFilter

	mu     sync.Mutex
	body   io.ReadCloser
	reader *sseReader
	closed bool

	lastID string
	retry  time.Duration
}

// Events opens the event stream. It returns an error if the first
// connection fails. Call Next to read events, and Close at the end.
func (c *Client) Events(ctx context.Context, f EventFilter) (*EventStream, error) {
	s := &EventStream{c: c, ctx: ctx, filter: f, lastID: f.LastEventID}
	if err := s.connect(); err != nil {
		return nil, err
	}
	return s, nil
}

// LastEventID returns the ID of the last event that Next returned.
func (s *EventStream) LastEventID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastID
}

func (s *EventStream) connect() error {
	params := &api.GetEventsParams{}
	if len(s.filter.Types) > 0 {
		t := strings.Join(s.filter.Types, ",")
		params.Types = &t
	}
	if s.filter.Sandbox != "" {
		sb := s.filter.Sandbox
		params.Sandbox = &sb
	}
	if s.filter.ShowsNotifications {
		shows := true
		params.ShowsNotifications = &shows
	}
	s.mu.Lock()
	if s.lastID != "" {
		id := s.lastID
		params.LastEventID = &id
	}
	s.mu.Unlock()
	resp, err := s.c.api.GetEvents(s.ctx, params, func(_ context.Context, req *http.Request) error {
		req.Header.Set("Accept", "text/event-stream")
		return nil
	})
	if err != nil {
		return s.c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return readError(resp)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		resp.Body.Close()
		return ErrStreamClosed
	}
	s.body = resp.Body
	s.reader = newSSEReader(resp.Body)
	return nil
}

// Next returns the next event. It blocks until an event comes, the context
// ends, or Close is called. When the connection breaks, Next connects again
// (unless NoReconnect is set).
func (s *EventStream) Next() (api.Event, error) {
	backoff := 200 * time.Millisecond
	for {
		s.mu.Lock()
		r, closed := s.reader, s.closed
		s.mu.Unlock()
		if closed {
			return api.Event{}, ErrStreamClosed
		}
		var err error
		if r != nil {
			var msg sseMessage
			msg, err = r.next()
			if err == nil {
				if msg.retry > 0 {
					s.retry = msg.retry
				}
				ev, ok, derr := decodeEvent(msg)
				if derr != nil {
					return api.Event{}, derr
				}
				if msg.hasID {
					s.mu.Lock()
					s.lastID = msg.id
					s.mu.Unlock()
				}
				if ok {
					return ev, nil
				}
				continue
			}
		}
		if cerr := s.ctx.Err(); cerr != nil {
			s.Close()
			return api.Event{}, cerr
		}
		s.mu.Lock()
		closed = s.closed
		if s.body != nil {
			s.body.Close()
			s.body, s.reader = nil, nil
		}
		s.mu.Unlock()
		if closed {
			return api.Event{}, ErrStreamClosed
		}
		if s.filter.NoReconnect {
			if err == nil {
				err = io.EOF
			}
			return api.Event{}, fmt.Errorf("event stream ended: %w", err)
		}
		if s.filter.OnReconnect != nil {
			s.filter.OnReconnect(err)
		}
		wait := backoff
		if s.retry > 0 && s.retry > wait {
			wait = s.retry
		}
		t := time.NewTimer(wait)
		select {
		case <-s.ctx.Done():
			t.Stop()
			s.Close()
			return api.Event{}, s.ctx.Err()
		case <-t.C:
		}
		backoff *= 2
		if backoff > 5*time.Second {
			backoff = 5 * time.Second
		}
		if cerr := s.connect(); cerr != nil {
			if refused(cerr) || errors.Is(cerr, ErrStreamClosed) {
				return api.Event{}, cerr
			}
			continue
		}
		backoff = 200 * time.Millisecond
	}
}

// Close ends the stream. A blocked Next returns ErrStreamClosed.
func (s *EventStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.body != nil {
		s.body.Close()
		s.body, s.reader = nil, nil
	}
	return nil
}

// refused tells if the daemon, or the server in front of it, refused a
// request. An event stream does not connect again after it, because the
// answer stays the same until the user changes something.
func refused(err error) bool {
	var ae *Error
	if errors.As(err, &ae) {
		return ae.Status >= 400 && ae.Status < 500
	}
	var ge *GatewayError
	return errors.As(err, &ge) && ge.Status < 500
}

func decodeEvent(msg sseMessage) (api.Event, bool, error) {
	if msg.data == "" {
		return api.Event{}, false, nil
	}
	var ev api.Event
	if err := json.Unmarshal([]byte(msg.data), &ev); err != nil {
		return api.Event{}, false, fmt.Errorf("bad event from the daemon: %w", err)
	}
	if ev.Type == "" {
		ev.Type = msg.event
	}
	if ev.Seq == 0 && msg.hasID {
		if n, err := strconv.ParseInt(msg.id, 10, 64); err == nil {
			ev.Seq = n
		}
	}
	return ev, true, nil
}

// sseMessage is one server-sent event.
type sseMessage struct {
	id    string
	hasID bool
	event string
	data  string
	retry time.Duration
}

// sseReader parses a text/event-stream (WHATWG HTML, "Server-sent events").
type sseReader struct {
	r *bufio.Reader
}

func newSSEReader(r io.Reader) *sseReader { return &sseReader{r: bufio.NewReaderSize(r, 32<<10)} }

var errSSELine = errors.New("event stream line is too long")

func (s *sseReader) readLine() (string, error) {
	var buf []byte
	for {
		chunk, err := s.r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > maxSSELine {
			return "", errSSELine
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF && len(buf) > 0 {
				return "", io.ErrUnexpectedEOF
			}
			return "", err
		}
		line := buf[:len(buf)-1]
		line = bytes.TrimSuffix(line, []byte{'\r'})
		return string(line), nil
	}
}

// next returns the next message. A message with no data and no ID (for
// example a comment) is skipped.
func (s *sseReader) next() (sseMessage, error) {
	var (
		msg     sseMessage
		data    strings.Builder
		hasData bool
	)
	for {
		line, err := s.readLine()
		if err != nil {
			return sseMessage{}, err
		}
		if line == "" {
			if hasData || msg.hasID || msg.retry > 0 {
				msg.data = data.String()
				return msg, nil
			}
			msg = sseMessage{}
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if found {
			value = strings.TrimPrefix(value, " ")
		}
		switch field {
		case "id":
			if !strings.ContainsRune(value, 0) {
				msg.id, msg.hasID = value, true
			}
		case "event":
			msg.event = value
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			if data.Len()+len(value) > maxSSEData {
				return sseMessage{}, errors.New("event data is too large")
			}
			data.WriteString(value)
			hasData = true
		case "retry":
			if n, err := strconv.Atoi(value); err == nil && n >= 0 && n <= 60000 {
				msg.retry = time.Duration(n) * time.Millisecond
			}
		}
	}
}
