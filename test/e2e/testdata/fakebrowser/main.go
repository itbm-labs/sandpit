// Command fakebrowser is a fake host browser for the OAuth tests of the e2e
// suite. The tests set it as the oauth.open_command setting of the daemon,
// so that the daemon (for the BROWSER shim of a sandbox) and the CLI (for
// "sandpit secret login") run it with the URL as the last argument.
//
// Usage:
//
//	fakebrowser -proxy URL -ca FILE -log FILE [-fail FILE] URL
//
// Fakebrowser loads the URL as a browser does after a sign-in: it sends a
// GET request through the proxy (the FakeNet of the test), and follows
// each redirect, also to a loopback address. It sends a loopback request
// directly, not through the proxy. It follows at most 5 redirects.
//
// It writes one JSON line for each URL to the log file: the host, the
// path, the sorted names of the query parameters, and the status of each
// request. The log has no query value, so it has no code and no state
// value. When the fail file exists, fakebrowser opens nothing, writes
// "no-browser" to the log and ends with the exit code 1.
//
// The exit code is 0 when the first request got an answer, 1 when it did
// not, and 2 for a usage error. The output has no URL.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"time"
)

// maxHops is the largest number of requests for one URL.
const maxHops = 6

// visit is one line of the log.
type visit struct {
	Time   time.Time `json:"time"`
	Host   string    `json:"host"`
	Path   string    `json:"path"`
	Params []string  `json:"params"`
	// Result is "ok", "no-browser" or "error".
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	Steps  []step `json:"steps,omitempty"`
}

// step is one request of a visit.
type step struct {
	Host   string `json:"host"`
	Path   string `json:"path"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

func main() {
	proxy := flag.String("proxy", "", "the URL of the HTTP proxy for https requests")
	caFile := flag.String("ca", "", "a PEM file with the CA certificates to trust")
	logFile := flag.String("log", "", "the log file")
	failFile := flag.String("fail", "", "when this file exists, open nothing and fail")
	flag.Parse()
	if *proxy == "" || *caFile == "" || *logFile == "" || flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: fakebrowser -proxy URL -ca FILE -log FILE [-fail FILE] URL")
		os.Exit(2)
	}
	u, err := url.Parse(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakebrowser: the URL is not valid")
		os.Exit(2)
	}
	v := visit{Time: time.Now().UTC(), Host: u.Host, Path: u.EscapedPath(), Params: paramNames(u)}
	code := 0
	if _, err := os.Stat(*failFile); *failFile != "" && err == nil {
		v.Result = "no-browser"
		code = 1
	} else {
		client, err := newClient(*proxy, *caFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakebrowser:", err)
			os.Exit(2)
		}
		v.Steps = load(client, u)
		v.Result = "ok"
		if len(v.Steps) == 0 || v.Steps[0].Status == 0 {
			v.Result, code = "error", 1
			if len(v.Steps) > 0 {
				v.Error = v.Steps[0].Error
			}
		}
	}
	if err := writeLog(*logFile, v); err != nil {
		fmt.Fprintln(os.Stderr, "fakebrowser: write the log:", err)
		os.Exit(1)
	}
	if code != 0 {
		fmt.Fprintln(os.Stderr, "fakebrowser: the URL did not open:", v.Result)
	}
	os.Exit(code)
}

// paramNames returns the sorted names of the query parameters of u.
func paramNames(u *url.URL) []string {
	names := []string{}
	for k := range u.Query() {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// newClient returns a client that sends https requests through the proxy,
// sends other requests directly, trusts the CA file and does not follow
// redirects itself.
func newClient(proxy, caFile string) (*http.Client, error) {
	pu, err := url.Parse(proxy)
	if err != nil {
		return nil, errors.New("the proxy URL is not valid")
	}
	pemData, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, errors.New("the CA file has no certificate")
	}
	tr := &http.Transport{
		Proxy: func(r *http.Request) (*url.URL, error) {
			if r.URL.Scheme == "https" {
				return pu, nil
			}
			return nil, nil
		},
		DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSClientConfig:     &tls.Config{RootCAs: pool},
		TLSHandshakeTimeout: 15 * time.Second,
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// load sends a GET request for u and follows the redirects. It returns
// the steps.
func load(c *http.Client, u *url.URL) []step {
	var steps []step
	for range maxHops {
		s := step{Host: u.Host, Path: u.EscapedPath()}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			cancel()
			s.Error = "the URL is not valid"
			return append(steps, s)
		}
		req.Header.Set("User-Agent", "sandpit-e2e-fakebrowser")
		res, err := c.Do(req)
		if err != nil {
			cancel()
			s.Error = errorText(err)
			return append(steps, s)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		res.Body.Close()
		cancel()
		s.Status = res.StatusCode
		steps = append(steps, s)
		if res.StatusCode < 300 || res.StatusCode > 399 {
			return steps
		}
		next, err := u.Parse(res.Header.Get("Location"))
		if err != nil || (next.Scheme != "https" && next.Scheme != "http") {
			return append(steps, step{Error: "the redirect has no valid Location"})
		}
		u = next
	}
	return append(steps, step{Error: "too many redirects"})
}

// errorText returns the text of a request error with no URL: the error of
// net/http has the URL with its query.
func errorText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return err.Error()
}

// writeLog adds the line of v to the log file.
func writeLog(path string, v visit) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
