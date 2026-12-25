package credentials

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Parts of the test aws key. They are long enough for minRealLen.
const (
	awsKeyID  = "AKIAREALREALREAL1234"
	awsSecret = "realSECRETrealSECRETrealSECRET/realSECR"
	awsToken  = "IQoJREALSESSIONTOKENREALSESSIONTOKEN+/="
	awsHost   = "bedrock-runtime.us-east-1.amazonaws.com"
	awsDest   = awsHost + ":443"
)

// awsValue returns the stored form of the test key.
func awsValue(t testing.TB, token string) string {
	t.Helper()
	b, err := EncodeAWSSecret(AWSSecret{AccessKeyID: awsKeyID, SecretAccessKey: awsSecret, SessionToken: token})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// awsSandbox returns a sandbox with the anthropic and aws bindings, and a
// store with the test key and an anthropic key.
func awsSandbox(t *testing.T, token string) (*Sandbox, secrets.Store) {
	t.Helper()
	sb, err := NewSandbox("my-sandbox", []string{"anthropic", "aws"})
	if err != nil {
		t.Fatal(err)
	}
	return sb, newTestStore(t, map[string]string{"anthropic": realAnthropic, "aws": awsValue(t, token)})
}

func awsBinding(t testing.TB, sb *Sandbox) Binding {
	t.Helper()
	for _, b := range sb.Bindings {
		if b.Service == "aws" {
			return b
		}
	}
	t.Fatal("no aws binding")
	return Binding{}
}

// bedrockRequest is a request of an AWS SDK in the guest: it is signed
// with the placeholders.
func bedrockRequest(t testing.TB, ctx context.Context, b Binding, body string) *http.Request {
	t.Helper()
	req := guestRequest(t, "POST", "/model/vendor.test-x-v1:0/invoke", [][2]string{
		{"Host", awsHost},
		{"Content-Type", "application/json"},
		{"X-Amz-Date", "20240115T103000Z"},
		{"X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD"},
		{"Authorization", "AWS4-HMAC-SHA256 Credential=" + b.Vars["AWS_ACCESS_KEY_ID"] + "/20240115/us-east-1/bedrock/aws4_request, SignedHeaders=host;x-amz-date, Signature=00"},
	}, body, awsDest)
	return req.WithContext(ctx)
}

// wire returns the request as the transport writes it.
func wire(t testing.TB, r *http.Request) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := r.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var awsAuthRE = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=` + awsKeyID + `/\d{8}/us-east-1/bedrock/aws4_request, SignedHeaders=content-type;host;x-amz-date;x-amz-security-token, Signature=[0-9a-f]{64}$`)

func TestAWSBinding(t *testing.T) {
	sb, store := awsSandbox(t, awsToken)
	b := awsBinding(t, sb)
	id, key := b.Vars["AWS_ACCESS_KEY_ID"], b.Vars["AWS_SECRET_ACCESS_KEY"]
	if !regexp.MustCompile(`^AKIASANDPIT[A-Za-z0-9]{32}$`).MatchString(id) {
		t.Errorf("AWS_ACCESS_KEY_ID placeholder %q", id)
	}
	if !regexp.MustCompile(`^sandpit-aws-[A-Za-z0-9]{32}$`).MatchString(key) {
		t.Errorf("AWS_SECRET_ACCESS_KEY placeholder %q", key)
	}
	if b.Placeholder != id {
		t.Errorf("Placeholder %q, want the placeholder of the access key ID", b.Placeholder)
	}
	env := sb.Env(store)
	if env["AWS_ACCESS_KEY_ID"] != id || env["AWS_SECRET_ACCESS_KEY"] != key {
		t.Errorf("Env = %v", env)
	}
	if _, ok := env["AWS_SESSION_TOKEN"]; ok {
		t.Error("the guest gets AWS_SESSION_TOKEN")
	}
	for _, v := range env {
		if strings.Contains(v, awsKeyID) || strings.Contains(v, awsSecret) || strings.Contains(v, awsToken) {
			t.Error("the guest environment has a part of the real key")
		}
	}
	if got := sb.Services(store); !slices.Equal(got, []string{"anthropic", "aws"}) {
		t.Errorf("Services = %v", got)
	}
	// Each sandbox gets other placeholders.
	other, _ := awsSandbox(t, "")
	if ob := awsBinding(t, other); ob.Vars["AWS_ACCESS_KEY_ID"] == id || ob.Vars["AWS_SECRET_ACCESS_KEY"] == key {
		t.Error("two sandboxes have the same aws placeholders")
	}

	inj := NewInjector(store)
	for host, want := range map[string]bool{
		awsHost: true,
		"bedrock-runtime-fips.us-gov-west-1.amazonaws.com": true,
		// The control plane is not bound: the signer signs only for the
		// runtime hosts.
		"bedrock.us-east-1.amazonaws.com": false,
		"bedrock-runtime.amazonaws.com":   false,
	} {
		if got := inj.Bound(sb, host); got != want {
			t.Errorf("Bound(%s) = %v, want %v", host, got, want)
		}
	}
}

func TestAWSPrepareSigns(t *testing.T) {
	for _, token := range []string{awsToken, ""} {
		sb, store := awsSandbox(t, token)
		b := awsBinding(t, sb)
		inj := NewInjector(store)
		ctx, cancel := context.WithCancel(context.Background())
		req := bedrockRequest(t, ctx, b, `{"prompt":"hi"}`)
		m, err := inj.Prepare(req, sb, awsDest, true)
		if err != nil || m != nil {
			t.Fatalf("Prepare: misuse %v, err %v", m, err)
		}
		w := wire(t, req)
		if err := verifySigV4Wire(w, awsSecret); err != nil {
			t.Error(err)
		}
		auth := req.Header.Get("Authorization")
		if token != "" && !awsAuthRE.MatchString(auth) {
			t.Errorf("Authorization %q", auth)
		}
		if token == "" && !strings.Contains(auth, "SignedHeaders=content-type;host;x-amz-date, ") {
			t.Errorf("Authorization with no token %q", auth)
		}
		if got := req.Header.Get("X-Amz-Security-Token"); got != token {
			t.Errorf("X-Amz-Security-Token has %d characters, want %d", len(got), len(token))
		}
		if req.Header.Get("X-Amz-Content-Sha256") != "" {
			t.Error("the guest header X-Amz-Content-Sha256 is still there")
		}
		for _, p := range b.placeholders() {
			if bytes.Contains(w, []byte(p)) {
				t.Errorf("the signed request has the placeholder %s", p)
			}
		}
		if bytes.Contains(w, []byte(awsSecret)) {
			t.Error("the signed request has the secret key")
		}
		// The body holds room in the limit of the sandbox until the
		// request ends.
		if n := inj.budget.inUse(sb.Name); n != int64(len(`{"prompt":"hi"}`)) {
			t.Errorf("%d bytes in use, want the size of the body", n)
		}
		cancel()
		waitBudget(t, inj, sb.Name, 0)
	}
}

func waitBudget(t *testing.T, inj *Injector, sandbox string, want int64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for inj.budget.inUse(sandbox) != want {
		if time.Now().After(deadline) {
			t.Fatalf("%d bytes in use, want %d", inj.budget.inUse(sandbox), want)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestAWSPrepareOrder checks that the signer runs last: after the
// injection of other owners and after the misuse wrapper of the body.
func TestAWSPrepareOrder(t *testing.T) {
	sb, store := awsSandbox(t, awsToken)
	b := awsBinding(t, sb)
	inj := NewInjector(store)
	other := placeholder(sb, "anthropic")

	// A placeholder of another binding in the body: the signer reads the
	// body through the misuse check.
	req := bedrockRequest(t, context.Background(), b, `{"k":"`+other+`"}`)
	m, err := inj.Prepare(req, sb, awsDest, true)
	if err != nil || m == nil || m.Service != "anthropic" || m.Where != "body" || m.Real {
		t.Fatalf("Prepare: misuse %+v, err %v", m, err)
	}
	if n := inj.budget.inUse(sb.Name); n != 0 {
		t.Errorf("%d bytes in use after a misuse", n)
	}
	// The real value of another binding in the body.
	req = bedrockRequest(t, context.Background(), b, `{"k":"`+realAnthropic+`"}`)
	if m, err := inj.Prepare(req, sb, awsDest, true); err != nil || m == nil || !m.Real {
		t.Fatalf("Prepare with a real value: misuse %+v, err %v", m, err)
	}
	// In a header.
	req = bedrockRequest(t, context.Background(), b, `{}`)
	req.Header.Set("X-Leak", other)
	if m, err := inj.Prepare(req, sb, awsDest, true); err != nil || m == nil || m.Where != "header" {
		t.Fatalf("Prepare with a header: misuse %+v, err %v", m, err)
	}

	// The aws placeholders and parts are misuse at other hosts.
	for name, s := range map[string]string{
		"key ID placeholder":     b.Vars["AWS_ACCESS_KEY_ID"],
		"secret key placeholder": b.Vars["AWS_SECRET_ACCESS_KEY"],
		"key ID":                 awsKeyID,
		"secret key":             awsSecret,
		"session token":          awsToken,
	} {
		for _, host := range []string{"api.anthropic.com", "bedrock.us-east-1.amazonaws.com"} {
			r := guestRequest(t, "GET", "/x", [][2]string{{"Host", host}, {"X-Leak", s}}, "", host+":443")
			m, err := inj.Prepare(r, sb, host+":443", true)
			if err != nil || m == nil || m.Service != "aws" || m.Real != !strings.Contains(name, "placeholder") {
				t.Errorf("%s to %s: misuse %+v, err %v", name, host, m, err)
			}
			if m != nil && strings.Contains(m.Error(), s) {
				t.Errorf("%s: the misuse error has the value", name)
			}
		}
		r := guestRequest(t, "POST", "/x", [][2]string{{"Host", "api.anthropic.com"}}, `{"k":"`+s+`"}`, "api.anthropic.com:443")
		if m, err := inj.Prepare(r, sb, "api.anthropic.com:443", true); err != nil || m != nil {
			t.Fatalf("Prepare: misuse %v, err %v", m, err)
		}
		if _, err := io.ReadAll(r.Body); !errors.Is(err, ErrMisuse) {
			t.Errorf("%s in a body to another host: err %v", name, err)
		}
	}
}

func TestAWSScrubAndRedact(t *testing.T) {
	sb, store := awsSandbox(t, awsToken)
	b := awsBinding(t, sb)
	inj := NewInjector(store)
	vals, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	text := "id=" + awsKeyID + " key=" + awsSecret + " token=" + awsToken
	resp := &http.Response{
		StatusCode: 403, ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"X-Echo": {text}},
		Body:   io.NopCloser(strings.NewReader(text)),
	}
	vals.ScrubResponse(resp)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	want := "id=" + b.Vars["AWS_ACCESS_KEY_ID"] + " key=" + b.Vars["AWS_SECRET_ACCESS_KEY"] + " token=" + Redacted
	if string(body) != want || resp.Header.Get("X-Echo") != want {
		t.Errorf("scrubbed body %q, header %q, want %q", body, resp.Header.Get("X-Echo"), want)
	}
	for _, s := range []string{awsKeyID, awsSecret, awsToken, b.Vars["AWS_ACCESS_KEY_ID"], b.Vars["AWS_SECRET_ACCESS_KEY"]} {
		if got := vals.Redact("x " + s + " y"); got != "x "+Redacted+" y" {
			t.Errorf("Redact = %q", got)
		}
	}
}

func TestAWSBodyLimits(t *testing.T) {
	sb, store := awsSandbox(t, awsToken)
	b := awsBinding(t, sb)
	inj := NewInjector(store)

	status := func(err error) int {
		var re *RequestError
		if !errors.As(err, &re) {
			return 0
		}
		return re.StatusCode
	}

	// One body larger than 32 MiB, with a known length and with no known
	// length.
	big := strings.Repeat("a", maxSigV4Body+1)
	req := bedrockRequest(t, context.Background(), b, big)
	if _, err := inj.Prepare(req, sb, awsDest, true); status(err) != http.StatusRequestEntityTooLarge || !errors.Is(err, errSigV4BodyTooLarge) {
		t.Errorf("a body of more than 32 MiB: err %v", err)
	}
	req = bedrockRequest(t, context.Background(), b, "")
	req.Body, req.ContentLength = io.NopCloser(strings.NewReader(big)), -1
	if _, err := inj.Prepare(req, sb, awsDest, true); status(err) != http.StatusRequestEntityTooLarge || !errors.Is(err, errSigV4BodyTooLarge) {
		t.Errorf("a chunked body of more than 32 MiB: err %v", err)
	}
	if n := inj.budget.inUse(sb.Name); n != 0 {
		t.Errorf("%d bytes in use after the refusals", n)
	}

	// Four bodies of 32 MiB use all of the limit of the sandbox. The next
	// body gets 413 until a request ends.
	body := strings.Repeat("b", maxSigV4Body)
	var cancels []context.CancelFunc
	for range maxSandboxSigV4Body / maxSigV4Body {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		if m, err := inj.Prepare(bedrockRequest(t, ctx, b, body), sb, awsDest, true); err != nil || m != nil {
			t.Fatalf("Prepare: misuse %v, err %v", m, err)
		}
	}
	if n := inj.budget.inUse(sb.Name); n != maxSandboxSigV4Body {
		t.Fatalf("%d bytes in use, want %d", n, maxSandboxSigV4Body)
	}
	_, err := inj.Prepare(bedrockRequest(t, context.Background(), b, "x"), sb, awsDest, true)
	if status(err) != http.StatusRequestEntityTooLarge || !errors.Is(err, errSigV4BodyBudget) {
		t.Errorf("a body over the limit of the sandbox: err %v", err)
	}
	// A request with no body needs no room.
	get := guestRequest(t, "GET", "/async-invoke", [][2]string{{"Host", awsHost}}, "", awsDest)
	if m, err := inj.Prepare(get, sb, awsDest, true); err != nil || m != nil {
		t.Errorf("a GET with the limit in use: misuse %v, err %v", m, err)
	} else if err := verifySigV4Wire(wire(t, get), awsSecret); err != nil {
		t.Error(err)
	}
	// Another sandbox has its own limit.
	sb2, err := NewSandbox("other-sandbox", []string{"aws"})
	if err != nil {
		t.Fatal(err)
	}
	if m, err := inj.Prepare(bedrockRequest(t, context.Background(), awsBinding(t, sb2), "x"), sb2, awsDest, true); err != nil || m != nil {
		t.Errorf("another sandbox: misuse %v, err %v", m, err)
	}
	cancels[0]()
	waitBudget(t, inj, sb.Name, maxSandboxSigV4Body-maxSigV4Body)
	if m, err := inj.Prepare(bedrockRequest(t, context.Background(), b, "x"), sb, awsDest, true); err != nil || m != nil {
		t.Errorf("after the end of a request: misuse %v, err %v", m, err)
	}
	for _, c := range cancels {
		c()
	}
	// A request with a context that has no end gives the room back when
	// the transport closes the body.
	waitBudget(t, inj, sb.Name, 1)
	req = bedrockRequest(t, context.Background(), b, "xyz")
	if _, err := inj.Prepare(req, sb, awsDest, true); err != nil {
		t.Fatal(err)
	}
	waitBudget(t, inj, sb.Name, 4)
	if err := req.Body.Close(); err != nil {
		t.Fatal(err)
	}
	waitBudget(t, inj, sb.Name, 1)
}

func TestAWSRefusals(t *testing.T) {
	sb, store := awsSandbox(t, awsToken)
	b := awsBinding(t, sb)
	inj := NewInjector(store)

	// Bidirectional streaming.
	req := bedrockRequest(t, context.Background(), b, "event")
	req.Header.Set("Content-Type", "application/vnd.amazon.eventstream")
	_, err := inj.Prepare(req, sb, awsDest, true)
	var re *RequestError
	if !errors.As(err, &re) || re.StatusCode != http.StatusNotImplemented || !errors.Is(err, errSigV4EventStream) {
		t.Errorf("an event stream body: err %v", err)
	}
	// A Host header for another host.
	req = bedrockRequest(t, context.Background(), b, "{}")
	req.Host = "bedrock-runtime.eu-west-1.amazonaws.com"
	if _, err := inj.Prepare(req, sb, awsDest, true); !errors.As(err, &re) || re.StatusCode != http.StatusBadRequest || !errors.Is(err, errSigV4HostHeader) {
		t.Errorf("another Host header: err %v", err)
	}
	if n := inj.budget.inUse(sb.Name); n != 0 {
		// The proxy does not send a refused request, so its body gives
		// its room back at once, also with a context that has no end.
		t.Errorf("%d bytes in use after a refused request", n)
	}
	// Plain HTTP never gets a signature, and the placeholder of the
	// guest signature does not leave the sandbox.
	req = bedrockRequest(t, context.Background(), b, "{}")
	if m, err := inj.Prepare(req, sb, awsDest, false); err != nil || m == nil || m.Service != "aws" || strings.Contains(req.Header.Get("Authorization"), awsKeyID) {
		t.Errorf("plain HTTP: misuse %v, err %v", m, err)
	}
	req = guestRequest(t, "POST", "/model/x/invoke", [][2]string{{"Host", awsHost}}, "{}", awsDest)
	if m, err := inj.Prepare(req, sb, awsDest, false); err != nil || m != nil || req.Header.Get("Authorization") != "" {
		t.Errorf("plain HTTP with no placeholder: misuse %v, err %v", m, err)
	}

	// A stored value that is not valid, and a value that has expired.
	for name, tc := range map[string]struct {
		value string
		want  error
	}{
		"not valid": {"not a JSON key, but long", errSigV4Credentials},
		"expired":   {`{"Version":1,"AccessKeyId":"` + awsKeyID + `","SecretAccessKey":"` + awsSecret + `","Expiration":"2020-01-01T00:00:00Z"}`, errAWSSecretExpired},
	} {
		store := newTestStore(t, map[string]string{"aws": tc.value})
		inj := NewInjector(store)
		req := bedrockRequest(t, context.Background(), b, "{}")
		_, err := inj.Prepare(req, sb, awsDest, true)
		if !errors.Is(err, tc.want) || errors.As(err, &re) {
			t.Errorf("%s: err %v, want %v", name, err, tc.want)
		}
		if strings.Contains(err.Error(), awsSecret) || strings.Contains(err.Error(), "long") {
			t.Errorf("%s: the error quotes the value", name)
		}
		// The value is still a needle for other hosts.
		r := guestRequest(t, "GET", "/x", [][2]string{{"Host", "api.anthropic.com"}, {"X-Leak", tc.value}}, "", "api.anthropic.com:443")
		if m, err := inj.Prepare(r, sb, "api.anthropic.com:443", true); err != nil || m == nil || !m.Real {
			t.Errorf("%s: the value to another host: misuse %v, err %v", name, m, err)
		}
	}
}

// TestEnsureServices checks the bindings that a sandbox of an earlier
// version gets at start.
func TestEnsureServices(t *testing.T) {
	sb, err := NewSandbox("my-sandbox", []string{"anthropic", "github"})
	if err != nil {
		t.Fatal(err)
	}
	before := slices.Clone(sb.Bindings)
	if !sb.EnsureServices([]string{"anthropic", "aws", "nosuch", "github", "aws"}) {
		t.Fatal("EnsureServices added no binding")
	}
	if len(sb.Bindings) != 3 || !slices.EqualFunc(sb.Bindings[:2], before, func(a, b Binding) bool {
		return a.Service == b.Service && a.Placeholder == b.Placeholder
	}) {
		t.Fatalf("bindings %+v, want the bindings of before and aws", sb.Bindings)
	}
	aws := sb.Bindings[2]
	if aws.Service != "aws" || len(aws.Vars) != 2 || aws.Placeholder != aws.Vars["AWS_ACCESS_KEY_ID"] {
		t.Errorf("aws binding %+v", aws)
	}
	if sb.EnsureServices([]string{"anthropic", "aws", "github"}) {
		t.Error("EnsureServices added a binding again")
	}
	if b := sb.Bindings[2]; b.Placeholder != aws.Placeholder || b.Vars["AWS_SECRET_ACCESS_KEY"] != aws.Vars["AWS_SECRET_ACCESS_KEY"] {
		t.Error("EnsureServices changed a placeholder")
	}
	var nilSB *Sandbox
	if nilSB.EnsureServices([]string{"aws"}) {
		t.Error("a nil sandbox got a binding")
	}
}

// TestPhase1BindingsUnchanged checks that the services of phase 1 keep the
// bindings of phase 1: one placeholder for all variables, no Vars, the
// same JSON in the state file, and one secret part.
func TestPhase1BindingsUnchanged(t *testing.T) {
	sb := newTestSandbox(t)
	store := newTestStore(t, map[string]string{"github": realGitHub, "google": realGoogle})
	env := sb.Env(store)
	for _, b := range sb.Bindings {
		if b.Vars != nil {
			t.Errorf("%s: Vars %v", b.Service, b.Vars)
		}
		j, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"service":"` + b.Service + `","placeholder":"` + b.Placeholder + `"}`; string(j) != want {
			t.Errorf("%s: JSON %s, want %s", b.Service, j, want)
		}
		if b.Service != "github" && b.Service != "google" {
			continue
		}
		svc, _ := LookupService(b.Service)
		for _, v := range svc.EnvVars {
			if env[v] != b.Placeholder {
				t.Errorf("%s: %s = %q, want the placeholder of the binding", b.Service, v, env[v])
			}
		}
	}
	// A binding of a state file of phase 1 has no Vars.
	var old Binding
	if err := json.Unmarshal([]byte(`{"service":"github","placeholder":"ghp_sandpitOLD"}`), &old); err != nil || old.Vars != nil || old.varPlaceholder("GH_TOKEN") != "ghp_sandpitOLD" {
		t.Errorf("phase 1 binding %+v, err %v", old, err)
	}
	vals, err := NewInjector(store).Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vals.vals {
		if v.real == nil {
			continue
		}
		if len(v.parts) != 1 || v.parts[0].real != string(v.real) || v.parts[0].placeholder != v.b.Placeholder {
			t.Errorf("%s: parts %d", v.b.Service, len(v.parts))
		}
	}
}

