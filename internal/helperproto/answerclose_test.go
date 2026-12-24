package helperproto

import (
	"bytes"
	"net"
	"sync"
	"testing"
)

// slowWriter is a connection on which the write of a shutdown request
// reaches the other side, but returns only after the other side closed the
// connection.
type slowWriter struct {
	net.Conn
	once  sync.Once
	ended chan struct{}
}

func (c *slowWriter) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		c.once.Do(func() { close(c.ended) })
	}
	return n, err
}

func (c *slowWriter) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if bytes.Contains(b, []byte(OpShutdown)) {
		<-c.ended
	}
	return n, err
}

// shutdownWith sends a shutdown request on a slowWriter to a helper that
// reads the request, calls answer, and ends the session.
func shutdownWith(t *testing.T, answer func(net.Conn)) (ControlResponse, error) {
	t.Helper()
	a, b := net.Pipe()
	helperDone := make(chan struct{})
	go func() {
		defer close(helperDone)
		helper, err := Server(b, Hello{SandboxID: "abc"})
		if err != nil {
			t.Error(err)
			return
		}
		defer helper.Close()
		_, st, err := helper.Accept()
		if err != nil {
			t.Error(err)
			return
		}
		var req ControlRequest
		if err := ReadJSON(st, &req); err != nil {
			t.Error(err)
		}
		answer(st)
		st.Close()
	}()
	daemon, _, err := Client(&slowWriter{Conn: a, ended: make(chan struct{})})
	if err != nil {
		t.Fatal(err)
	}
	defer daemon.Close()
	resp, err := daemon.Control(ControlRequest{Op: OpShutdown, TimeoutMS: 2000})
	<-helperDone
	return resp, err
}

// A helper ends the session directly after its answer to a shutdown
// request. The daemon gets the answer, also when the session ends before
// the write of the request returns.
func TestControlAnswerBeforeClose(t *testing.T) {
	resp, err := shutdownWith(t, func(st net.Conn) {
		if err := WriteJSON(st, ControlResponse{OK: true, State: "stopped"}); err != nil {
			t.Error(err)
		}
	})
	if err != nil || !resp.OK || resp.State != "stopped" {
		t.Errorf("answer %+v, error %v", resp, err)
	}
}

// A session that ends with no answer gives an error.
func TestControlNoAnswerBeforeClose(t *testing.T) {
	resp, err := shutdownWith(t, func(net.Conn) {})
	if err == nil || resp.OK {
		t.Errorf("answer %+v, error %v; want an error", resp, err)
	}
}
