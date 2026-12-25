package cli

import (
	"io"
	"sync"
)

// stdinRelay gives stdin to one user after the other. An attach reads stdin
// in its own goroutine, which waits in a Read call when the session ends. So
// it would take the answer to a question that the CLI asks next. Release
// ends the Read calls of the first user, and the next user gets the data.
type stdinRelay struct {
	src io.Reader

	mu sync.Mutex
	// buf is the data that no user has yet, and err the error of src.
	buf []byte
	err error
	// filled is open while a goroutine reads src. It is nil when none
	// reads.
	filled chan struct{}
	// released ends the Read calls of the present user. Release replaces
	// it for the next user.
	released chan struct{}
}

func newStdinRelay(src io.Reader) *stdinRelay {
	return &stdinRelay{src: src, released: make(chan struct{})}
}

// Read reads stdin. It returns io.EOF when release ends the turn of the
// caller.
func (r *stdinRelay) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	released := r.released
	for {
		switch {
		case r.released != released:
			return 0, io.EOF
		case len(r.buf) > 0:
			n := copy(p, r.buf)
			r.buf = r.buf[n:]
			return n, nil
		case r.err != nil:
			return 0, r.err
		}
		if r.filled == nil {
			r.filled = make(chan struct{})
			go r.fill()
		}
		filled := r.filled
		r.mu.Unlock()
		select {
		case <-filled:
		case <-released:
		}
		r.mu.Lock()
	}
}

// fill reads src one time.
func (r *stdinRelay) fill() {
	buf := make([]byte, 4<<10)
	n, err := r.src.Read(buf)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf, r.err = buf[:n], err
	close(r.filled)
	r.filled = nil
}

// release ends the turn of the present user. Its Read calls return io.EOF.
// The user must make no new Read call.
func (r *stdinRelay) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.released)
	r.released = make(chan struct{})
}

// relayStdin makes stdin a stdinRelay for a session. The caller calls
// release when the session ends. Then readLine gets the next data.
func (a *app) relayStdin() (release func()) {
	r := newStdinRelay(a.stdin)
	a.stdin, a.lines = r, nil
	return r.release
}
