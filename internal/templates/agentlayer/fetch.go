package agentlayer

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const (
	// idleTimeout is the time that a server can send nothing.
	idleTimeout = time.Minute
	// maxAttempts is the number of requests that can fail one after the
	// other with no new data.
	maxAttempts = 5
	// documentAttempts is maxAttempts for a Document.
	documentAttempts = 3
	// progressEvery is the time between two progress lines of a download.
	progressEvery = 2 * time.Second

	userAgent = "sandpit"
)

// Reason tells why a download failed.
type Reason int

const (
	// ReasonNetwork is a failed connection, or a server that does not send
	// the file.
	ReasonNetwork Reason = iota + 1
	// ReasonStatus is an HTTP status that is not a success.
	ReasonStatus
	// ReasonRedirect is a redirect to a host that the template does not
	// list.
	ReasonRedirect
	// ReasonChecksum is a file with another checksum than the pinned one.
	ReasonChecksum
	// ReasonContent is a file with the pinned checksum that is not a valid
	// archive of the agent.
	ReasonContent
)

// Error is the error of a download.
type Error struct {
	Reason Reason
	// Name is the name of the download, and Host its host.
	Name string
	Host string
	// Status is the HTTP status of ReasonStatus.
	Status int
	Err    error
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Error() string {
	switch e.Reason {
	case ReasonStatus:
		return fmt.Sprintf("cannot download %s: %s sent the HTTP status %d", e.Name, e.Host, e.Status)
	case ReasonChecksum:
		return fmt.Sprintf("the download of %s from %s does not have the pinned checksum: %v", e.Name, e.Host, e.Err)
	case ReasonContent:
		return fmt.Sprintf("the download of %s from %s is not valid: %v", e.Name, e.Host, e.Err)
	}
	return fmt.Sprintf("cannot download %s from %s: %v", e.Name, e.Host, e.Err)
}

// errIdle is the cause of a request that got no data.
var errIdle = errors.New("the server sent no data")

// file reads one download, and hashes it. When the connection breaks, it
// continues with a new request from the same offset.
type file struct {
	m    *Maker
	ctx  context.Context
	d    *officialtemplates.Download
	host string
	h    hash.Hash

	// size is the size of the file, or -1.
	size int64
	// off is the number of bytes that Read gave.
	off  int64
	body io.ReadCloser
	stop context.CancelCauseFunc
	rctx context.Context
	// failed counts the attempts with no new data. The file ends with an
	// error after attempts of them.
	failed   int
	attempts int
	err      error

	progress func(string)
	last     time.Time
}

// open sends the first request for d.
func (m *Maker) open(ctx context.Context, d *officialtemplates.Download, progress func(string)) (*file, error) {
	u, err := url.Parse(d.URL)
	if err != nil {
		return nil, fmt.Errorf("agentlayer: %s: %w", d.Name, err)
	}
	f := &file{m: m, ctx: ctx, d: d, host: u.Hostname(), size: -1, attempts: maxAttempts, progress: progress, last: time.Now()}
	switch d.Algorithm {
	case "sha256":
		f.h = sha256.New()
	case "sha512":
		f.h = sha512.New()
	default:
		return nil, fmt.Errorf("agentlayer: %s: unknown checksum algorithm %q", d.Name, d.Algorithm)
	}
	if err := f.connect(); err != nil {
		return nil, err
	}
	if f.size >= 0 {
		progress(fmt.Sprintf("downloading %s (%s)", d.Name, formatBytes(f.size)))
	} else {
		progress("downloading " + d.Name)
	}
	return f, nil
}

// Document downloads a small text of a vendor, for example the metadata of
// an npm package. name names the text in errors. It has the rules of a
// download: https, only the hosts ("host:port") of the list, also after a
// redirect, and new attempts when the connection breaks. A text with more
// than limit bytes is an error. An error of the download is an *Error.
//
// No checksum protects a Document, so the caller must check its content.
func (m *Maker) Document(ctx context.Context, name, rawURL string, hosts []string, limit int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("agentlayer: %s: %w", name, err)
	}
	d := &officialtemplates.Download{Name: name, URL: rawURL, Hosts: hosts}
	f := &file{
		m: m, ctx: ctx, d: d, host: u.Hostname(), h: sha256.New(), size: -1, attempts: documentAttempts,
		progress: func(string) {}, last: time.Now(),
	}
	if err := f.connect(); err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, f.fail(ReasonContent, fmt.Errorf("it has more than the limit of %s", formatBytes(limit)))
	}
	return b, nil
}

