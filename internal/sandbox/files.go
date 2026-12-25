package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

const (
	// maxGuestPath limits a guest path of a file copy.
	maxGuestPath = 4096
	// putAnswerTimeout is the time that CopyTo waits for the answer of the
	// guest after the end of the tar stream.
	putAnswerTimeout = 2 * time.Minute
	// copyChunk is the buffer size of CopyTo.
	copyChunk = 64 << 10
)

// checkGuestPath checks an absolute guest path and cleans it.
func checkGuestPath(p string) (string, *Error) {
	if p == "" {
		return "", errInvalid("Give an absolute path in the sandbox.", "no path")
	}
	if strings.IndexByte(p, 0) >= 0 {
		return "", errInvalid("", "the path has a NUL byte")
	}
	if len(p) > maxGuestPath {
		return "", errInvalid("", "the path is too long")
	}
	if !strings.HasPrefix(p, "/") {
		return "", errInvalid("Give an absolute path in the sandbox.", "the path %q is not an absolute path in the sandbox", cleanText(p, 256))
	}
	return path.Clean(p), nil
}

func (m *manager) copyFrom(ctx context.Context, key, p string, followLinks bool) (io.ReadCloser, error) {
	gp, xerr := checkGuestPath(p)
	if xerr != nil {
		return nil, xerr
	}
	if gp == "/" {
		return nil, errInvalid("Copy a folder in the sandbox.", "a copy of the root folder is not supported")
	}
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	rt, xerr := m.readyRuntime(ctx, e)
	if xerr != nil {
		return nil, xerr
	}
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpFilesGet, Path: gp, FollowLinks: followLinks})
	if err != nil {
		return nil, guestCallError(rt.name, resp, err)
	}
	return newCtxStream(ctx, &useConn{Conn: st, done: m.use(e)}), nil
}

// ctxStream is a guest stream that closes when ctx ends.
type ctxStream struct {
	net.Conn
	stop func() bool
	once sync.Once
}

func newCtxStream(ctx context.Context, c net.Conn) *ctxStream {
	return &ctxStream{Conn: c, stop: context.AfterFunc(ctx, func() { c.Close() })}
}

func (s *ctxStream) Close() error {
	var err error
	s.once.Do(func() {
		s.stop()
		err = s.Conn.Close()
	})
	return err
}

func (m *manager) copyTo(ctx context.Context, key, p string, tr io.Reader) error {
	gp, xerr := checkGuestPath(p)
	if xerr != nil {
		return xerr
	}
	if tr == nil {
		return errInvalid("", "no tar stream")
	}
	e, xerr := m.lookup(key)
	if xerr != nil {
		return xerr
	}
	rt, xerr := m.readyRuntime(ctx, e)
	if xerr != nil {
		return xerr
	}
	defer m.use(e)()
	return putTar(ctx, rt, gp, tr)
}

// putTar writes the tar stream tr to the clean guest path gp.
func putTar(ctx context.Context, rt *runtime, gp string, tr io.Reader) error {
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpFilesPut, Path: gp})
	if err != nil {
		return guestCallError(rt.name, resp, err)
	}
	defer st.Close()
	stop := context.AfterFunc(ctx, func() { st.Close() })
	defer stop()

	// The guest writes its answer when it is done, or at once on an error.
	type answer struct {
		resp guestproto.Response
		err  error
	}
	ansCh := make(chan answer, 1)
	go func() {
		var a answer
		a.err = guestproto.ReadJSON(st, &a.resp)
		// After the answer, the guest reads no more: end a write that
		// waits for it, else the write waits until yamux resets the stream.
		_ = st.SetWriteDeadline(time.Now())
		ansCh <- a
	}()

	var early *answer
	buf := make([]byte, copyChunk)
copy:
	for {
		select {
		case a := <-ansCh:
			early = &a
			break copy
		default:
		}
		n, rerr := tr.Read(buf)
		if n > 0 {
			if _, werr := st.Write(buf[:n]); werr != nil {
				break copy // The answer of the guest tells why.
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return errInvalid("", "cannot read the tar stream: %s", cleanText(rerr.Error(), maxErrText))
		}
	}
	// Close the write side, so that the guest sees the end of the stream.
	_ = st.Close()
	var a answer
	if early != nil {
		a = *early
	} else {
		timer := time.NewTimer(putAnswerTimeout)
		defer timer.Stop()
		select {
		case a = <-ansCh:
		case <-timer.C:
			return newError(CodeUnavailable, "", "sandbox %s did not answer after the copy", rt.name)
		case <-ctx.Done():
			return asError(ctx.Err(), CodeUnavailable)
		}
	}
	if a.err != nil {
		if ctx.Err() != nil {
			return asError(ctx.Err(), CodeUnavailable)
		}
		return guestError(rt.name, a.err)
	}
	if !a.resp.OK {
		msg := cleanText(a.resp.Error, maxErrText)
		if msg == "" {
			msg = "the copy failed"
		}
		return &Error{Code: CodeInvalid, Message: "sandbox " + rt.name + ": " + msg}
	}
	return nil
}
