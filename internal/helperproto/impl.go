package helperproto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"time"

	"github.com/hashicorp/yamux"
)

func writeFrame(w io.Writer, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame of %d bytes is larger than %d", len(payload), MaxFrame)
	}
	buf := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(buf, uint32(len(payload)))
	copy(buf[4:], payload)
	_, err := w.Write(buf)
	return err
}

func readFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrame {
		return nil, fmt.Errorf("frame of %d bytes is larger than %d", n, MaxFrame)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf, nil
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFrame(w, b)
}

func readJSON(r io.Reader, v any) error {
	b, err := readFrame(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type session struct {
	ys   *yamux.Session
	conn net.Conn
	// peer are the features of the other side.
	peer []string
}

// features are the features of this side, for each session.
var features = []string{FeatureHalfClose, FeatureDropReport}

// streamCloseTimeout is the close timer of a stream in a session with no
// FeatureHalfClose: the default of yamux. Tests change it.
var streamCloseTimeout = 5 * time.Minute

func hasFeature(list []string, f string) bool {
	for _, x := range list {
		if x == f {
			return true
		}
	}
	return false
}

// yamuxConfig is the yamux configuration of a session. peer are the
// features of the other side.
func yamuxConfig(peer []string) *yamux.Config {
	c := yamux.DefaultConfig()
	c.LogOutput = io.Discard
	c.EnableKeepAlive = true
	c.KeepAliveInterval = 15 * time.Second
	c.ConnectionWriteTimeout = 30 * time.Second
	c.MaxStreamWindowSize = 1 << 20
	c.AcceptBacklog = 1024
	if hasFeature(features, FeatureHalfClose) && hasFeature(peer, FeatureHalfClose) {
		// Close is the half-close of a stream (see FeatureHalfClose). A
		// close timer would reset a half-closed stream that still carries
		// data, and end the download of a guest that sent its request
		// and then closed its write side.
		c.StreamCloseTimeout = 0
	} else {
		c.StreamCloseTimeout = streamCloseTimeout
	}
	return c
}

const handshakeTimeout = 10 * time.Second

func client(conn net.Conn) (*Session, Hello, error) {
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	var h Hello
	if err := readJSON(conn, &h); err != nil {
		return nil, h, fmt.Errorf("read hello: %w", err)
	}
	if h.Version != Version {
		_ = writeJSON(conn, HelloAck{Version: Version, Error: "unsupported version"})
		return nil, h, fmt.Errorf("helper protocol version %d, want %d", h.Version, Version)
	}
	if err := writeJSON(conn, HelloAck{Version: Version, Features: features}); err != nil {
		return nil, h, err
	}
	_ = conn.SetDeadline(time.Time{})
	ys, err := yamux.Client(conn, yamuxConfig(h.Features))
	if err != nil {
		return nil, h, err
	}
	return &Session{impl: &session{ys: ys, conn: conn, peer: h.Features}}, h, nil
}

func server(conn net.Conn, hello Hello) (*Session, error) {
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	hello.Version = Version
	hello.Features = slices.Concat(features, slices.DeleteFunc(slices.Clone(hello.Features), func(f string) bool {
		return slices.Contains(features, f)
	}))
	if err := writeJSON(conn, hello); err != nil {
		return nil, err
	}
	var ack HelloAck
	if err := readJSON(conn, &ack); err != nil {
		return nil, fmt.Errorf("read hello ack: %w", err)
	}
	if ack.Error != "" {
		return nil, errors.New("daemon refused the session: " + ack.Error)
	}
	_ = conn.SetDeadline(time.Time{})
	ys, err := yamux.Server(conn, yamuxConfig(ack.Features))
	if err != nil {
		return nil, err
	}
	return &Session{impl: &session{ys: ys, conn: conn, peer: ack.Features}}, nil
}

func (s *session) accept() (StreamHeader, net.Conn, error) {
	for {
		st, err := s.ys.AcceptStream()
		if err != nil {
			return StreamHeader{}, nil, err
		}
		_ = st.SetReadDeadline(time.Now().Add(handshakeTimeout))
		var h StreamHeader
		if err := readJSON(st, &h); err != nil {
			st.Close()
			continue // A bad stream must not end the session.
		}
		_ = st.SetReadDeadline(time.Time{})
		return h, st, nil
	}
}

func (s *session) open(h StreamHeader) (net.Conn, error) {
	st, err := s.ys.OpenStream()
	if err != nil {
		return nil, err
	}
	if err := writeJSON(st, h); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

func (s *session) control(req ControlRequest) (ControlResponse, error) {
	st, err := s.open(StreamHeader{Type: TypeControl})
	if err != nil {
		return ControlResponse{}, err
	}
	defer st.Close()
	timeout := 30*time.Second + time.Duration(req.TimeoutMS)*time.Millisecond
	_ = st.SetDeadline(time.Now().Add(timeout))
	// The helper ends the session directly after its answer to OpShutdown.
	// yamux can then report the end of the session as the result of the
	// write, although the helper got the request. The answer is in the
	// buffer of the stream, so read it before the error counts.
	werr := writeJSON(st, req)
	if werr != nil && !errors.Is(werr, yamux.ErrSessionShutdown) {
		return ControlResponse{}, werr
	}
	var resp ControlResponse
	if err := readJSON(st, &resp); err != nil {
		if werr != nil {
			err = werr
		}
		return ControlResponse{}, err
	}
	if !resp.OK && resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

func (s *session) close() error {
	err := s.ys.Close()
	s.conn.Close()
	return err
}

func (s *session) done() <-chan struct{} { return s.ys.CloseChan() }