// FuzzPrepareAWS sends requests that a guest can make to a Bedrock host
// through Prepare with an aws binding. A request that Prepare accepts must
// verify on the wire with the real key, and must have no placeholder and
// no secret key. An error must not quote a part of the key.
func FuzzPrepareAWS(f *testing.F) {
	f.Add("POST", "/model/x.y-v1:0/invoke", "application/json", "", []byte(`{"a":1}`))
	f.Add("POST", "/model/arn:aws:bedrock:us-east-1:1:inference-profile%2Fus.x-v2:0/converse-stream", "application/json; charset=utf-8", "X-Amz-Security-Token", []byte("{}"))
	f.Add("GET", "/async-invoke?maxResults=1&X-Amz-Signature=00", "", "Authorization", []byte(nil))
	f.Add("POST", "/model/x/invoke-with-bidirectional-stream", "application/vnd.amazon.eventstream", "", []byte("e"))
	f.Add("POST", "/x%zz", "text/plain", "X-Leak", []byte("sk-ant-sandpit-"))
	f.Fuzz(func(t *testing.T, method, target, contentType, hname string, body []byte) {
		sb, store := awsSandbox(t, awsToken)
		b := awsBinding(t, sb)
		inj := NewInjector(store)
		other := placeholder(sb, "anthropic")
		body = bytes.ReplaceAll(body, []byte("sk-ant-sandpit-"), []byte(other))

		var raw strings.Builder
		raw.WriteString(method + " " + target + " HTTP/1.1\r\nHost: " + awsHost + "\r\n")
		if contentType != "" {
			raw.WriteString("Content-Type: " + contentType + "\r\n")
		}
		if hname != "" {
			raw.WriteString(hname + ": " + b.Vars["AWS_SECRET_ACCESS_KEY"] + "\r\n")
		}
		raw.WriteString("Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n")
		raw.Write(body)
		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw.String())))
		if err != nil {
			return
		}
		req.RequestURI = ""
		req.URL.Scheme = "https"
		req.URL.Host = awsDest
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req = req.WithContext(ctx)

		m, err := inj.Prepare(req, sb, awsDest, true)
		var texts []string
		if m != nil {
			texts = append(texts, m.Error())
		}
		if err != nil {
			texts = append(texts, err.Error())
		}
		for _, s := range texts {
			for _, v := range []string{awsKeyID, awsSecret, awsToken, other} {
				if strings.Contains(s, v) {
					t.Fatalf("the error %q has a secret", s)
				}
			}
		}
		if m != nil || err != nil {
			return
		}
		w := wire(t, req)
		if err := verifySigV4Wire(w, awsSecret); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(w, []byte(awsSecret)) {
			t.Fatal("the signed request has the secret key")
		}
		if !strings.Contains(req.Header.Get("Authorization"), "Credential="+awsKeyID+"/") {
			t.Fatal("the request is not signed with the real key")
		}
	})
}
