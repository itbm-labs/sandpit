package credentials

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Example keys of the AWS documentation. They are not real keys. The SigV4
// example uses the first one. Its key ID is shorter than a real one, so
// the other tests use the second one.
const (
	sigV4DocKeyID  = "AKIDEXAMPLE"
	sigV4DocSecret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	docKeyID       = "AKIAIOSFODNN7EXAMPLE"
	docSecret      = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
)

var docCred = AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret}

// sigV4Errors are the fixed errors of signSigV4.
var sigV4Errors = []error{
	errSigV4Host, errSigV4HostHeader, errSigV4URL, errSigV4Path, errSigV4Query,
	errSigV4ContentType, errSigV4Credentials, errSigV4PayloadHash,
}

// TestSigV4DocumentationVector is the example of the AWS documentation
// for SigV4 ("Create a signed AWS API request"): GET of IAM ListUsers on
// 2015-08-30 at 12:36:00 UTC.
func TestSigV4DocumentationVector(t *testing.T) {
	req, err := http.NewRequest("GET", "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	s := sigV4{
		region:  "us-east-1",
		service: "iam",
		cred:    AWSSecret{AccessKeyID: sigV4DocKeyID, SecretAccessKey: sigV4DocSecret},
		now:     time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC),
	}
	p, err := s.sign(req, sigV4EmptyHash)
	if err != nil {
		t.Fatal(err)
	}

	const wantCanonical = "GET\n" +
		"/\n" +
		"Action=ListUsers&Version=2010-05-08\n" +
		"content-type:application/x-www-form-urlencoded; charset=utf-8\n" +
		"host:iam.amazonaws.com\n" +
		"x-amz-date:20150830T123600Z\n" +
		"\n" +
		"content-type;host;x-amz-date\n" +
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if p.canonicalRequest != wantCanonical {
		t.Errorf("canonical request:\n%s\nwant:\n%s", p.canonicalRequest, wantCanonical)
	}
	const wantHash = "f536975d06c0309214f805bb90ccff089219ecd68b2577efef23edd43b7e1a59"
	if h := sha256.Sum256([]byte(p.canonicalRequest)); hex.EncodeToString(h[:]) != wantHash {
		t.Errorf("hash of the canonical request = %x, want %s", h, wantHash)
	}
	const wantToSign = "AWS4-HMAC-SHA256\n" +
		"20150830T123600Z\n" +
		"20150830/us-east-1/iam/aws4_request\n" +
		wantHash
	if p.stringToSign != wantToSign {
		t.Errorf("string to sign:\n%s\nwant:\n%s", p.stringToSign, wantToSign)
	}
	const wantSig = "5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"
	if p.signature != wantSig {
		t.Errorf("signature = %s, want %s", p.signature, wantSig)
	}
	wantAuth := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, " +
		"SignedHeaders=content-type;host;x-amz-date, Signature=" + wantSig
	if got := req.Header.Get("Authorization"); got != wantAuth {
		t.Errorf("Authorization = %q, want %q", got, wantAuth)
	}
	if got := req.Header.Get("X-Amz-Date"); got != "20150830T123600Z" {
		t.Errorf("X-Amz-Date = %q", got)
	}
	if got := req.URL.RequestURI(); got != "/?Action=ListUsers&Version=2010-05-08" {
		t.Errorf("request URI = %q", got)
	}
}

func TestSigV4SigningKey(t *testing.T) {
	// The derived key of the same AWS documentation example.
	got := hex.EncodeToString(sigV4SigningKey(sigV4DocSecret, "20150830", "us-east-1", "iam"))
	if want := "c4afb1cc5771d871763a393e44b703571b55cc28424d1a5e86da6ed3c154a4b9"; got != want {
		t.Errorf("signing key = %s, want %s", got, want)
	}
}

// sigV4Vector is one file of testdata/sigv4, made by gen_vectors.py with
// botocore.
type sigV4Vector struct {
	Name            string `json:"name"`
	Destination     string `json:"destination"`
	Time            string `json:"time"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token"`
	Request         struct {
		Method  string      `json:"method"`
		Target  string      `json:"target"`
		Headers [][2]string `json:"headers"`
		Body    string      `json:"body"`
	} `json:"request"`
	Want struct {
		Target           string            `json:"target"`
		Headers          map[string]string `json:"headers"`
		CanonicalRequest string            `json:"canonical_request"`
		StringToSign     string            `json:"string_to_sign"`
	} `json:"want"`
}

// guestRequest makes a request as the gateway gets it from the guest: it
// parses the HTTP/1.1 text, then sets the URL as the reverse proxy does.
func guestRequest(t testing.TB, method, target string, headers [][2]string, body, dest string) *http.Request {
	t.Helper()
	var b strings.Builder
	b.WriteString(method + " " + target + " HTTP/1.1\r\n")
	for _, h := range headers {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	if body != "" || method == http.MethodPost {
		b.WriteString("Content-Length: " + strconv.Itoa(len(body)) + "\r\n")
	}
	b.WriteString("\r\n" + body)
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(b.String())))
	if err != nil {
		t.Fatal(err)
	}
	req.RequestURI = ""
	req.URL.Scheme = "https"
	req.URL.Host = dest
	return req
}

