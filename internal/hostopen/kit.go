package hostopen

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The URLs of the open-url@1 capability of the kits.
//
// A kit with open-url@1 can open web pages in the browser of the host, and
// the user is not asked for each URL. The guest sends each URL to the
// daemon. The daemon checks the URL on the host with ParseKitURL, because
// the checks of the guest are not a security boundary. Then it opens the
// URL with Opener.OpenKit.
//
// ParseKitURL accepts only an absolute http or https URL with a host. It
// refuses:
//
//   - other schemes, file paths and relative URLs;
//   - a user name or a password in the URL;
//   - white space, control characters, backslashes and characters that
//     are not ASCII (a URL must encode them with percent signs);
//   - a host that is not a DNS name, a dotted IPv4 address or an IPv6
//     address in brackets, and a port that is not from 1 to 65535;
//   - a URL that url.Parse refuses, and a URL longer than MaxKitURL,
//     before or after url.URL.String encodes it again.
//
// A fragment is allowed. A localhost URL is allowed: it names the host,
// not the sandbox.
//
// OpenKit runs the same programs as Open, with the URL as the last
// argument and no shell. A URL that ParseKitURL accepts starts with
// "http", so a program cannot read it as an option. OpenKit also takes
// http URLs. Its log lines have the host of the URL only, because the
// path, the query and the fragment can hold a login code.

// MaxKitURL is the longest URL of open-url@1 in bytes.
const MaxKitURL = MaxURL

// maxKitHost is the longest host name of a kit URL in bytes.
const maxKitHost = 253

// ErrKitURL is the error of ParseKitURL. The text of the error names the
// rule that the URL breaks, never a part of the URL.
var ErrKitURL = errors.New("the URL is not a web URL that Sandpit can open")

// kitURLError is an ErrKitURL with its reason.
type kitURLError struct{ reason string }

func (e *kitURLError) Error() string { return ErrKitURL.Error() + ": " + e.reason }

func (e *kitURLError) Is(target error) bool { return target == ErrKitURL }

func badKitURL(reason string) error { return &kitURLError{reason: reason} }

// KitURLReason returns the reason of an ErrKitURL in plain words, for
// example "the URL has a backslash". It returns "" for another error. The
// reason holds no part of the URL, so the daemon can send it to the guest
// and write it to the log.
func KitURLReason(err error) string {
	var e *kitURLError
	if errors.As(err, &e) {
		return e.reason
	}
	return ""
}

// ParseKitURL checks a URL of open-url@1 and returns it parsed, with the
// scheme and the host in lower case. See the comment at the top of the
// file for the rules. An error is an ErrKitURL.
func ParseKitURL(raw string) (*url.URL, error) {
	switch {
	case raw == "":
		return nil, badKitURL("the URL is empty")
	case len(raw) > MaxKitURL:
		return nil, badKitURL("the URL is longer than " + strconv.Itoa(MaxKitURL) + " bytes")
	}
	if reason := kitURLChars(raw); reason != "" {
		return nil, badKitURL(reason)
	}
	lower := strings.ToLower(raw[:min(len(raw), len("https://"))])
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return nil, badKitURL(kitSchemeReason(raw))
	}
	u, err := url.Parse(raw)
	if err != nil {
		// The error of url.Parse quotes the URL.
		return nil, badKitURL("the URL is not valid")
	}
	if u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, badKitURL("the URL is not valid")
	}
	if u.User != nil {
		return nil, badKitURL("the URL has a user name or a password")
	}
	host, err := kitHost(u)
	if err != nil {
		return nil, err
	}
	u.Host = host
	// The canonical form can be longer than raw, because url.URL.String
	// encodes some characters again. OpenKit sends the canonical form, so
	// it must also obey the limit.
	if len(u.String()) > MaxKitURL {
		return nil, badKitURL("the URL is longer than " + strconv.Itoa(MaxKitURL) + " bytes")
	}
	return u, nil
}

// kitURLChars returns the reason when raw has a character that a kit URL
// must not have, else "".
func kitURLChars(raw string) string {
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r':
			return "the URL has a space or another white space character"
		case c < 0x20 || c == 0x7f:
			return "the URL has a control character"
		case c >= 0x80:
			return "the URL has a character that is not ASCII; encode it with percent signs"
		case c == '\\':
			return "the URL has a backslash"
		}
	}
	return ""
}

// kitSchemeReason returns the reason for a URL that does not start with
// "http://" or "https://".
func kitSchemeReason(raw string) string {
	switch {
	case strings.HasPrefix(raw, "/"), strings.HasPrefix(raw, "."), strings.HasPrefix(raw, "~"):
		return "the URL is a file path; give an http or https URL"
	}
	colon := strings.IndexByte(raw, ':')
	slash := strings.IndexByte(raw, '/')
	if colon > 0 && (slash < 0 || colon < slash) {
		scheme := strings.ToLower(raw[:colon])
		if scheme == "http" || scheme == "https" {
			return "the URL is not absolute; it must start with http:// or https://"
		}
		return "the scheme of the URL is not http or https"
	}
	return "the URL is not absolute; it must start with http:// or https://"
}

// kitHost checks the host and the port of u, and returns the host part of
// the URL in lower case.
func kitHost(u *url.URL) (string, error) {
	if u.Host == "" {
		return "", badKitURL("the URL has no host")
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", badKitURL("the port of the URL is not valid")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 || p[0] == '0' {
			return "", badKitURL("the port of the URL is not from 1 to 65535")
		}
	}
	name := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		a, err := netip.ParseAddr(name)
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", badKitURL("the host of the URL is not a valid IPv6 address")
		}
		return strings.ToLower(u.Host), nil
	}
	if !kitHostName(name) {
		return "", badKitURL("the host of the URL is not a valid name or IPv4 address")
	}
	return strings.ToLower(u.Host), nil
}