func (f *file) fail(r Reason, err error) *Error {
	return &Error{Reason: r, Name: f.d.Name, Host: f.host, Err: err}
}

// connect sends requests until one gives the data from f.off.
func (f *file) connect() error {
	for {
		again, err := f.request()
		if err == nil {
			return nil
		}
		if f.ctx.Err() != nil {
			return f.ctx.Err()
		}
		if f.failed++; !again || f.failed >= f.attempts {
			return err
		}
		if err := f.m.sleep(f.ctx, time.Second<<(f.failed-1)); err != nil {
			return err
		}
	}
}

// request sends one request. again tells that a new attempt can help.
func (f *file) request() (again bool, err error) {
	rctx, stop := context.WithCancelCause(f.ctx)
	ok := false
	defer func() {
		if !ok {
			stop(nil)
		}
	}()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, f.d.URL, nil)
	if err != nil {
		return false, fmt.Errorf("agentlayer: %s: %w", f.d.Name, err)
	}
	if !allowedURL(req.URL, f.d.Hosts) {
		return false, f.fail(ReasonRedirect, fmt.Errorf("the host is not in the list of the template"))
	}
	req.Header.Set("User-Agent", userAgent)
	// The checksum is the one of the file, so the server must not compress
	// it again.
	req.Header.Set("Accept-Encoding", "identity")
	if f.off > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(f.off, 10)+"-")
	}
	client := &http.Client{
		Transport: f.m.transport,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return &redirectError{"too many redirects"}
			}
			if !allowedURL(r.URL, f.d.Hosts) {
				return &redirectError{fmt.Sprintf("the redirect to %s is not in the list of the template", cleanHost(r.URL))}
			}
			return nil
		},
	}
	timer := time.AfterFunc(f.m.idle, func() { stop(errIdle) })
	resp, err := client.Do(req)
	if !timer.Stop() && err == nil {
		// The answer came when the time ended. The request is cancelled, so
		// the server can stop with an answer that has no data.
		resp.Body.Close()
		err = errIdle
	}
	if err != nil {
		var re *redirectError
		if errors.As(err, &re) {
			return false, f.fail(ReasonRedirect, re)
		}
		return true, f.fail(ReasonNetwork, f.cause(rctx, err))
	}
	defer func() {
		if !ok {
			resp.Body.Close()
		}
	}()
	switch {
	case resp.StatusCode == http.StatusOK:
		if resp.ContentLength >= 0 {
			f.size = resp.ContentLength
		}
		// The server can ignore the Range header: read again what Read gave
		// already.
		if f.off > 0 {
			skip := &idleBody{rc: resp.Body, idle: f.m.idle, stop: stop}
			if n, err := io.CopyN(io.Discard, skip, f.off); err != nil {
				return true, f.fail(ReasonNetwork, fmt.Errorf("the connection stopped after %s: %w", formatBytes(n), f.cause(rctx, err)))
			}
		}
	case resp.StatusCode == http.StatusPartialContent && f.off > 0:
		if want := "bytes " + strconv.FormatInt(f.off, 10) + "-"; !strings.HasPrefix(resp.Header.Get("Content-Range"), want) {
			return true, f.fail(ReasonNetwork, errors.New("the server sent another part of the file"))
		}
	default:
		e := f.fail(ReasonStatus, nil)
		e.Status = resp.StatusCode
		return resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout, e
	}
	if f.size > f.m.maxDownload {
		return false, f.fail(ReasonNetwork, fmt.Errorf("the file has %s, more than the limit of %s", formatBytes(f.size), formatBytes(f.m.maxDownload)))
	}
	ok = true
	f.rctx, f.stop = rctx, stop
	f.body = &idleBody{rc: resp.Body, idle: f.m.idle, stop: stop}
	return false, nil
}