func TestSigV4BedrockVectors(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "sigv4", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 5 {
		t.Fatalf("found %d vector files in testdata/sigv4, want at least 5", len(files))
	}
	var colon, slash bool
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var v sigV4Vector
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		colon = colon || strings.Contains(v.Want.Target, "%3A")
		slash = slash || strings.Contains(v.Want.Target, "%2F")
		t.Run(v.Name, func(t *testing.T) {
			now, err := time.Parse(sigV4TimeFormat, v.Time)
			if err != nil {
				t.Fatal(err)
			}
			cred := AWSSecret{AccessKeyID: v.AccessKeyID, SecretAccessKey: v.SecretAccessKey, SessionToken: v.SessionToken}
			req := guestRequest(t, v.Request.Method, v.Request.Target, v.Request.Headers, v.Request.Body, v.Destination)
			hash, err := bufferSigV4Body(req, maxSigV4Body)
			if err != nil {
				t.Fatal(err)
			}
			p, err := signSigV4Parts(req, v.Destination, cred, hash, now)
			if err != nil {
				t.Fatal(err)
			}
			if p.canonicalRequest != v.Want.CanonicalRequest {
				t.Errorf("canonical request:\n%s\nwant:\n%s", p.canonicalRequest, v.Want.CanonicalRequest)
			}
			if p.stringToSign != v.Want.StringToSign {
				t.Errorf("string to sign:\n%s\nwant:\n%s", p.stringToSign, v.Want.StringToSign)
			}
			if got := req.URL.RequestURI(); got != v.Want.Target {
				t.Errorf("request URI = %q, want %q", got, v.Want.Target)
			}
			for _, k := range []string{"Authorization", "X-Amz-Date", "X-Amz-Security-Token", "Content-Type"} {
				want, ok := v.Want.Headers[k]
				got := req.Header.Values(k)
				switch {
				case !ok && len(got) != 0:
					t.Errorf("%s = %q, want none", k, got)
				case ok && (len(got) != 1 || got[0] != want):
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
			if got := req.Header.Values("X-Amz-Content-Sha256"); len(got) != 0 {
				t.Errorf("X-Amz-Content-Sha256 of the guest stays: %q", got)
			}
			if got := req.Header.Get("User-Agent"); got != "guest-sdk/1.0" {
				t.Errorf("User-Agent = %q: the signer must not change other headers", got)
			}

			// The wire form is what botocore signed.
			var wire bytes.Buffer
			if err := req.Write(&wire); err != nil {
				t.Fatal(err)
			}
			line, _, _ := strings.Cut(wire.String(), "\r\n")
			if want := v.Request.Method + " " + v.Want.Target + " HTTP/1.1"; line != want {
				t.Errorf("request line = %q, want %q", line, want)
			}
			if !bytes.HasSuffix(wire.Bytes(), []byte("\r\n\r\n"+v.Request.Body)) {
				t.Error("the body changed")
			}
			if err := verifySigV4Wire(wire.Bytes(), v.SecretAccessKey); err != nil {
				t.Error(err)
			}
		})
	}
	if !colon || !slash {
		t.Errorf("the vectors must have a path with %%3A (%v) and one with %%2F (%v)", colon, slash)
	}
}

// verifySigV4Wire checks the signature of a request as a server reads it
// from the wire. It works from the bytes only, with its own code, so that
// the test finds a request that sends something other than what the
// signer signed.
func verifySigV4Wire(wire []byte, secret string) error {
	r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(wire)))
	if err != nil {
		return fmt.Errorf("read the signed request: %v", err)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	auths := r.Header.Values("Authorization")
	if len(auths) != 1 {
		return fmt.Errorf("the request has %d Authorization headers", len(auths))
	}
	m := regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/([a-z0-9-]+)/([a-z0-9-]+)/aws4_request, SignedHeaders=([a-z0-9;-]+), Signature=([0-9a-f]{64})$`).FindStringSubmatch(auths[0])
	if m == nil {
		return fmt.Errorf("bad Authorization header %q", auths[0])
	}
	date, region, service, signedHeaders, signature := m[2], m[3], m[4], m[5], m[6]
	dates := r.Header.Values("X-Amz-Date")
	if len(dates) != 1 || !strings.HasPrefix(dates[0], date) {
		return fmt.Errorf("X-Amz-Date = %q, credential date %s", dates, date)
	}

	escape := func(s string, keepSlash bool) string {
		var b strings.Builder
		for _, c := range []byte(s) {
			if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
				c == '-' || c == '_' || c == '.' || c == '~' || keepSlash && c == '/' {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "%%%02X", c)
			}
		}
		return b.String()
	}
	rawPath, rawQuery, _ := strings.Cut(r.RequestURI, "?")
	var segs []string
	for _, s := range strings.Split(rawPath, "/") {
		switch s {
		case "", ".":
		case "..":
			if len(segs) > 0 {
				segs = segs[:len(segs)-1]
			}
		default:
			segs = append(segs, s)
		}
	}
	cpath := "/" + strings.Join(segs, "/")
	if len(segs) > 0 && strings.HasSuffix(rawPath, "/") {
		cpath += "/"
	}
	cpath = escape(cpath, true)

	var pairs [][2]string
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		dk, err1 := url.QueryUnescape(k)
		dv, err2 := url.QueryUnescape(v)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("bad query %q", rawQuery)
		}
		// The parameters of query authentication. Other names that start
		// with X-Amz- are ordinary parameters, and the signer keeps them.
		switch strings.ToLower(dk) {
		case "x-amz-algorithm", "x-amz-credential", "x-amz-date", "x-amz-expires",
			"x-amz-signedheaders", "x-amz-signature", "x-amz-security-token":
			return fmt.Errorf("the query has the auth parameter %q", dk)
		}
		pairs = append(pairs, [2]string{escape(dk, false), escape(dv, false)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	var q []string
	for _, p := range pairs {
		q = append(q, p[0]+"="+p[1])
	}
	cquery := strings.Join(q, "&")
	if cquery != rawQuery {
		return fmt.Errorf("the query %q is not in its canonical form %q", rawQuery, cquery)
	}

	var hdrs strings.Builder
	for _, name := range strings.Split(signedHeaders, ";") {
		var vals []string
		if name == "host" {
			vals = []string{r.Host}
		} else {
			vals = r.Header.Values(name)
		}
		if len(vals) == 0 {
			return fmt.Errorf("the signed header %s is not in the request", name)
		}
		for i, v := range vals {
			vals[i] = strings.Join(strings.Fields(v), " ")
		}
		hdrs.WriteString(name + ":" + strings.Join(vals, ",") + "\n")
	}
	sum := sha256.Sum256(body)
	canonical := r.Method + "\n" + cpath + "\n" + cquery + "\n" + hdrs.String() + "\n" + signedHeaders + "\n" + hex.EncodeToString(sum[:])
	crSum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + dates[0] + "\n" + date + "/" + region + "/" + service + "/aws4_request\n" + hex.EncodeToString(crSum[:])
	mac := func(key []byte, s string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(s))
		return h.Sum(nil)
	}
	key := mac(mac(mac(mac([]byte("AWS4"+secret), date), region), service), "aws4_request")
	if got := hex.EncodeToString(mac(key, toSign)); got != signature {
		return fmt.Errorf("the signature of the wire request does not verify; the server computes:\n%s", canonical)
	}
	return nil
}

const testDest = "bedrock-runtime.us-east-1.amazonaws.com:443"

var testTime = time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)

func newSigV4Request(t testing.TB, method, target, body string, headers ...[2]string) *http.Request {
	t.Helper()
	h := append([][2]string{{"Host", "bedrock-runtime.us-east-1.amazonaws.com"}}, headers...)
	return guestRequest(t, method, target, h, body, testDest)
}

func TestBedrockRegion(t *testing.T) {
	good := map[string]string{
		"bedrock-runtime.us-east-1.amazonaws.com":          "us-east-1",
		"bedrock-runtime.us-east-1.amazonaws.com:443":      "us-east-1",
		"BEDROCK-RUNTIME.EU-WEST-2.AMAZONAWS.COM.":         "eu-west-2",
		"bedrock-runtime-fips.us-gov-west-1.amazonaws.com": "us-gov-west-1",
		"bedrock-runtime.ap-southeast-2.amazonaws.com:443": "ap-southeast-2",
		"bedrock-runtime.il-central-1.amazonaws.com":       "il-central-1",
	}
	for host, want := range good {
		got, err := bedrockRegion(host)
		if err != nil || got != want {
			t.Errorf("bedrockRegion(%q) = %q, %v; want %q", host, got, err, want)
		}
	}
	bad := []string{
		"",
		"bedrock.us-east-1.amazonaws.com",
		"bedrock-runtime.amazonaws.com",
		"bedrock-runtime..amazonaws.com",
		"bedrock-runtime.us-east-1.amazonaws.com.evil.example",
		"bedrock-runtime.us-east-1.amazonaws.com.cn",
		"bedrock-runtime.us-east-1.api.aws",
		"x.bedrock-runtime.us-east-1.amazonaws.com",
		"bedrock-runtime.evil.us-east-1.amazonaws.com",
		"bedrock-runtime.us_east_1.amazonaws.com",
		"bedrock-runtime.us-east.amazonaws.com",
		"bedrock-runtime.us-east-100.amazonaws.com",
		"bedrock-runtime.u-east-1.amazonaws.com",
		"bedrock-runtime.AKIASANDPITabcdefghijklmnopqrstuvwxyz012345.amazonaws.com",
		"bedrock-agent-runtime.us-east-1.amazonaws.com",
		"bedrock-runtime-fips.amazonaws.com",
		"192.0.2.1",
		"[2001:db8::1]:443",
	}
	for _, host := range bad {
		_, err := bedrockRegion(host)
		if err != errSigV4Host {
			t.Errorf("bedrockRegion(%q) error = %v, want errSigV4Host", host, err)
		}
	}
}

func TestSigV4RefusesOtherHosts(t *testing.T) {
	for _, host := range []string{"bedrock.us-east-1.amazonaws.com", "bedrock-runtime.AKIASANDPITsecretsecretsecret.amazonaws.com", "api.anthropic.com"} {
		req := guestRequest(t, "POST", "/model/x/invoke", [][2]string{{"Host", host}}, "{}", host+":443")
		err := signSigV4(req, host+":443", docCred, sigV4EmptyHash, testTime)
		if err != errSigV4Host {
			t.Errorf("%s: error = %v, want errSigV4Host", host, err)
		}
		if err != nil && strings.Contains(err.Error(), host) {
			t.Errorf("the error quotes the host: %v", err)
		}
		if req.Header.Get("Authorization") != "" {
			t.Errorf("%s: the request got an Authorization header", host)
		}
	}
}

func TestSigV4HostHeader(t *testing.T) {
	cases := []struct {
		hostHeader string
		ok         bool
	}{
		{"bedrock-runtime.us-east-1.amazonaws.com", true},
		{"bedrock-runtime.us-east-1.amazonaws.com:443", true},
		{"Bedrock-Runtime.US-EAST-1.amazonaws.com.", true},
		{"bedrock-runtime.us-west-2.amazonaws.com", false},
		{"example.com", false},
		{"bedrock-runtime.us-east-1.amazonaws.com:44x", false},
		{"bedrock-runtime.us-east-1.amazonaws.com:", false},
		{"[bedrock-runtime.us-east-1.amazonaws.com]", false},
	}
	for _, tc := range cases {
		req := newSigV4Request(t, "POST", "/model/x/invoke", "{}")
		req.Host = tc.hostHeader
		hash, err := bufferSigV4Body(req, maxSigV4Body)
		if err != nil {
			t.Fatal(err)
		}
		err = signSigV4(req, testDest, docCred, hash, testTime)
		if tc.ok != (err == nil) {
			t.Errorf("Host %q: error = %v, want ok %v", tc.hostHeader, err, tc.ok)
		}
		if !tc.ok && err != errSigV4HostHeader {
			t.Errorf("Host %q: error = %v, want errSigV4HostHeader", tc.hostHeader, err)
		}
		if tc.ok && !strings.Contains(req.Header.Get("Authorization"), "/us-east-1/bedrock/aws4_request") {
			t.Errorf("Host %q: Authorization = %q", tc.hostHeader, req.Header.Get("Authorization"))
		}
		// The signer sends and signs the canonical Host header: lower
		// case, no trailing dot and no default port.
		if tc.ok && req.Host != "bedrock-runtime.us-east-1.amazonaws.com" {
			t.Errorf("Host %q: the signer sends Host %q", tc.hostHeader, req.Host)
		}
		if tc.ok {
			var wire bytes.Buffer
			if err := req.Write(&wire); err != nil {
				t.Fatal(err)
			}
			if err := verifySigV4Wire(wire.Bytes(), docSecret); err != nil {
				t.Errorf("Host %q: %v", tc.hostHeader, err)
			}
		}
	}
	// With no Host header, the transport sends the host of the URL. The
	// signer sends the canonical form of the connection host.
	for _, tc := range []struct{ dest, want string }{
		{testDest, "bedrock-runtime.us-east-1.amazonaws.com"},
		{"bedrock-runtime.us-east-1.amazonaws.com", "bedrock-runtime.us-east-1.amazonaws.com"},
		{"bedrock-runtime.us-east-1.amazonaws.com:8443", "bedrock-runtime.us-east-1.amazonaws.com:8443"},
	} {
		req := newSigV4Request(t, "GET", "/async-invoke", "")
		req.Host = ""
		req.URL.Host = tc.dest
		if err := signSigV4(req, tc.dest, docCred, sigV4EmptyHash, testTime); err != nil {
			t.Fatal(err)
		}
		if req.Host != tc.want {
			t.Errorf("%s: the signer sends Host %q, want %q", tc.dest, req.Host, tc.want)
		}
		var wire bytes.Buffer
		if err := req.Write(&wire); err != nil {
			t.Fatal(err)
		}
		if err := verifySigV4Wire(wire.Bytes(), docSecret); err != nil {
			t.Errorf("%s: %v", tc.dest, err)
		}
	}
	// Plain HTTP has the default port 80.
	if got := sigV4CanonicalHost("Bedrock-Runtime.us-east-1.amazonaws.com.:80", "http"); got != "bedrock-runtime.us-east-1.amazonaws.com" {
		t.Errorf("sigV4CanonicalHost with port 80 over HTTP = %q", got)
	}
	if got := sigV4CanonicalHost("bedrock-runtime.us-east-1.amazonaws.com:80", "https"); got != "bedrock-runtime.us-east-1.amazonaws.com:80" {
		t.Errorf("sigV4CanonicalHost with port 80 over HTTPS = %q", got)
	}
}

func TestSigV4CanonicalPath(t *testing.T) {
	cases := []struct{ in, wire, canonical string }{
		{"/", "/", "/"},
		{"/model/a.b-v1%3A0/invoke", "/model/a.b-v1%3A0/invoke", "/model/a.b-v1%253A0/invoke"},
		{"/model/a.b-v1:0/invoke", "/model/a.b-v1%3A0/invoke", "/model/a.b-v1%253A0/invoke"},
		{"/model/arn%3Aaws%2fx/invoke", "/model/arn%3Aaws%2Fx/invoke", "/model/arn%253Aaws%252Fx/invoke"},
		{"/a%7Eb/c~d/%41", "/a~b/c~d/A", "/a~b/c~d/A"},
		{"/a%20b/c+d/e@f", "/a%20b/c%2Bd/e%40f", "/a%2520b/c%252Bd/e%2540f"},
		{"/a//b/./c/../d/", "/a//b/./c/../d/", "/a/b/d/"},
		{"/../..", "/../..", "/"},
		{"/a/b/..", "/a/b/..", "/a"},
		{"//", "//", "/"},
		{"/%C3%A9t%C3%A9", "/%C3%A9t%C3%A9", "/%25C3%25A9t%25C3%25A9"},
	}
	for _, tc := range cases {
		req := newSigV4Request(t, "GET", tc.in, "")
		p, err := signSigV4Parts(req, testDest, docCred, sigV4EmptyHash, testTime)
		if err != nil {
			t.Errorf("%s: %v", tc.in, err)
			continue
		}
		if got := req.URL.EscapedPath(); got != tc.wire {
			t.Errorf("%s: wire path = %q, want %q", tc.in, got, tc.wire)
		}
		if got := strings.Split(p.canonicalRequest, "\n")[1]; got != tc.canonical {
			t.Errorf("%s: canonical URI = %q, want %q", tc.in, got, tc.canonical)
		}
		var wire bytes.Buffer
		if err := req.Write(&wire); err != nil {
			t.Fatal(err)
		}
		if err := verifySigV4Wire(wire.Bytes(), docSecret); err != nil {
			t.Errorf("%s: %v", tc.in, err)
		}
	}
}

func TestSigV4CanonicalQuery(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"b=2&a=1", "a=1&b=2"},
		{"a=2&a=1&a=10", "a=1&a=10&a=2"},
		{"a-b=1&a=2", "a=2&a-b=1"},
		{"x=a+b&y=a%2Bb&z=a%20b", "x=a%20b&y=a%2Bb&z=a%20b"},
		{"flag&&=v&k=", "=v&flag=&k="},
		{"k=%7e%2a%3a/", "k=~%2A%3A%2F"},
		{"X-Amz-Signature=abc&x-amz-credential=k%2Fd&X-AMZ-DATE=1&X-Amz-Expires=5&X-Amz-Algorithm=a&X-Amz-SignedHeaders=host&X-Amz-Security-Token=t&keep=1", "keep=1"},
		{"X-Amz-Signature", ""},
		// Only the parameters of query authentication go.
		{"X-Amz-Foo=1&X-AmZ-&x-amz-signature-v=2", "X-AmZ-=&X-Amz-Foo=1&x-amz-signature-v=2"},
	}
	for _, tc := range cases {
		got, err := sigV4CanonicalQuery(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("sigV4CanonicalQuery(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"a=%zz", "%x=1", "a=%"} {
		if _, err := sigV4CanonicalQuery(bad); err != errSigV4Query {
			t.Errorf("sigV4CanonicalQuery(%q) error = %v, want errSigV4Query", bad, err)
		}
	}

	// The signer sends the canonical query, with no ForceQuery.
	req := newSigV4Request(t, "GET", "/async-invoke?nextToken=a+b&X-Amz-Signature=00&maxResults=1", "")
	if err := signSigV4(req, testDest, docCred, sigV4EmptyHash, testTime); err != nil {
		t.Fatal(err)
	}
	if got := req.URL.RequestURI(); got != "/async-invoke?maxResults=1&nextToken=a%20b" {
		t.Errorf("request URI = %q", got)
	}
	req = newSigV4Request(t, "GET", "/async-invoke?X-Amz-Signature=00", "")
	if err := signSigV4(req, testDest, docCred, sigV4EmptyHash, testTime); err != nil {
		t.Fatal(err)
	}
	if got := req.URL.RequestURI(); got != "/async-invoke" {
		t.Errorf("request URI = %q", got)
	}
}

func TestSigV4Headers(t *testing.T) {
	cred := docCred
	cred.SessionToken = "FwoGZXIvYXdzEXAMPLE/token+value="
	req := newSigV4Request(t, "POST", "/model/x/converse", `{"a":1}`,
		[2]string{"content-type", "application/json; \t charset=utf-8 "},
		[2]string{"authorization", "AWS4-HMAC-SHA256 Credential=AKIASANDPITx/..."},
		[2]string{"X-AMZ-DATE", "20000101T000000Z"},
		[2]string{"X-Amz-Security-Token", "sandpit-guest"},
		[2]string{"X-Amz-Content-SHA256", "UNSIGNED-PAYLOAD"},
		[2]string{"X-Amzn-Bedrock-Trace", "ENABLED"},
		[2]string{"Accept", "application/json"},
	)
	hash, err := bufferSigV4Body(req, maxSigV4Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := signSigV4(req, testDest, cred, hash, testTime); err != nil {
		t.Fatal(err)
	}
	want := http.Header{
		"Content-Type":         {"application/json; charset=utf-8"},
		"X-Amz-Date":           {"20240115T103000Z"},
		"X-Amz-Security-Token": {cred.SessionToken},
		"X-Amzn-Bedrock-Trace": {"ENABLED"},
		"Accept":               {"application/json"},
	}
	// The transport writes Content-Length from ContentLength.
	got := req.Header.Clone()
	got.Del("Content-Length")
	auth := got.Get("Authorization")
	got.Del("Authorization")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("headers = %v, want %v", got, want)
	}
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20240115/us-east-1/bedrock/aws4_request, SignedHeaders=content-type;host;x-amz-date;x-amz-security-token, Signature=") {
		t.Errorf("Authorization = %q", auth)
	}
	var wire bytes.Buffer
	if err := req.Write(&wire); err != nil {
		t.Fatal(err)
	}
	if err := verifySigV4Wire(wire.Bytes(), docSecret); err != nil {
		t.Error(err)
	}
	if bytes.Contains(wire.Bytes(), []byte(docSecret)) {
		t.Error("the secret key is in the request")
	}

	// With no Content-Type, the signer signs host and x-amz-date only.
	req = newSigV4Request(t, "GET", "/async-invoke", "")
	if err := signSigV4(req, testDest, docCred, sigV4EmptyHash, testTime); err != nil {
		t.Fatal(err)
	}
	if auth := req.Header.Get("Authorization"); !strings.Contains(auth, "SignedHeaders=host;x-amz-date,") {
		t.Errorf("Authorization = %q", auth)
	}
	if v := req.Header.Values("X-Amz-Security-Token"); len(v) != 0 {
		t.Errorf("X-Amz-Security-Token = %q with no session token", v)
	}

	// Two Content-Type headers are joined with a comma.
	req = newSigV4Request(t, "POST", "/x", "", [2]string{"Content-Type", "a/b"}, [2]string{"Content-Type", " c/d"})
	p, err := signSigV4Parts(req, testDest, docCred, sigV4EmptyHash, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.canonicalRequest, "\ncontent-type:a/b,c/d\n") || req.Header.Get("Content-Type") != "a/b,c/d" {
		t.Errorf("Content-Type = %q, canonical request:\n%s", req.Header.Values("Content-Type"), p.canonicalRequest)
	}
}

// sigV4Snapshot is the state of a request that signSigV4 can change.
type sigV4Snapshot struct {
	Method string
	URL    url.URL
	Host   string
	Header http.Header
}

func snapshotRequest(r *http.Request) sigV4Snapshot {
	return sigV4Snapshot{Method: r.Method, URL: *r.URL, Host: r.Host, Header: r.Header.Clone()}
}

func TestSigV4NoChangeOnError(t *testing.T) {
	cases := []struct {
		name string
		req  func() *http.Request
		host string
		cred AWSSecret
		hash string
		want error
	}{
		{"bad query", func() *http.Request { return newSigV4Request(t, "GET", "/x?a=%zz", "") }, testDest, docCred, sigV4EmptyHash, errSigV4Query},
		{"other host", func() *http.Request { return newSigV4Request(t, "GET", "/x", "") }, "bedrock.us-east-1.amazonaws.com", docCred, sigV4EmptyHash, errSigV4Host},
		{"bad content type", func() *http.Request {
			r := newSigV4Request(t, "POST", "/x", "")
			r.Header.Set("Content-Type", "text/plain; name=\x01")
			return r
		}, testDest, docCred, sigV4EmptyHash, errSigV4ContentType},
		{"non-ASCII content type", func() *http.Request {
			return newSigV4Request(t, "POST", "/x", "", [2]string{"Content-Type", "text/plain; name=\xc3\xa9"})
		}, testDest, docCred, sigV4EmptyHash, errSigV4ContentType},
		{"Unicode space in content type", func() *http.Request {
			return newSigV4Request(t, "POST", "/x", "", [2]string{"Content-Type", "application/json "})
		}, testDest, docCred, sigV4EmptyHash, errSigV4ContentType},
		{"Unicode space inside content type", func() *http.Request {
			return newSigV4Request(t, "POST", "/x", "", [2]string{"Content-Type", "text/plain; charset=utf-8"})
		}, testDest, docCred, sigV4EmptyHash, errSigV4ContentType},
		{"no key", func() *http.Request { return newSigV4Request(t, "GET", "/x", "") }, testDest, AWSSecret{}, sigV4EmptyHash, errSigV4Credentials},
		{"bad token", func() *http.Request { return newSigV4Request(t, "GET", "/x", "") }, testDest,
			AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret, SessionToken: "bad token\r\nX-Injected: 1"}, sigV4EmptyHash, errSigV4Credentials},
		{"bad hash", func() *http.Request { return newSigV4Request(t, "GET", "/x", "") }, testDest, docCred, "UNSIGNED-PAYLOAD", errSigV4PayloadHash},
		{"upper-case hash", func() *http.Request { return newSigV4Request(t, "GET", "/x", "") }, testDest, docCred, strings.ToUpper(sigV4EmptyHash), errSigV4PayloadHash},
		{"opaque URL", func() *http.Request {
			r := newSigV4Request(t, "GET", "/x", "")
			r.URL.Opaque = "//bedrock-runtime.us-east-1.amazonaws.com/x"
			return r
		}, testDest, docCred, sigV4EmptyHash, errSigV4URL},
		{"asterisk", func() *http.Request { return newSigV4Request(t, "OPTIONS", "*", "") }, testDest, docCred, sigV4EmptyHash, errSigV4URL},
	}
	for _, tc := range cases {
		req := tc.req()
		before := snapshotRequest(req)
		err := signSigV4(req, tc.host, tc.cred, tc.hash, testTime)
		if err != tc.want {
			t.Errorf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
		if after := snapshotRequest(req); !reflect.DeepEqual(before, after) {
			t.Errorf("%s: the request changed on an error:\n%+v\n%+v", tc.name, before, after)
		}
		if err != nil && (strings.Contains(err.Error(), docSecret) || strings.Contains(err.Error(), "%zz") || strings.Contains(err.Error(), "bad token")) {
			t.Errorf("%s: the error quotes the request or the key: %v", tc.name, err)
		}
	}
	if err := signSigV4(nil, testDest, docCred, sigV4EmptyHash, testTime); err != errSigV4URL {
		t.Errorf("nil request: error = %v", err)
	}
}

func TestSigV4ZeroTimeIsNow(t *testing.T) {
	req := newSigV4Request(t, "GET", "/x", "")
	before := time.Now().UTC().Add(-time.Second)
	if err := signSigV4(req, testDest, docCred, sigV4EmptyHash, time.Time{}); err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(sigV4TimeFormat, req.Header.Get("X-Amz-Date"))
	if err != nil || got.Before(before.Truncate(time.Second)) || got.After(time.Now().Add(time.Second)) {
		t.Errorf("X-Amz-Date = %q, %v", req.Header.Get("X-Amz-Date"), err)
	}
}

func TestBufferSigV4Body(t *testing.T) {
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])
	}
	check := func(t *testing.T, req *http.Request, want string) {
		t.Helper()
		hash, err := bufferSigV4Body(req, maxSigV4Body)
		if err != nil {
			t.Fatal(err)
		}
		if hash != sum(want) {
			t.Errorf("hash = %s, want %s", hash, sum(want))
		}
		if req.ContentLength != int64(len(want)) || req.TransferEncoding != nil || req.Trailer != nil {
			t.Errorf("ContentLength %d, TransferEncoding %q, Trailer %v", req.ContentLength, req.TransferEncoding, req.Trailer)
		}
		for i := 0; i < 2; i++ {
			b, err := req.GetBody()
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(b)
			if string(got) != want {
				t.Errorf("GetBody = %q, want %q", got, want)
			}
		}
		got, _ := io.ReadAll(req.Body)
		if string(got) != want {
			t.Errorf("Body = %q, want %q", got, want)
		}
	}

	t.Run("known length", func(t *testing.T) {
		check(t, newSigV4Request(t, "POST", "/x", `{"prompt":"hi"}`), `{"prompt":"hi"}`)
	})
	t.Run("chunked with trailer", func(t *testing.T) {
		raw := "POST /x HTTP/1.1\r\nHost: bedrock-runtime.us-east-1.amazonaws.com\r\nTransfer-Encoding: chunked\r\nTrailer: X-T\r\n\r\n" +
			"5\r\nhello\r\n6\r\n world\r\n0\r\nX-T: v\r\n\r\n"
		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
		if err != nil {
			t.Fatal(err)
		}
		if req.ContentLength != -1 {
			t.Fatalf("ContentLength = %d", req.ContentLength)
		}
		check(t, req, "hello world")
	})
	t.Run("no body", func(t *testing.T) {
		req := newSigV4Request(t, "GET", "/x", "")
		check(t, req, "")
		if req.Body != http.NoBody {
			t.Errorf("Body = %T, want http.NoBody", req.Body)
		}
		req = &http.Request{Method: "GET", URL: &url.URL{Path: "/"}, Header: http.Header{}}
		check(t, req, "")
	})
	t.Run("limit", func(t *testing.T) {
		body := strings.Repeat("a", 100)
		req := newSigV4Request(t, "POST", "/x", body)
		if _, err := bufferSigV4Body(req, 100); err != nil {
			t.Errorf("a body at the limit: %v", err)
		}
		// A known length over the limit fails before the read.
		req = newSigV4Request(t, "POST", "/x", body)
		if _, err := bufferSigV4Body(req, 99); !errors.Is(err, errSigV4BodyTooLarge) {
			t.Errorf("error = %v, want errSigV4BodyTooLarge", err)
		}
		// An unknown length fails after limit+1 bytes.
		req = newSigV4Request(t, "POST", "/x", body)
		req.ContentLength = -1
		if _, err := bufferSigV4Body(req, 99); !errors.Is(err, errSigV4BodyTooLarge) {
			t.Errorf("error = %v, want errSigV4BodyTooLarge", err)
		} else if !strings.Contains(err.Error(), "99 bytes") {
			t.Errorf("error = %v, want the limit", err)
		}
		// A limit above maxSigV4Body means maxSigV4Body.
		req = newSigV4Request(t, "POST", "/x", body)
		req.ContentLength = maxSigV4Body + 1
		if _, err := bufferSigV4Body(req, 1<<40); !errors.Is(err, errSigV4BodyTooLarge) {
			t.Errorf("error = %v, want errSigV4BodyTooLarge", err)
		}
		// A limit of 0 or less is an empty budget: it allows only an
		// empty body, also when the length is not known.
		for _, limit := range []int64{0, -1} {
			req = newSigV4Request(t, "POST", "/x", "a")
			if _, err := bufferSigV4Body(req, limit); !errors.Is(err, errSigV4BodyTooLarge) {
				t.Errorf("limit %d: error = %v, want errSigV4BodyTooLarge", limit, err)
			}
			req = newSigV4Request(t, "POST", "/x", "a")
			req.ContentLength = -1
			if _, err := bufferSigV4Body(req, limit); !errors.Is(err, errSigV4BodyTooLarge) {
				t.Errorf("limit %d, unknown length: error = %v, want errSigV4BodyTooLarge", limit, err)
			}
			req = newSigV4Request(t, "POST", "/x", "")
			if hash, err := bufferSigV4Body(req, limit); err != nil || hash != sigV4EmptyHash {
				t.Errorf("limit %d, empty body: %s, %v", limit, hash, err)
			}
		}
	})
	t.Run("event stream", func(t *testing.T) {
		for _, h := range [][2]string{
			{"Content-Type", "application/vnd.amazon.eventstream"},
			{"content-type", " Application/Vnd.Amazon.EventStream ; charset=x"},
			{"X-Amz-Content-Sha256", "STREAMING-AWS4-HMAC-SHA256-EVENTS"},
			{"x-amz-content-sha256", "streaming-unsigned-payload-trailer"},
		} {
			req := newSigV4Request(t, "POST", "/model/x/invoke-with-bidirectional-stream", "data", h)
			if _, err := bufferSigV4Body(req, maxSigV4Body); err != errSigV4EventStream {
				t.Errorf("%q: error = %v, want errSigV4EventStream", h, err)
			}
		}
	})
	t.Run("read error", func(t *testing.T) {
		req := newSigV4Request(t, "POST", "/x", "")
		req.ContentLength = -1
		req.Body = io.NopCloser(io.MultiReader(strings.NewReader("abc"), errReader{}))
		if _, err := bufferSigV4Body(req, maxSigV4Body); err == nil || !strings.Contains(err.Error(), "read the request body") {
			t.Errorf("error = %v", err)
		}
	})
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

// TestSigV4AfterWrapRequestBody uses the order of Values.prepare: the
// misuse check wraps the body, then the signer reads it. A placeholder of
// another binding in the body gives a *Misuse.
func TestSigV4AfterWrapRequestBody(t *testing.T) {
	const other = "sk-ant-sandpit-OTHEROTHEROTHER"
	needles := []needle{{s: other, service: "anthropic"}}

	req := newSigV4Request(t, "POST", "/model/x/invoke", `{"k":"`+other+`"}`)
	wrapRequestBody(req, needles, "bedrock-runtime.us-east-1.amazonaws.com")
	_, err := bufferSigV4Body(req, maxSigV4Body)
	var m *Misuse
	if !errors.As(err, &m) || m.Service != "anthropic" || m.Where != "body" {
		t.Fatalf("error = %v, want a *Misuse in the body", err)
	}
	if strings.Contains(err.Error(), other) {
		t.Errorf("the error quotes the placeholder: %v", err)
	}

	req = newSigV4Request(t, "POST", "/model/x/invoke", `{"k":"clean"}`, [2]string{"Content-Type", "application/json"})
	wrapRequestBody(req, needles, "bedrock-runtime.us-east-1.amazonaws.com")
	hash, err := bufferSigV4Body(req, maxSigV4Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := signSigV4(req, testDest, docCred, hash, testTime); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	if err := req.Write(&wire); err != nil {
		t.Fatal(err)
	}
	if err := verifySigV4Wire(wire.Bytes(), docSecret); err != nil {
		t.Error(err)
	}
}

var authRE = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20240115/[a-z0-9-]+/bedrock/aws4_request, SignedHeaders=(content-type;)?host;x-amz-date(;x-amz-security-token)?, Signature=[0-9a-f]{64}$`)