// kitHostName tells if name is a DNS name or a dotted IPv4 address. A
// name whose last label is a number must be a dotted IPv4 address, so
// that a host such as "2130706433" or "0x7f.1" (other forms of 127.0.0.1)
// cannot pass a deny rule of the network policy for the address.
func kitHostName(name string) bool {
	name = strings.TrimSuffix(name, ".")
	if name == "" || len(name) > maxKitHost {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	last := strings.ToLower(labels[len(labels)-1])
	numeric := strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == ""
	if numeric {
		a, err := netip.ParseAddr(name)
		return err == nil && a.Is4()
	}
	return true
}

// KitAvailable tells if the opener has a program to try for a URL of
// open-url@1. It does not run the program, so the program can still
// fail.
func (o Opener) KitAvailable() bool {
	cands, err := o.candidates()
	return err == nil && len(cands) > 0
}

// OpenKit opens a URL of open-url@1 that ParseKitURL accepted. It checks
// the URL again, then tries the programs in the order of the package
// documentation, as Open does, and returns nil after the first program
// that works. The URL is the last argument, as one item, and no shell
// runs. The log lines and the errors have the host of the URL only.
func (o Opener) OpenKit(ctx context.Context, u *url.URL) error {
	if u == nil {
		return badKitURL("the URL is empty")
	}
	target := u.String()
	v, err := ParseKitURL(target)
	if err != nil {
		return err
	}
	if v.String() != target {
		return badKitURL("the URL is not valid")
	}
	cands, err := o.candidates()
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		return fmt.Errorf("%w: no program to try; set oauth.open_command or BROWSER", ErrNoOpener)
	}
	var reasons []string
	for _, argv := range cands {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := o.runKit(ctx, argv, target, v)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reasons = append(reasons, err.Error())
	}
	return fmt.Errorf("%w: %s", ErrNoOpener, strings.Join(reasons, "; "))
}

// runKit runs one program with the kit URL target as its last argument.
// It is run with the log lines of a kit URL: the host only.
func (o Opener) runKit(ctx context.Context, argv []string, target string, u *url.URL) error {
	name := filepath.Base(argv[0])
	args := append(slices.Clone(argv[1:]), target)
	cmd := exec.Command(argv[0], args...)
	if err := checkProgram(cmd.Path); err != nil {
		o.log().Warn("skipped a URL opener", "program", name, "error", err)
		return fmt.Errorf("%s: %w", name, err)
	}
	cmd.Stdin = nil
	cmd.SysProcAttr = sysProcAttr()
	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		// The error of Start names the program, not the URL.
		return fmt.Errorf("%s: %w", name, err)
	}
	pw.Close()
	out := newCapture(pr)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	later := func() {
		go func() {
			<-exited
			out.wait(outputGrace)
			o.logKitOutput(name, out.bytes(), u)
		}()
	}
	wait := o.Wait
	if wait <= 0 {
		wait = DefaultWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case err := <-exited:
		out.wait(outputGrace)
		o.logKitOutput(name, out.bytes(), u)
		if err != nil {
			// The error of Wait is the exit status, with no URL.
			o.log().Warn("the URL opener failed", "program", name, "host", u.Host, "error", err)
			return fmt.Errorf("%s: %w", name, err)
		}
		o.log().Info("opened a kit URL on the host", "program", name, "host", u.Host)
		return nil
	case <-timer.C:
		o.log().Info("opened a kit URL on the host; the program still runs", "program", name, "host", u.Host)
		later()
		return nil
	case <-ctx.Done():
		later()
		return ctx.Err()
	}
}

// logKitOutput writes the output of a program to the log, with no path,
// query or fragment of the URL.
func (o Opener) logKitOutput(name string, out []byte, u *url.URL) {
	s := strings.TrimSpace(string(out))
	if s == "" {
		return
	}
	o.log().Info("output of the URL opener", "program", name, "host", u.Host, "output", RedactKit(s, u))
}

// RedactKit returns the text s with no path, query or fragment of the kit
// URL u: the URL becomes its scheme and host and "/[...]", and each part
// of the path, the query and the fragment of 4 or more bytes becomes
// "[...]". It also replaces control characters and cuts the text to
// 4 KiB.
func RedactKit(s string, u *url.URL) string {
	if u == nil {
		return cleanText(s, maxOutput)
	}
	s = strings.ReplaceAll(s, u.String(), u.Scheme+"://"+u.Host+"/[...]")
	var olds []string
	add := func(v string) {
		if len(v) >= 4 {
			olds = append(olds, v)
		}
	}
	add(u.EscapedPath())
	add(u.Path)
	add(u.RawQuery)
	add(u.EscapedFragment())
	add(u.Fragment)
	if q, err := url.QueryUnescape(u.RawQuery); err == nil {
		add(q)
	}
	if vals, err := url.ParseQuery(u.RawQuery); err == nil {
		for _, vs := range vals {
			for _, v := range vs {
				add(v)
				add(url.QueryEscape(v))
			}
		}
	}
	// The longest parts first, so that no end of a long part stays.
	slices.SortFunc(olds, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, old := range olds {
		s = strings.ReplaceAll(s, old, "[...]")
	}
	return cleanText(s, maxOutput)
}
