package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// keepOpen sends a ping on ws at each interval (wsKeepAlive), so that a
// tunnel or a proxy in front of the HTTP listener does not close a quiet
// connection. For example, Cloudflare closes a WebSocket that has no data for
// 100 seconds, and a terminal that waits for its user has no data.
//
// The other transports get no ping. They have no such server, and an older
// client on them would answer. The answer of a Go client goes out only when
// no write of the client is blocked. So a ping during a slow upload ends the
// connection of an older client (see dialWebSocket in pkg/client).
//
// The pings only make traffic: the client does not answer them, and a client
// that its user stopped with Ctrl-Z stays connected. A ping can go between two
// messages of the bridge of ws.
//
// Call the function that keepOpen returns after the end of the bridge. It
// stops the pings.
func (s *server) keepOpen(r *http.Request, ws *websocket.Conn) (stop func()) {
	if transportOf(r) != TransportHTTP {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	go func() {
		tick := time.NewTicker(s.pingInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			pctx, pcancel := context.WithTimeout(ctx, s.pingInterval)
			err := ws.Ping(pctx)
			pcancel()
			if errors.Is(err, net.ErrClosed) {
				return
			}
		}
	}()
	return cancel
}
