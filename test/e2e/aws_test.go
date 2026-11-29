//go:build e2e

package e2e

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// bedrockHost is the Bedrock runtime host of FakeNet.
const bedrockHost = "bedrock-runtime.us-east-1.amazonaws.com"

// The formats of the aws placeholders in the guest.
var (
	awsKeyIDPlaceholderRE  = regexp.MustCompile(`^AKIASANDPIT[A-Za-z0-9]{32}$`)
	awsSecretPlaceholderRE = regexp.MustCompile(`^sandpit-aws-[A-Za-z0-9]{32}$`)
	sigV4AuthRE            = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/([a-z0-9-]+)/([a-z0-9-]+)/aws4_request, SignedHeaders=([a-z0-9;-]+), Signature=([0-9a-f]{64})$`)
)

// fakeAWSKey is a test AWS key: not a real key.
type fakeAWSKey struct{ id, secret, token string }

func newFakeAWSKey() fakeAWSKey {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fakeAWSKey{
		id:     "AKIAE2E" + strings.ToUpper(hex.EncodeToString(b[:])),
		secret: fakeSecret("e2eSecret/"),
		token:  fakeSecret("IQoJe2eToken+"),
	}
}

func (k fakeAWSKey) json() string {
	b, _ := json.Marshal(map[string]any{"Version": 1, "AccessKeyId": k.id, "SecretAccessKey": k.secret, "SessionToken": k.token})
	return string(b)
}

func (k fakeAWSKey) parts() []string { return []string{k.id, k.secret, k.token} }

// sigV4Escape escapes s as SigV4 does: each byte other than A-Z, a-z,
// 0-9, "-", "_", ".", "~" (and "/" with keepSlash) becomes %XX.
func sigV4Escape(s string, keepSlash bool) string {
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

// checkSigV4 recomputes the SigV4 signature of a request that FakeNet got,
// with the real secret key, as Amazon Bedrock does. It checks the
// credential scope: the key ID, the date, the region and the service. The
// error never has the secret key.
func checkSigV4(r SeenRequest, keyID, secret, region string) error {
	auths := r.Header.Values("Authorization")
	if len(auths) != 1 {
		return fmt.Errorf("the request has %d Authorization headers", len(auths))
	}
	m := sigV4AuthRE.FindStringSubmatch(auths[0])
	if m == nil {
		return fmt.Errorf("the Authorization header is not a SigV4 header")
	}
	id, date, gotRegion, service, signedHeaders, signature := m[1], m[2], m[3], m[4], m[5], m[6]
	if id != keyID {
		return fmt.Errorf("the credential has a key ID of %d characters, not the real key ID", len(id))
	}
	if gotRegion != region || service != "bedrock" {
		return fmt.Errorf("the credential scope is %s/%s, want %s/bedrock", gotRegion, service, region)
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if !strings.HasPrefix(amzDate, date) || len(amzDate) != len("20060102T150405Z") {
		return fmt.Errorf("X-Amz-Date %q does not match the credential date %s", amzDate, date)
	}

	rawPath, rawQuery, _ := strings.Cut(r.Path, "?")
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
	canonical := r.Method + "\n" + sigV4Escape(rawPath, true) + "\n" + rawQuery + "\n" +
		hdrs.String() + "\n" + signedHeaders + "\n" + r.BodySHA256
	crSum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + date + "/" + region + "/bedrock/aws4_request\n" + hex.EncodeToString(crSum[:])
	mac := func(key []byte, s string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(s))
		return h.Sum(nil)
	}
	key := mac(mac(mac(mac([]byte("AWS4"+secret), date), region), "bedrock"), "aws4_request")
	if got := hex.EncodeToString(mac(key, toSign)); got != signature {
		return fmt.Errorf("the signature does not verify; the server computes this canonical request:\n%s", canonical)
	}
	return nil
}

// TestAWSSigV4 checks the aws service against a fake Bedrock runtime host
// (see FakeNet): the guest gets only placeholders, the gateway signs each
// request again with the real key, the server can verify the signature,
// the answers have no part of the key, and the gateway refuses the bodies
// that it cannot sign.
func TestAWSSigV4(t *testing.T) {
	d, f := netDaemon(t, nil)
	key := newFakeAWSKey()

	// The daemon refuses a value that is not a complete key.
	if r := d.RunWith(t, RunOptions{Stdin: strings.NewReader(key.id + "\n")}, "secret", "set", "aws", "--value-stdin"); r.Code == 0 ||
		!strings.Contains(r.Stderr, "credential_process") || strings.Contains(r.Stdout+r.Stderr, key.id) {
		t.Errorf("secret set aws with only a key ID: exit code %d\n%s", r.Code, r.Stderr)
	}
	d.setSecret(t, "aws", key.json())
	if ls := d.MustRun(t, "--format", "json", "secret", "ls").Stdout; !strings.Contains(ls, `"aws"`) {
		t.Errorf("secret ls does not show aws:\n%s", ls)
	}

	ws := NewWorkspace(t)
	name := UniqueName("claude")
	d.Create(t, "claude", ws, "--name", name)

	// The guest has two placeholders and no session token.
	vars := strings.Fields(d.Sh(t, name, `printf '%s %s' "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY"`))
	if len(vars) != 2 || !awsKeyIDPlaceholderRE.MatchString(vars[0]) || !awsSecretPlaceholderRE.MatchString(vars[1]) {
		t.Fatalf("AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY in the guest: %q, want AKIASANDPIT<32> and sandpit-aws-<32>", vars)
	}
	phID, phSecret := vars[0], vars[1]
	env := d.Sh(t, name, "env")
	if strings.Contains(env, "AWS_SESSION_TOKEN") {
		t.Error("the guest has AWS_SESSION_TOKEN")
	}
	for _, p := range key.parts() {
		if strings.Contains(env, p) {
			t.Fatal("the environment of the guest has a part of the real key")
		}
	}

	// call sends a request that an AWS SDK in the guest could send: it
	// has a signature that the guest made with the placeholders.
	guestAuth := "Authorization: AWS4-HMAC-SHA256 Credential=$AWS_ACCESS_KEY_ID/20240101/us-east-1/bedrock/aws4_request, SignedHeaders=host;x-amz-date, Signature=0000"
	call := func(t *testing.T, fe fetch, body string) SeenRequest {
		t.Helper()
		before := len(f.RequestsTo(bedrockHost))
		fe.Headers = append([]string{guestAuth, "X-Amz-Date: 20240101T000000Z", "X-Amz-Security-Token: $AWS_SECRET_ACCESS_KEY"}, fe.Headers...)
		g := d.wantStatus(t, name, fe, http.StatusOK)
		out := g.Res.Stdout + g.Res.Stderr
		for _, p := range key.parts() {
			if strings.Contains(out, p) {
				t.Errorf("the guest got a part of the real key in the answer")
			}
		}
		e, err := f.ParseEcho(g.Body)
		if err != nil {
			t.Fatal(err)
		}
		// The server sends the auth headers back. The gateway writes the
		// placeholder in place of the key ID, and [redacted] in place of
		// the session token.
		if !strings.Contains(strings.Join(e.Headers["Authorization"], ","), "Credential="+phID+"/") {
			t.Error("the echo of the Authorization header does not have the key ID placeholder")
		}
		if got := strings.Join(e.Headers["X-Amz-Security-Token"], ","); got != "[redacted]" {
			t.Errorf("the echo of X-Amz-Security-Token has %d characters, want [redacted]", len(got))
		}
		reqs := f.RequestsTo(bedrockHost)
		if len(reqs) != before+1 {
			t.Fatalf("the server got %d new requests, want 1", len(reqs)-before)
		}
		req := reqs[len(reqs)-1]
		if err := checkSigV4(req, key.id, key.secret, "us-east-1"); err != nil {
			t.Error(err)
		}
		if got := req.Header.Get("X-Amz-Security-Token"); got != key.token {
			t.Errorf("X-Amz-Security-Token at the server has %d characters, want the real token", len(got))
		}
		if req.BodySHA256 != sha256Hex([]byte(body)) {
			t.Errorf("the server got a body of %d bytes that is not the body of the guest", req.BodySize)
		}
		all := headerValues(req.Header) + req.Path + req.Body
		if strings.Contains(all, phID) || strings.Contains(all, phSecret) {
			t.Error("the server got a placeholder")
		}
		if strings.Contains(all, key.secret) {
			t.Error("the server got the secret key")
		}
		return req
	}

	t.Run("signed", func(t *testing.T) {
		// The transparent path: a POST with a model ID that has ":". The
		// shell script of fetch cannot quote a double quote, so the body
		// has none.
		body := `{max_tokens: 1, prompt: hello}`
		req := call(t, fetch{
			URL:      "https://" + bedrockHost + "/model/vendor.test-e2e-v1:0/invoke",
			Direct:   true,
			Headers:  []string{"Content-Type: application/json"},
			PostData: body,
		}, body)
		if req.Method != "POST" || !strings.HasPrefix(req.Path, "/model/vendor.test-e2e-v1%3A0/invoke") {
			t.Errorf("the server got %s %s", req.Method, req.Path)
		}
		// The forward proxy, with a query.
		req = call(t, fetch{URL: "https://" + bedrockHost + "/async-invoke?maxResults=2&statusEquals=Completed"}, "")
		if req.Method != "GET" || req.Query.Get("maxResults") != "2" {
			t.Errorf("the server got %s %s", req.Method, req.Path)
		}
		d.waitRecord(t, name, recordMatch{Host: bedrockHost, Decision: "allow", RuleID: "balanced:aws-bedrock", Path: "/async-invoke", Status: 200})
	})

	t.Run("refused bodies", func(t *testing.T) {
		before := len(f.RequestsTo(bedrockHost))
		// A body that is larger than 32 MiB. The request has only the
		// header, because the gateway answers before it reads the body.
		big := d.Raw(t, name, "gateway.sandpit.internal", proxyPort, httpRequest("POST", "https://"+bedrockHost+"/model/x/invoke", bedrockHost,
			"Content-Type: application/json", "Content-Length: "+strconv.Itoa(32<<20+1)))
		if !strings.HasPrefix(big, "HTTP/1.1 413 ") || !strings.Contains(big, "too large") {
			t.Errorf("a body of more than 32 MiB: want HTTP status 413; got:\n%s", big)
		}
		// Bidirectional streaming.
		stream := d.Raw(t, name, "gateway.sandpit.internal", proxyPort, httpRequest("POST", "https://"+bedrockHost+"/model/x/invoke-with-bidirectional-stream", bedrockHost,
			"Content-Type: application/vnd.amazon.eventstream", "Content-Length: 0"))
		if !strings.HasPrefix(stream, "HTTP/1.1 501 ") || !strings.Contains(stream, "bidirectional streaming is not supported") {
			t.Errorf("an event stream body: want HTTP status 501; got:\n%s", stream)
		}
		if n := len(f.RequestsTo(bedrockHost)) - before; n != 0 {
			t.Errorf("the server got %d refused requests", n)
		}
	})

	t.Run("misuse", func(t *testing.T) {
		// The placeholders and the key do not go to another host.
		d.addRule(t, "allow", "network", "example.com", "--sandbox", name)
		for _, h := range []string{"Authorization: Bearer $AWS_ACCESS_KEY_ID", "X-Key: $AWS_SECRET_ACCESS_KEY"} {
			if g := d.Get(t, name, fetch{URL: "https://example.com/aws", Headers: []string{h}}); g.Status != http.StatusForbidden {
				t.Errorf("an aws placeholder to example.com: want HTTP status 403: %s", g)
			}
		}
		for _, r := range f.RequestsTo("example.com") {
			if all := headerValues(r.Header) + r.Path + r.Body; strings.Contains(all, phID) || strings.Contains(all, phSecret) {
				t.Error("example.com got an aws placeholder")
			}
		}
	})

	t.Run("no secret in logs", func(t *testing.T) {
		check := func(what, s string) {
			t.Helper()
			for i, p := range key.parts() {
				if strings.Contains(s, p) {
					t.Errorf("%s has part %d of the real key", what, i+1)
				}
			}
		}
		check("the daemon log", readFile(t, d.LogPath))
		check("the audit log", readFile(t, d.Paths.AuditLog()))
		check("policy log --format json", d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout)
		check("sandpit inspect", d.MustRun(t, "--format", "json", "inspect", name).Stdout)
		skip := map[string]bool{
			"secrets.json": true, "upper": true, "work": true, "docker": true, "shadow": true,
			"rootfs": true, "templates": true,
		}
		roots := []string{d.Paths.StateDir, d.Paths.DataDir, d.Paths.RuntimeDir, d.Paths.ConfigDir}
		if hits := filesWith(roots, skip, key.parts()...); len(hits) > 0 {
			t.Errorf("these files of the daemon have a part of the real key: %v", hits)
		}
	})
}