// cause returns the reason of a failed request. It removes the URL from the
// error, because the URL of a redirect can have a short-lived token.
func (f *file) cause(rctx context.Context, err error) error {
	if errors.Is(err, errIdle) || errors.Is(context.Cause(rctx), errIdle) {
		return fmt.Errorf("%w for %s", errIdle, f.m.idle)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (f *file) Read(p []byte) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	n, err := f.read(p)
	f.err = err
	return n, err
}

func (f *file) read(p []byte) (int, error) {
	for {
		n, err := f.body.Read(p)
		if n > 0 {
			f.failed = 0
			f.off += int64(n)
			f.h.Write(p[:n])
			if f.off > f.m.maxDownload {
				return 0, f.fail(ReasonNetwork, fmt.Errorf("the file is larger than the limit of %s", formatBytes(f.m.maxDownload)))
			}
			if now := time.Now(); now.Sub(f.last) >= progressEvery {
				f.last = now
				f.report()
			}
			if err != nil && !errors.Is(err, io.EOF) {
				// Give the data now. The next call finds the error again.
				err = nil
			}
			return n, err
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			return 0, io.EOF
		}
		if f.ctx.Err() != nil {
			return 0, f.ctx.Err()
		}
		cause := f.cause(f.rctx, err)
		f.closeBody()
		if f.failed++; f.failed >= f.attempts {
			return 0, f.fail(ReasonNetwork, fmt.Errorf("the connection stopped after %s: %w", formatBytes(f.off), cause))
		}
		f.progress(fmt.Sprintf("downloading %s: the connection stopped after %s; trying again", f.d.Name, formatBytes(f.off)))
		if err := f.m.sleep(f.ctx, time.Second<<(f.failed-1)); err != nil {
			return 0, err
		}
		if err := f.connect(); err != nil {
			return 0, err
		}
	}
}

func (f *file) report() {
	if f.size > 0 && f.off <= f.size {
		f.progress(fmt.Sprintf("downloading %s: %s of %s (%d%%)", f.d.Name, formatBytes(f.off), formatBytes(f.size), f.off*100/f.size))
		return
	}
	f.progress(fmt.Sprintf("downloading %s: %s", f.d.Name, formatBytes(f.off)))
}

// finish reads the rest of the file and checks its checksum. An error of
// the download that Read gave comes first.
func (f *file) finish(ctx context.Context) error {
	if _, err := io.Copy(io.Discard, f); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if got := hex.EncodeToString(f.h.Sum(nil)); got != f.d.Digest {
		return f.fail(ReasonChecksum, fmt.Errorf("it has %s:%s, but the template needs %s:%s",
			f.d.Algorithm, short(got), f.d.Algorithm, short(f.d.Digest)))
	}
	return nil
}

func (f *file) closeBody() {
	if f.body != nil {
		f.stop(nil)
		f.body.Close()
		f.body = nil
	}
}

// Close ends the request.
func (f *file) Close() error {
	f.closeBody()
	return nil
}

// idleBody ends a request that gives no data for the time idle. The time
// runs only during Read, so a slow reader does not end the request.
type idleBody struct {
	rc   io.ReadCloser
	idle time.Duration
	stop context.CancelCauseFunc
}

func (b *idleBody) Read(p []byte) (int, error) {
	t := time.AfterFunc(b.idle, func() { b.stop(errIdle) })
	defer t.Stop()
	return b.rc.Read(p)
}

func (b *idleBody) Close() error { return b.rc.Close() }

// redirectError stops a redirect.
type redirectError struct{ msg string }

func (e *redirectError) Error() string { return e.msg }

// allowedURL tells if u is an https URL of one of the hosts, "host:port".
func allowedURL(u *url.URL, hosts []string) bool {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return u.Scheme == "https" && u.User == nil && slices.Contains(hosts, strings.ToLower(u.Hostname())+":"+port)
}

// cleanHost returns the scheme and the host of u for a message.
func cleanHost(u *url.URL) string {
	h := u.Host
	if len(h) > 128 {
		h = h[:128]
	}
	return strconv.Quote(u.Scheme + "://" + h)
}

func short(digest string) string { return digest[:min(len(digest), 16)] + "..." }

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func formatBytes(n int64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}
