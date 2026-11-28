package credentials

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// AWS Signature Version 4 for Amazon Bedrock.
//
// The guest has only placeholders for the aws service, so it cannot sign a
// request. The proxy removes the auth headers of the guest and signs the
// request again with the real key. These rules apply:
//
//   - The region comes only from the host name of the connection, which
//     must be bedrock-runtime.<region>.amazonaws.com or
//     bedrock-runtime-fips.<region>.amazonaws.com. The Host header must
//     name the same host. The signing name is "bedrock".
//   - The canonical URI is the escaped path, escaped again. This is the
//     rule for all services other than Amazon S3. Model IDs such as
//     "...-v1:0" and ARNs with "%2F" need it.
//   - The signed headers are content-type (when the request has one), host,
//     x-amz-date and x-amz-security-token (when the key has a session
//     token).
//   - The signer removes the query parameters of query authentication
//     (X-Amz-Signature and the others), because the request gets header
//     authentication.
//   - The payload hash is the SHA-256 hash of the body bytes.
//
// The signer writes the Host header, the path, the query and the
// Content-Type header in the canonical form that it signs. So the server
// reads the same text that the signer signed, also for a request that the
// guest encoded in an unusual way.
//
// Nothing here writes the canonical request, the string to sign, the
// signature or a header value to a log or an error. A signature is a
// credential for some minutes.

const (
	sigV4Algorithm  = "AWS4-HMAC-SHA256"
	sigV4Service    = "bedrock"
	sigV4TimeFormat = "20060102T150405Z"
	sigV4Terminator = "aws4_request"
	// sigV4EmptyHash is the SHA-256 hash of no bytes.
	sigV4EmptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// sigV4EventStream is the media type of an AWS event stream.
	sigV4EventStream = "application/vnd.amazon.eventstream"
	// sigV4Streaming starts the X-Amz-Content-Sha256 value of a payload
	// that has a signature for each chunk or event.
	sigV4Streaming = "STREAMING-"

	// maxSigV4Body is the largest request body that bufferSigV4Body reads
	// into memory: 32 MiB. The signature covers the hash of the body, and
	// the signature goes in a header before the body. So the gateway must
	// read all of the body before it sends the request.
	maxSigV4Body = 32 << 20
)

// sigV4QueryAuth are the query parameters of query authentication
// (presigned URLs). The signer removes them, with no regard to case.
var sigV4QueryAuth = []string{
	"X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Date", "X-Amz-Expires",
	"X-Amz-SignedHeaders", "X-Amz-Signature", "X-Amz-Security-Token",
}

// sigV4Removed are the request headers that the signer removes before it
// writes its own. The removal ignores case.
var sigV4Removed = []string{"Authorization", "X-Amz-Date", "X-Amz-Security-Token", "X-Amz-Content-Sha256"}

// The errors of the signer. Each one has a fixed text, so that an error
// never quotes a host, a path, a header or a secret.
var (
	errSigV4Host         = errors.New("the gateway signs AWS requests only for Amazon Bedrock runtime hosts, bedrock-runtime.<region>.amazonaws.com and bedrock-runtime-fips.<region>.amazonaws.com")
	errSigV4HostHeader   = errors.New("the Host header of the request does not name the host of the connection, so the gateway cannot sign the request")
	errSigV4URL          = errors.New("the request URL has a form that the gateway cannot sign")
	errSigV4Path         = errors.New("the request path has a percent escape that is not valid, so the gateway cannot sign the request")
	errSigV4Query        = errors.New("the request query has a percent escape that is not valid, so the gateway cannot sign the request")
	errSigV4ContentType  = errors.New("the Content-Type header of the request has characters that the gateway cannot sign")
	errSigV4Credentials  = errors.New("the aws secret is not complete or not valid, so the gateway cannot sign the request")
	errSigV4PayloadHash  = errors.New("the payload hash for SigV4 signing is not a SHA-256 hash in lower-case hexadecimal")
	errSigV4EventStream  = errors.New("the gateway cannot sign a request body that is an AWS event stream: Bedrock bidirectional streaming is not supported")
	errSigV4BodyTooLarge = errors.New("the request body is too large for the gateway to sign")
)

