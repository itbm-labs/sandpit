package usage

import (
	"io"
	"sync"
)

// NewBody returns the body of an answer of e. It gives done the numbers one
// time: with the last numbers, at the end of the body, or when the reader
// closes it before. It changes and delays no byte. readable tells that the body has no content
// coding; else the answer has no numbers.
func NewBody(body io.ReadCloser, e Endpoint, readable bool, done func(Answer)) io.ReadCloser {
	b := &watchedBody{ReadCloser: body, done: done}
	if readable && e.Format != FormatNone {
		b.r = newReader(e.Format)
	}
	return b
}

type watchedBody struct {
	io.ReadCloser
	mu   sync.Mutex
	r    *reader // nil: the body cannot be read
	done func(Answer)
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	ended := false
	if n > 0 && b.r != nil && b.done != nil {
		b.r.write(p[:min(n, len(p))])
		ended = b.r.ended()
	}
	b.mu.Unlock()
	if err != nil || ended {
		// Count before the guest has the last bytes: then its next request
		// sees the budget.
		b.finish(ended || err == io.EOF)
	}
	return n, err
}

func (b *watchedBody) Close() error {
	b.finish(false)
	return b.ReadCloser.Close()
}

// finish gives the numbers to done. end tells that the whole body came.
func (b *watchedBody) finish(end bool) {
	b.mu.Lock()
	done := b.done
	b.done = nil
	var a Answer
	if done != nil && b.r != nil {
		a = b.r.answer(end)
	}
	b.mu.Unlock()
	if done != nil {
		done(a)
	}
}

// NewSocket returns the WebSocket connection to the server of e. It gives
// done the numbers of each answer. An answer that did not end when the
// connection ends is not complete. allow runs before each write of the
// guest; its error ends the connection, so that the guest cannot send one
// more request on it.
func NewSocket(c io.ReadWriteCloser, e Endpoint, done func(Answer), allow func() error) io.ReadWriteCloser {
	return &watchedSocket{ReadWriteCloser: c, f: newFrames(e.Format, done), allow: allow}
}

type watchedSocket struct {
	io.ReadWriteCloser
	mu    sync.Mutex
	f     *frames
	allow func() error
}

func (s *watchedSocket) Read(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Read(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > 0 {
		s.f.write(p[:min(n, len(p))])
	}
	if err != nil {
		s.f.r.stop()
	}
	return n, err
}

func (s *watchedSocket) Write(p []byte) (int, error) {
	if err := s.allow(); err != nil {
		return 0, err
	}
	return s.ReadWriteCloser.Write(p)
}

func (s *watchedSocket) Close() error {
	s.mu.Lock()
	s.f.r.stop()
	s.mu.Unlock()
	return s.ReadWriteCloser.Close()
}
