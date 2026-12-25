// Command netbench is the network client of the benchmarks of the e2e suite
// (test/e2e/bench_test.go). The benchmarks copy it into a sandbox with
// sandpit cp and run it there with sandpit exec. netbench measures the time
// of each operation itself, so the time of sandpit exec is not in the
// result.
//
// Usage:
//
//	netbench conns -addr HOST:PORT [-n N] [-c N]
//	netbench get -url URL
//	netbench put -url URL [-size BYTES]
//
// Each command writes one JSON line. ns is the time of the operation in
// nanoseconds.
//
//   - conns makes -n new TCP connections, at most -c at the same time. It
//     sends one line on each connection and reads the answer. The server
//     closes each connection first, as an HTTP server without keep-alive.
//     The line also has the median, the 99th percentile and the largest
//     time of one connection, from the connect call to the end of the
//     answer.
//   - get reads one HTTP/1.1 response. The line also has the bytes of the
//     body.
//   - put sends -size bytes of zeros in one HTTP/1.1 POST.
//
// get and put do not use HTTP_PROXY, so they take the transparent path of
// the gateway.
package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"
)

// connTimeout limits one connection of conns. It is longer than the 63 s
// that a connection waited before the fix of the TIME_WAIT time, so that a
// result shows such a wait.
const connTimeout = 2 * time.Minute

// result is the output line. The fields that a command does not use are 0.
type result struct {
	Op    string `json:"op"`
	NS    int64  `json:"ns"`
	Bytes int64  `json:"bytes,omitempty"`
	Conns int    `json:"conns,omitempty"`
	P50   int64  `json:"p50_ns,omitempty"`
	P99   int64  `json:"p99_ns,omitempty"`
	Max   int64  `json:"max_ns,omitempty"`
}

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: netbench conns|get|put [flags]"))
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	addr := fs.String("addr", "", "the server of conns")
	n := fs.Int("n", 500, "the number of connections")
	c := fs.Int("c", 20, "the number of connections at the same time")
	url := fs.String("url", "", "the URL of get and put")
	size := fs.Int64("size", 64<<20, "the number of bytes that put sends")
	_ = fs.Parse(os.Args[2:])
	var r result
	var err error
	switch os.Args[1] {
	case "conns":
		r, err = conns(*addr, *n, *c)
	case "get":
		r, err = request(http.MethodGet, *url, nil, 0)
	case "put":
		r, err = request(http.MethodPost, *url, io.LimitReader(zeros{}, *size), *size)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fail(err)
	}
	r.Op = os.Args[1]
	_ = json.NewEncoder(os.Stdout).Encode(r)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "netbench:", err)
	os.Exit(1)
}

// zeros is an endless reader of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// conns makes n connections to addr, c at a time.
func conns(addr string, n, c int) (result, error) {
	if n <= 0 || c <= 0 {
		return result{}, errors.New("-n and -c must be larger than 0")
	}
	took := make([]time.Duration, n)
	errs := make([]error, n)
	next := make(chan int)
	var wg sync.WaitGroup
	start := time.Now()
	for range c {
		wg.Go(func() {
			for i := range next {
				took[i], errs[i] = conn(addr)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	total := time.Since(start)
	if err := errors.Join(errs...); err != nil {
		return result{}, err
	}
	slices.Sort(took)
	return result{
		NS: total.Nanoseconds(), Conns: n,
		P50: took[n/2].Nanoseconds(), P99: took[min(n-1, n*99/100)].Nanoseconds(), Max: took[n-1].Nanoseconds(),
	}, nil
}

// conn makes one connection, sends one line and reads to the end.
func conn(addr string) (time.Duration, error) {
	start := time.Now()
	c, err := net.DialTimeout("tcp", addr, connTimeout)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(connTimeout))
	if _, err := io.WriteString(c, "hello\n"); err != nil {
		return 0, err
	}
	b, err := io.ReadAll(c)
	if err != nil {
		return 0, err
	}
	if len(b) == 0 {
		return 0, errors.New("the server closed the connection with no data")
	}
	return time.Since(start), nil
}

// request makes one HTTP/1.1 request with no proxy, and reads the answer to
// its end. The time has the connection and the TLS handshake.
func request(method, url string, body io.Reader, size int64) (result, error) {
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return result{}, err
	}
	req.ContentLength = size
	client := &http.Client{Transport: &http.Transport{
		// An empty map turns HTTP/2 off.
		TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
	}}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return result{}, err
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	took := time.Since(start)
	if err != nil {
		return result{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return result{}, fmt.Errorf("the server answered %s", resp.Status)
	}
	if size > 0 {
		n = size
	}
	return result{NS: took.Nanoseconds(), Bytes: n}, nil
}