// bufferSigV4Body reads the body of r into memory, and returns the
// hexadecimal SHA-256 hash of the body for signSigV4.
//
// Call it after wrapRequestBody, so that the misuse check reads the body
// on the way. A read error then can wrap a *Misuse; use errors.As to find
// it. The function reads at most limit bytes. A limit of more than
// maxSigV4Body (32 MiB) means maxSigV4Body. A limit of 0 or less allows
// only an empty body. So a caller that counts the body memory of a
// sandbox can give the room that is left, and an empty budget refuses
// each body. A larger body gives an error that wraps
// errSigV4BodyTooLarge; the proxy then answers 413.
//
// A request body that is an AWS event stream gives errSigV4EventStream
// before the function reads it. Such a body has a signature for each
// event, which the gateway cannot make.
//
// On success, r gets a new Body and GetBody with the same bytes, and an
// exact ContentLength. The function removes TransferEncoding and Trailer:
// a body with a known length has no chunks, so it cannot carry trailers.
// The misuse check of the trailers runs at the end of the body, before the
// function removes them.
func bufferSigV4Body(r *http.Request, limit int64) (string, error) {
	if r == nil {
		return "", errSigV4URL
	}
	if limit > maxSigV4Body {
		limit = maxSigV4Body
	}
	if limit < 0 {
		limit = 0
	}
	if sigV4StreamingBody(r.Header) {
		return "", errSigV4EventStream
	}
	tooLarge := fmt.Errorf("%w: the limit is %d bytes", errSigV4BodyTooLarge, limit)
	var body []byte
	if r.Body != nil && r.Body != http.NoBody {
		if r.ContentLength > limit {
			_ = r.Body.Close()
			return "", tooLarge
		}
		var buf bytes.Buffer
		if r.ContentLength > 0 {
			// Room for the body and for the read that finds the end, so
			// that the buffer does not grow again.
			buf.Grow(int(r.ContentLength) + bytes.MinRead)
		}
		_, err := buf.ReadFrom(io.LimitReader(r.Body, limit+1))
		_ = r.Body.Close()
		if err != nil {
			return "", fmt.Errorf("read the request body: %w", err)
		}
		if int64(buf.Len()) > limit {
			return "", tooLarge
		}
		body = buf.Bytes()
	}
	setSigV4Body(r, body)
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// setSigV4Body gives r the body b with an exact length.
func setSigV4Body(r *http.Request, b []byte) {
	r.ContentLength = int64(len(b))
	r.TransferEncoding = nil
	r.Trailer = nil
	if len(b) == 0 {
		r.Body = http.NoBody
		r.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

// sigV4StreamingBody tells if the request body is an AWS event stream, or
// has a payload format of more than one signature.
func sigV4StreamingBody(h http.Header) bool {
	for k, vs := range h {
		switch {
		case strings.EqualFold(k, "Content-Type"):
			for _, v := range vs {
				mt, _, _ := strings.Cut(v, ";")
				if strings.EqualFold(strings.TrimSpace(mt), sigV4EventStream) {
					return true
				}
			}
		case strings.EqualFold(k, "X-Amz-Content-Sha256"):
			for _, v := range vs {
				v = strings.TrimSpace(v)
				if len(v) >= len(sigV4Streaming) && strings.EqualFold(v[:len(sigV4Streaming)], sigV4Streaming) {
					return true
				}
			}
		}
	}
	return false
}

// signSigV4 signs r for Amazon Bedrock with AWS Signature Version 4 and the
// key cred. host is the host of the connection, with or without a port,
// as Prepare gets it. payloadHash is the hexadecimal SHA-256 hash of the
// body that r sends; bufferSigV4Body returns it. now is the signing time;
// the zero time means the current time.
//
// The function removes the Authorization, X-Amz-Date,
// X-Amz-Security-Token and X-Amz-Content-Sha256 headers of the guest, and
// the query parameters of query authentication. It writes the Host header,
// the path, the query and the Content-Type header in their canonical form,
// then writes X-Amz-Date, X-Amz-Security-Token (for a session token) and
// Authorization. It does not change other headers or the body.
//
// On an error, r does not change. The text of an error never quotes the
// request or the key.
func signSigV4(r *http.Request, host string, cred AWSSecret, payloadHash string, now time.Time) error {
	_, err := signSigV4Parts(r, host, cred, payloadHash, now)
	return err
}

// sigV4Parts are the intermediate texts of one signature, for tests. They
// are credentials: never write them to a log.
type sigV4Parts struct {
	canonicalRequest string
	stringToSign     string
	signature        string
}

func signSigV4Parts(r *http.Request, host string, cred AWSSecret, payloadHash string, now time.Time) (sigV4Parts, error) {
	if r == nil || r.URL == nil {
		return sigV4Parts{}, errSigV4URL
	}
	region, err := bedrockRegion(host)
	if err != nil {
		return sigV4Parts{}, err
	}
	if !sigV4SameHost(sigV4WireHost(r), host) {
		return sigV4Parts{}, errSigV4HostHeader
	}
	if cred.validate() != nil {
		return sigV4Parts{}, errSigV4Credentials
	}
	if now.IsZero() {
		now = time.Now()
	}
	s := sigV4{region: region, service: sigV4Service, cred: cred, now: now, host: sigV4CanonicalHost(host, r.URL.Scheme)}
	return s.sign(r, payloadHash)
}

// sigV4 signs requests for one region and service.
type sigV4 struct {
	region  string
	service string
	cred    AWSSecret
	now     time.Time
	// host is the Host header that the signer sends and signs. When it is
	// empty, the signer signs the Host header of the request as it is.
	host string
}

// sign signs r. It makes all canonical parts before it changes r, so that
// r does not change on an error.
func (s sigV4) sign(r *http.Request, payloadHash string) (sigV4Parts, error) {
	if !validSigV4Hash(payloadHash) {
		return sigV4Parts{}, errSigV4PayloadHash
	}
	if r.URL.Opaque != "" || r.URL.Path == "*" {
		return sigV4Parts{}, errSigV4URL
	}
	wirePath, err := sigV4WirePath(r.URL.EscapedPath())
	if err != nil {
		return sigV4Parts{}, err
	}
	decodedPath, err := url.PathUnescape(wirePath)
	if err != nil {
		return sigV4Parts{}, errSigV4Path
	}
	query, err := sigV4CanonicalQuery(r.URL.RawQuery)
	if err != nil {
		return sigV4Parts{}, err
	}
	contentType, hasContentType, err := sigV4ContentType(r.Header)
	if err != nil {
		return sigV4Parts{}, err
	}
	// A host name has at most 253 characters, and a port adds at most 6.
	host := s.host
	if host == "" {
		host = sigV4WireHost(r)
	}
	if !validVisibleASCII(host, 1, 260) {
		return sigV4Parts{}, errSigV4HostHeader
	}

	amzDate := s.now.UTC().Format(sigV4TimeFormat)
	scope := amzDate[:8] + "/" + s.region + "/" + s.service + "/" + sigV4Terminator

	var headers strings.Builder
	var signed []string
	if hasContentType {
		headers.WriteString("content-type:" + contentType + "\n")
		signed = append(signed, "content-type")
	}
	headers.WriteString("host:" + host + "\n")
	headers.WriteString("x-amz-date:" + amzDate + "\n")
	signed = append(signed, "host", "x-amz-date")
	if s.cred.SessionToken != "" {
		headers.WriteString("x-amz-security-token:" + s.cred.SessionToken + "\n")
		signed = append(signed, "x-amz-security-token")
	}
	signedHeaders := strings.Join(signed, ";")

	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	var p sigV4Parts
	p.canonicalRequest = method + "\n" +
		sigV4CanonicalPath(wirePath) + "\n" +
		query + "\n" +
		headers.String() + "\n" +
		signedHeaders + "\n" +
		payloadHash
	crHash := sha256.Sum256([]byte(p.canonicalRequest))
	p.stringToSign = sigV4Algorithm + "\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(crHash[:])
	key := sigV4SigningKey(s.cred.SecretAccessKey, amzDate[:8], s.region, s.service)
	p.signature = hex.EncodeToString(hmacSHA256(key, p.stringToSign))

	// Change r to the form that the signature covers.
	r.Host = host
	r.URL.Path = decodedPath
	r.URL.RawPath = wirePath
	r.URL.RawQuery = query
	r.URL.ForceQuery = false
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	deleteHeaderFold(r.Header, "Content-Type")
	if hasContentType {
		r.Header.Set("Content-Type", contentType)
	}
	for _, k := range sigV4Removed {
		deleteHeaderFold(r.Header, k)
	}
	r.Header.Set("X-Amz-Date", amzDate)
	if s.cred.SessionToken != "" {
		r.Header.Set("X-Amz-Security-Token", s.cred.SessionToken)
	}
	r.Header.Set("Authorization", sigV4Algorithm+" Credential="+s.cred.AccessKeyID+"/"+scope+
		", SignedHeaders="+signedHeaders+", Signature="+p.signature)
	return p, nil
}

// bedrockRegion returns the region of a Bedrock runtime host:
// bedrock-runtime.<region>.amazonaws.com or
// bedrock-runtime-fips.<region>.amazonaws.com. host can have a port and a
// trailing dot. Case does not matter.
func bedrockRegion(host string) (string, error) {
	rest, ok := strings.CutSuffix(sigV4HostName(host), ".amazonaws.com")
	if !ok {
		return "", errSigV4Host
	}
	region, ok := strings.CutPrefix(rest, "bedrock-runtime.")
	if !ok {
		region, ok = strings.CutPrefix(rest, "bedrock-runtime-fips.")
	}
	if !ok || !validAWSRegion(region) {
		return "", errSigV4Host
	}
	return region, nil
}

// validAWSRegion tells if s has the form of an AWS region name, for
// example us-east-1 or us-gov-west-1: two to four letters, one or more
// words of letters, and a number of one or two digits, with "-" between
// them.
func validAWSRegion(s string) bool {
	if len(s) > 32 {
		return false
	}
	parts := strings.Split(s, "-")
	if len(parts) < 3 {
		return false
	}
	letters := func(p string, min, max int) bool {
		if len(p) < min || len(p) > max {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < 'a' || p[i] > 'z' {
				return false
			}
		}
		return true
	}
	if !letters(parts[0], 2, 4) {
		return false
	}
	for _, p := range parts[1 : len(parts)-1] {
		if !letters(p, 1, 16) {
			return false
		}
	}
	last := parts[len(parts)-1]
	if len(last) < 1 || len(last) > 2 {
		return false
	}
	for i := 0; i < len(last); i++ {
		if last[i] < '0' || last[i] > '9' {
			return false
		}
	}
	return true
}

// sigV4WireHost returns the Host header that the transport sends for r.
func sigV4WireHost(r *http.Request) string {
	if r.Host != "" {
		return r.Host
	}
	if r.URL != nil {
		return r.URL.Host
	}
	return ""
}

// sigV4SameHost tells if the Host header wire names the host of the
// connection. wire must be the name, or the name and a port. Case and a
// trailing dot do not matter.
func sigV4SameHost(wire, host string) bool {
	name, port, hasPort := strings.Cut(wire, ":")
	if hasPort {
		if len(port) < 1 || len(port) > 5 {
			return false
		}
		for i := 0; i < len(port); i++ {
			if port[i] < '0' || port[i] > '9' {
				return false
			}
		}
	}
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	return name != "" && name == sigV4HostName(host)
}

// sigV4CanonicalHost returns the Host header that the signer sends for the
// connection host: the host name in lower case with no trailing dot, and
// the port only when it is not the default port of the scheme (443 for
// HTTPS, 80 for HTTP). The AWS SDKs send the Host header in this form.
func sigV4CanonicalHost(host, scheme string) string {
	name := sigV4HostName(host)
	_, port := splitRequestHost(host)
	def := uint16(443)
	if strings.EqualFold(scheme, "http") {
		def = 80
	}
	if port == 0 || port == def {
		return name
	}
	return name + ":" + strconv.Itoa(int(port))
}

// sigV4HostName returns the host name of host with no port, in lower case,
// with no trailing dot.
func sigV4HostName(host string) string {
	h, _ := splitRequestHost(host)
	return normalizeHost(h)
}

// sigV4WirePath returns the path that the signer sends: each segment of
// the escaped path, decoded and escaped again in the strict form of
// SigV4. A "/" stays a separator, and an escaped "/" (%2F) stays escaped.
// An empty path becomes "/".
func sigV4WirePath(escaped string) (string, error) {
	if escaped == "" {
		return "/", nil
	}
	if escaped[0] != '/' {
		return "", errSigV4URL
	}
	segs := strings.Split(escaped, "/")
	for i, seg := range segs {
		d, err := url.PathUnescape(seg)
		if err != nil {
			return "", errSigV4Path
		}
		segs[i] = sigV4Escape(d)
	}
	return strings.Join(segs, "/"), nil
}

// sigV4CanonicalPath returns the canonical URI for the escaped path p. It
// removes empty, "." and ".." segments as RFC 3986 tells, and escapes
// each segment again. It keeps a "/" at the start, and a "/" at the end
// when segments stay.
func sigV4CanonicalPath(p string) string {
	if p == "" {
		return "/"
	}
	var out []string
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", ".":
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, sigV4Escape(seg))
		}
	}
	var b strings.Builder
	if p[0] == '/' {
		b.WriteByte('/')
	}
	b.WriteString(strings.Join(out, "/"))
	if len(out) > 0 && p[len(p)-1] == '/' {
		b.WriteByte('/')
	}
	if b.Len() == 0 {
		return "/"
	}
	return b.String()
}