// FuzzSigV4Canonical signs requests that a guest can send. A signed
// request must verify on the wire with independent code, and signing it
// again must give the same request. An error must be one of the fixed
// errors, and must leave the request as it was.
func FuzzSigV4Canonical(f *testing.F) {
	f.Add("POST", "/model/example.text-model-v1%3A0/invoke", "application/json", "bedrock-runtime.us-east-1.amazonaws.com", "", "Authorization", "AWS4-HMAC-SHA256 x", []byte(`{"a":1}`))
	f.Add("POST", "/model/arn:aws:bedrock:us-west-2:1:inference-profile%2Fus.x-v2:0/converse", "application/json;  charset=utf-8", "bedrock-runtime.us-west-2.amazonaws.com", "IQoJb3JpZ2luX2VjEXAMPLE+/=", "X-Amz-Date", "20000101T000000Z", []byte("{}"))
	f.Add("GET", "/async-invoke?maxResults=10&nextToken=a+b%2Fc&X-Amz-Signature=00&x-amz-credential=k", "", "bedrock-runtime-fips.us-gov-west-1.amazonaws.com:443", "", "X-Amz-Security-Token", "t", []byte(nil))
	f.Add("GET", "/a//b/./c/../%7e%2a?=&&k&b=2&a=1&a=0", "", "BEDROCK-RUNTIME.EU-WEST-2.amazonaws.com.", "", "", "", []byte(nil))
	f.Add("PUT", "/x%zz?q=%zz", "text/plain", "bedrock-runtime.us-east-1.amazonaws.com", "bad token", "X", "y", []byte("z"))
	f.Add("POST", "/model/x/invoke", "application/vnd.amazon.eventstream", "bedrock-runtime.us-east-1.amazonaws.com", "", "", "", []byte("e"))
	f.Add("GET", "/", "", "bedrock.us-east-1.amazonaws.com", "", "", "", []byte(nil))
	f.Add("0", "/?X-AmZ-&X-Amz-Foo=1", "", "BedroCk-runtime.AA-A-0.AmAZonAws.Com", "", "0", "0", []byte("0"))
	f.Fuzz(func(t *testing.T, method, target, contentType, host, token, hname, hvalue string, body []byte) {
		headers := [][2]string{{"Host", host}}
		if contentType != "" {
			headers = append(headers, [2]string{"Content-Type", contentType})
		}
		if hname != "" {
			headers = append(headers, [2]string{hname, hvalue})
		}
		var b strings.Builder
		b.WriteString(method + " " + target + " HTTP/1.1\r\n")
		for _, h := range headers {
			b.WriteString(h[0] + ": " + h[1] + "\r\n")
		}
		b.WriteString("Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n")
		b.Write(body)
		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(b.String())))
		if err != nil {
			// The gateway does not get such a request.
			return
		}
		dest := req.Host
		req.RequestURI = ""
		req.URL.Scheme = "https"
		req.URL.Host = dest
		cred := AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret, SessionToken: token}

		hash, err := bufferSigV4Body(req, 1<<20)
		if err != nil {
			if err != errSigV4EventStream && !errors.Is(err, errSigV4BodyTooLarge) {
				t.Fatalf("bufferSigV4Body: unexpected error %v", err)
			}
			return
		}
		before := snapshotRequest(req)
		p, err := signSigV4Parts(req, dest, cred, hash, testTime)
		if err != nil {
			if !slices.Contains(sigV4Errors, err) {
				t.Fatalf("error %q is not one of the fixed errors", err)
			}
			if after := snapshotRequest(req); !reflect.DeepEqual(before, after) {
				t.Fatalf("the request changed on an error:\n%+v\n%+v", before, after)
			}
			return
		}
		auth := req.Header.Values("Authorization")
		if len(auth) != 1 || !authRE.MatchString(auth[0]) || !strings.HasSuffix(auth[0], "Signature="+p.signature) {
			t.Fatalf("Authorization = %q", auth)
		}
		if h := sigV4HostName(dest); req.Host != h && !strings.HasPrefix(req.Host, h+":") {
			t.Fatalf("the signer sends Host %q for the connection host %q", req.Host, dest)
		}
		for _, k := range []string{"X-Amz-Date", "X-Amz-Content-Sha256", "X-Amz-Security-Token"} {
			n := len(req.Header.Values(k))
			want := 0
			if k == "X-Amz-Date" || k == "X-Amz-Security-Token" && token != "" {
				want = 1
			}
			if n != want {
				t.Fatalf("%d %s headers, want %d", n, k, want)
			}
		}
		for _, k := range strings.Split(p.canonicalRequest, "\n")[2:3] {
			for _, part := range strings.Split(k, "&") {
				name, _, _ := strings.Cut(part, "=")
				if sigV4IsQueryAuth(name) {
					t.Fatalf("the canonical query has %q", name)
				}
			}
		}

		var wire bytes.Buffer
		if err := req.Write(&wire); err != nil {
			t.Fatalf("write the signed request: %v", err)
		}
		if bytes.Contains(wire.Bytes(), []byte(docSecret)) {
			t.Fatal("the secret key is in the request")
		}
		if err := verifySigV4Wire(wire.Bytes(), docSecret); err != nil {
			t.Fatal(err)
		}

		// The signed request is in canonical form: a second signature of
		// the same bytes at the same time gives the same request.
		again, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(wire.Bytes())))
		if err != nil {
			t.Fatal(err)
		}
		again.RequestURI = ""
		again.URL.Scheme = "https"
		again.URL.Host = dest
		hash2, err := bufferSigV4Body(again, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		p2, err := signSigV4Parts(again, dest, cred, hash2, testTime)
		if err != nil {
			t.Fatal(err)
		}
		if p2 != p {
			t.Fatalf("a second signature differs:\n%s\n%s", p.canonicalRequest, p2.canonicalRequest)
		}
		if again.URL.RequestURI() != req.URL.RequestURI() {
			t.Fatalf("request URI %q, then %q", req.URL.RequestURI(), again.URL.RequestURI())
		}
	})
}
