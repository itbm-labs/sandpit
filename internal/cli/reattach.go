package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// A TTY session keeps running in its sandbox when the daemon restarts, but
// its connection closes. The functions of this file connect to the session
// again, so that the user of sandpit run and sandpit attach stays in it. The
// guest agent keeps the last output of a session and sends it to each new
// client. For a TTY session, that draws the screen again. A session with no
// terminal does not connect again: its output would come two times.

const (
	// shortSession is the life of a connection that did not work: a
	// connection that ends earlier counts for maxShortSessions.
	shortSession = 2 * time.Second
	// maxShortSessions is the number of short connections, one after the
	// other, before attachExec gives up.
	maxShortSessions = 5
	// clearScreen moves the cursor to the top and clears the screen, but
	// not the lines above it.
	clearScreen = "\x1b[H\x1b[2J"
)

// reattachWait is the longest wait for a daemon that restarts. A variable,
// so that tests can change it.
var reattachWait = 30 * time.Second

var (
	// errNoDaemonBack: the daemon did not come back within reattachWait.
	errNoDaemonBack = errors.New("the daemon did not come back")
	// errWaitStopped: the user pressed Ctrl-C or the detach keys.
	errWaitStopped = errors.New("the user stopped the wait")
)

// reattach connects to the session x again after its connection closed with
// no exit code. in is the input of the session, or nil. short is the number
// of short connections before this one: reattach waits longer after each of
// them. It returns the new connection, or one of these results:
//
//   - a signal of sigs, which ends the attach
//   - client.ErrNoExitCode: the daemon answers, but the session is gone
//   - errNoDaemonBack or errWaitStopped
//   - the error of ctx
func (a *app) reattach(ctx context.Context, c *client.Client, x *api.Exec, o attachOpts, opts client.AttachOptions, in *sessionInput, sigs <-chan os.Signal, short int) (*client.Session, os.Signal, error) {
	start := time.Now()
	end := time.NewTimer(reattachWait)
	defer end.Stop()
	told := false
	for wait := 50 * time.Millisecond << short; ; wait = min(2*wait, time.Second) {
		var stop <-chan struct{}
		if in != nil {
			stop = in.suspend()
		}
		select {
		case <-time.After(wait):
		case <-end.C:
			return nil, nil, errNoDaemonBack
		case <-stop:
			return nil, nil, errWaitStopped
		case sig := <-sigs:
			return nil, sig, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
		s, err := a.tryReattach(ctx, c, x, opts, in)
		switch {
		case err == nil:
			return s, nil, nil
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case errors.Is(err, client.ErrNoExitCode):
			return nil, nil, err
		}
		// When a daemon answers, the sandbox can also stop at this moment.
		// Then the next try tells it.
		var ae *client.Error
		if !told && (!errors.As(err, &ae) || time.Since(start) > time.Second) {
			told = true
			notes := o.notes
			if notes == nil {
				notes = a.errOut
			}
			fmt.Fprintf(notes, "\r\nLost the connection to the session. Sandpit tries to connect again for up to %s. To stop, press Ctrl-C.\r\n", reattachWait)
		}
	}
}

// tryReattach tries one time to connect to the session. It returns
// client.ErrNoExitCode when the session is gone, and another error when a
// later try can work.
func (a *app) tryReattach(ctx context.Context, c *client.Client, x *api.Exec, opts client.AttachOptions, in *sessionInput) (*client.Session, error) {
	qctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	if _, err := c.GetExec(qctx, x.Id); err != nil {
		var ae *client.Error
		if !errors.As(err, &ae) {
			return nil, err // no answer of a daemon
		}
		if client.IsNotFound(err) {
			return nil, client.ErrNoExitCode
		}
		// A daemon that starts connects to the guest agent first.
		sb, serr := c.GetSandbox(qctx, x.SandboxId)
		switch {
		case serr != nil && !errors.As(serr, &ae):
			return nil, serr
		case serr != nil, sb.State != api.SandboxStateRunning && sb.State != api.SandboxStateStarting:
			return nil, client.ErrNoExitCode
		}
		return nil, err
	}
	opts.Cols, opts.Rows = 0, 0
	if cols, rows, err := a.term.Size(); err == nil {
		opts.Cols, opts.Rows = cols, rows
	}
	if in != nil {
		opts.Stdin = in.next()
	}
	// A *modeWriter, or the *agentNotes that writes to it.
	if out, ok := opts.Stdout.(interface{ restart() }); ok {
		out.restart()
	}
	// The context of Attach is also the context of the session, so it has
	// no time limit.
	actx, acancel := context.WithCancel(ctx)
	late := time.AfterFunc(answerWait, acancel)
	s, err := c.Attach(actx, x.Id, opts)
	if err != nil {
		late.Stop()
		acancel()
		return nil, err
	}
	if !late.Stop() {
		_ = s.Close()
		return nil, context.DeadlineExceeded
	}
	go func() {
		<-s.Done()
		acancel()
	}()
	return s, nil
}

// maxTypeAhead is the most input that a sessionInput keeps for the next
// connection.
const maxTypeAhead = 64 << 10

// stopKeys end the wait of reattach: Ctrl-C as a byte, as the kitty
// keyboard protocol sends it, and as xterm sends it with modifyOtherKeys.
// The agent can have turned on these modes.
var stopKeys = [][]byte{{0x03}, []byte("\x1b[99;5u"), []byte("\x1b[27;5;99~")}

// sessionInput gives the input of the user to the connections of one
// session, one after the other. client.Attach reads its Stdin until the
// next input after its end, so two connections cannot use the same reader.
// Input that comes between two connections goes to the next one.
type sessionInput struct {
	r    io.Reader
	keys [][]byte // stopKeys and the detach keys

	mu   sync.Mutex
	cond sync.Cond // uses mu
	buf  []byte
	err  error // the error of r, after buf
	// eof tells that a connection got io.EOF. The next one gets no second
	// end of the input.
	eof    bool
	cur    int // the number of the connection that reads
	closed bool
	stop   chan struct{} // not nil between two connections
	hit    bool          // stop is closed
}

// newSessionInput starts to read r. detachKeys can be nil.
func newSessionInput(r io.Reader, detachKeys []byte) *sessionInput {
	in := &sessionInput{r: r, keys: stopKeys}
	if len(detachKeys) > 0 {
		in.keys = append([][]byte{detachKeys}, stopKeys...)
	}
	in.cond.L = &in.mu
	go in.pump()
	return in
}

// pump reads r until its end or until close. A Read has no way to stop, so
// after close, one Read can still wait for the next input.
func (in *sessionInput) pump() {
	b := make([]byte, 32<<10)
	for {
		n, err := in.r.Read(b)
		in.mu.Lock()
		for in.stop == nil && !in.closed && len(in.buf) > 0 && len(in.buf)+n > maxTypeAhead {
			in.cond.Wait()
		}
		if in.closed {
			in.mu.Unlock()
			return
		}
		if len(in.buf) == 0 || len(in.buf)+n <= maxTypeAhead {
			in.buf = append(in.buf, b[:n]...)
		}
		in.findStop(b[:n])
		in.err = err
		in.cond.Broadcast()
		in.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// findStop closes stop when the input between two connections has one of
// the stop keys. p is the new input. The caller holds in.mu.
func (in *sessionInput) findStop(p []byte) {
	if in.stop == nil || in.hit {
		return
	}
	for _, k := range in.keys {
		if bytes.Contains(in.buf, k) || bytes.Contains(p, k) {
			in.hit = true
			close(in.stop)
			return
		}
	}
}

// suspend ends the reader of the last connection. It returns a channel
// that closes when the user presses one of the stop keys before next.
func (in *sessionInput) suspend() <-chan struct{} {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.cur++
	if in.stop == nil {
		in.stop, in.hit = make(chan struct{}), false
		in.findStop(nil)
	}
	in.cond.Broadcast()
	return in.stop
}

// next returns the reader for the next connection. It ends the last one.
func (in *sessionInput) next() io.Reader {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.cur++
	in.stop = nil
	in.cond.Broadcast()
	return &sessionReader{in: in, n: in.cur}
}

// close ends the readers and drops the input.
func (in *sessionInput) close() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.closed = true
	in.cond.Broadcast()
}

// sessionReader is the input for one connection.
type sessionReader struct {
	in *sessionInput
	n  int
}

func (r *sessionReader) Read(p []byte) (int, error) {
	in := r.in
	in.mu.Lock()
	defer in.mu.Unlock()
	for {
		switch {
		case in.closed || in.cur != r.n:
			return 0, io.ErrClosedPipe
		case len(in.buf) > 0:
			n := copy(p, in.buf)
			in.buf = in.buf[n:]
			if len(in.buf) == 0 {
				in.buf = nil
			}
			in.cond.Broadcast()
			return n, nil
		case in.err != nil && !in.eof:
			in.eof = true
			return 0, in.err
		}
		in.cond.Wait()
	}
}