// sigV4CanonicalQuery returns the canonical query string for the raw
// query. It decodes each name and value (a "+" is a space, as in form
// encoding), removes the parameters of query authentication and empty
// parts, escapes the names and values in the strict form of SigV4, and
// sorts them by name, then by value. The signer sends this text as the
// query, so the server reads what was signed.
func sigV4CanonicalQuery(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	type pair struct{ k, v string }
	var pairs []pair
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		dk, err := url.QueryUnescape(k)
		if err != nil {
			return "", errSigV4Query
		}
		dv, err := url.QueryUnescape(v)
		if err != nil {
			return "", errSigV4Query
		}
		if sigV4IsQueryAuth(dk) {
			continue
		}
		pairs = append(pairs, pair{sigV4Escape(dk), sigV4Escape(dv)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String(), nil
}

func sigV4IsQueryAuth(name string) bool {
	for _, a := range sigV4QueryAuth {
		if strings.EqualFold(name, a) {
			return true
		}
	}
	return false
}

// sigV4ContentType returns the canonical value of the Content-Type
// headers: each value with no white space at the ends and single spaces
// inside, joined with ",". ok is false when the request has no value. A
// value with a control character other than a tab, or with a byte that is
// not ASCII, is an error. The check reads the value before the spaces
// change, so that no Unicode space goes away without an error.
func sigV4ContentType(h http.Header) (value string, ok bool, err error) {
	var keys []string
	for k := range h {
		if strings.EqualFold(k, "Content-Type") {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "", false, nil
	}
	sort.Strings(keys)
	var vals []string
	for _, k := range keys {
		for _, v := range h[k] {
			for i := 0; i < len(v); i++ {
				if (v[i] < ' ' && v[i] != '\t') || v[i] > '~' {
					return "", false, errSigV4ContentType
				}
			}
			vals = append(vals, strings.Join(strings.Fields(v), " "))
		}
	}
	value = strings.Join(vals, ",")
	return value, value != "", nil
}

// deleteHeaderFold removes the header name in all its cases.
func deleteHeaderFold(h http.Header, name string) {
	for k := range h {
		if strings.EqualFold(k, name) {
			delete(h, k)
		}
	}
}

// sigV4Escape escapes s for SigV4: each byte other than A-Z, a-z, 0-9,
// "-", "_", "." and "~" becomes %XX with upper-case hexadecimal digits.
func sigV4Escape(s string) string {
	const hexDigits = "0123456789ABCDEF"
	n := 0
	for i := 0; i < len(s); i++ {
		if !sigV4Unreserved(s[i]) {
			n++
		}
	}
	if n == 0 {
		return s
	}
	b := make([]byte, 0, len(s)+2*n)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if sigV4Unreserved(c) {
			b = append(b, c)
			continue
		}
		b = append(b, '%', hexDigits[c>>4], hexDigits[c&15])
	}
	return string(b)
}

func sigV4Unreserved(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '-' || c == '_' || c == '.' || c == '~'
}

// validSigV4Hash tells if s is a SHA-256 hash in lower-case hexadecimal.
func validSigV4Hash(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'f') {
			return false
		}
	}
	return true
}

// sigV4SigningKey derives the signing key for one day, region and
// service.
func sigV4SigningKey(secret, date, region, service string) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), date)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	return hmacSHA256(k, sigV4Terminator)
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = io.WriteString(m, data)
	return m.Sum(nil)
}
