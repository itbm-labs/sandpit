package wsstream

import (
	"context"
	"io"

	"github.com/coder/websocket"
)

// Stream is a connection with a half close. *Conn, *net.TCPConn and the
// guest streams of the daemon implement it.
type Stream interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// Bridge copies the bytes between the WebSocket ws of a client and the
// connection guest to a server in a sandbox, until both sides sent the end of
// their data, or until one side aborts. It closes both.
// A side that reads slowly slows the other one down: each copy waits for its
// write. The result is for the debug log and has no data.
func Bridge(ctx context.Context, ws *websocket.Conn, guest Stream) string {
	client := New(context.WithoutCancel(ctx), ws)
	type result struct {
		from string
		err  error
	}
	ch := make(chan result, 2)
	cp := func(from string, dst, src Stream) {
		_, err := io.Copy(dst, src)
		if err == nil {
			err = dst.CloseWrite()
		}
		ch <- result{from, err}
	}
	go cp("client", guest, client)
	go cp("sandbox", client, guest)

	res, code, reason := "closed", websocket.StatusNormalClosure, ""
	gone := client.Gone()
	left := 2
loop:
	for left > 0 {
		select {
		case r := <-ch:
			left--
			if r.err != nil {
				res = "aborted, copy from the " + r.from + ": " + r.err.Error()
				code, reason = websocket.StatusInternalError, "the connection in the sandbox was reset"
				break loop
			}
		case <-gone:
			if client.Ended() {
				gone = nil // The usual end: the client closes after the last bytes.
				continue
			}
			res, code, reason = "aborted by the client", websocket.StatusNormalClosure, ""
			break loop
		case <-ctx.Done():
			res, code, reason = "stopped", websocket.StatusGoingAway, "the daemon stops"
			break loop
		}
	}
	_ = guest.Close()
	if left == 0 {
		_ = client.Close()
		return res
	}
	client.Abort(code, reason)
	for ; left > 0; left-- {
		<-ch
	}
	return res
}
