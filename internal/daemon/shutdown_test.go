package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"testing"
	"time"
)

// apiClient is an HTTP client of the API socket or pipe of the daemon.
func apiClient(sock string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialAPI(ctx, sock)
		},
	}, Timeout: 10 * time.Second}
}

// TestShutdownOverAPI checks that POST /v1/system/shutdown stops the daemon
// as SIGTERM does: Run returns with no error, the socket and the PID file
// go away, and the log names the API as the cause.
func TestShutdownOverAPI(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Options{Paths: p, LogLevel: "debug"}) }()
	deadline := time.Now().Add(30 * time.Second)
	for !healthy(p.Socket()) {
		select {
		case err := <-done:
			t.Fatalf("the daemon stopped at start: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the daemon does not answer")
		}
		time.Sleep(20 * time.Millisecond)
	}

	req, err := http.NewRequest("POST", "http://sandpitd/v1/system/shutdown", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "stop-1")
	resp, err := apiClient(p.Socket()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var res struct{ Status string }
	err = json.NewDecoder(resp.Body).Decode(&res)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusAccepted || res.Status != "stopping" {
		t.Fatalf("shutdown: status %d, %+v, %v", resp.StatusCode, res, err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon does not stop after the shutdown call")
	}
	if healthy(p.Socket()) {
		t.Error("the daemon still answers")
	}
	if _, err := os.Lstat(p.PIDFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("PID file after the stop: %v", err)
	}
	checkLog(t, p.DaemonLog())
	if !logHas(t, p.DaemonLog(), "stop requested over the API (POST /v1/system/shutdown)", "api") {
		t.Error("the log does not name the API as the cause of the stop")
	}
}

// logHas tells if the JSON log has a line with the message msg and the
// cause cause.
func logHas(t *testing.T, path, msg, cause string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var line struct {
			Msg   string `json:"msg"`
			Cause string `json:"cause"`
		}
		if json.Unmarshal(sc.Bytes(), &line) == nil && line.Msg == msg && line.Cause == cause {
			return true
		}
	}
	return false
}

// requestStop does not block, and a second call does nothing.
func TestRequestStopTwice(t *testing.T) {
	d := &daemon{apiStop: make(chan struct{})}
	d.requestStop()
	d.requestStop()
	select {
	case <-d.apiStop:
	default:
		t.Error("requestStop did not close the channel")
	}
}
