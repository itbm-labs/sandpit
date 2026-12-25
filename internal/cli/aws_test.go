package cli

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// Parts of a test AWS key. They are not real keys.
const (
	testAWSKeyID  = "AKIATESTTESTTEST1234"
	testAWSSecret = "testSECRETtestSECRETtestSECRET/testSECR"
	testAWSToken  = "IQoJTESTSESSIONTOKEN+/="
)

// seqTerm is a terminal that gives one answer for each password prompt.
type seqTerm struct {
	*fakeTerm
	mu      sync.Mutex
	answers []string
}

func (s *seqTerm) ReadPassword() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.answers) == 0 {
		return nil, nil
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return []byte(a), nil
}

// runTerm runs the CLI with the terminal term.
func (h *harness) runTerm(term Terminal, args ...string) int {
	h.t.Helper()
	h.stdout.mu.Lock()
	h.stdout.buf.Reset()
	h.stdout.mu.Unlock()
	h.stderr.mu.Lock()
	h.stderr.buf.Reset()
	h.stderr.mu.Unlock()
	d := h.deps()
	d.Terminal = term
	a := newApp(d)
	root := a.rootCmd()
	root.SetArgs(args)
	return a.report(root.Execute())
}

// withAWS adds the aws service to the fake daemon.
func withAWS(h *harness) {
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.Services = append(h.srv.Services, api.Service{
		Name: "aws", Env: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
		Hosts: []string{"bedrock-runtime.*.amazonaws.com"}, Injection: ptr("sigv4"), Phase: 2, Available: ptr(true),
	})
}

// storedAWSKey decodes the aws value that the fake daemon got.
func storedAWSKey(t *testing.T, h *harness, key string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(secretValue(h, key)), &v); err != nil {
		t.Fatalf("the aws value is not JSON: %v", err)
	}
	return v
}

func TestSecretSetAWSPrompt(t *testing.T) {
	h := newHarness(t)
	withAWS(h)
	term := &seqTerm{fakeTerm: &fakeTerm{isTerm: true}, answers: []string{" " + testAWSKeyID + "\n", testAWSSecret, testAWSToken + " "}}
	if code := h.runTerm(term, "secret", "set", "aws"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errs())
	}
	v := storedAWSKey(t, h, "global/aws")
	if v["Version"] != 1.0 || v["AccessKeyId"] != testAWSKeyID || v["SecretAccessKey"] != testAWSSecret || v["SessionToken"] != testAWSToken {
		t.Errorf("stored key has the wrong parts: version %v, %d fields", v["Version"], len(v))
	}
	for _, p := range []string{"AWS access key ID (no echo): ", "AWS secret access key (no echo): ", "AWS session token (no echo; press Enter if you have none): "} {
		if !strings.Contains(h.errs(), p) {
			t.Errorf("no prompt %q in %q", p, h.errs())
		}
	}
	for _, s := range []string{testAWSKeyID, testAWSSecret, testAWSToken} {
		noValue(t, h, s)
	}

	// No session token.
	term = &seqTerm{fakeTerm: &fakeTerm{isTerm: true}, answers: []string{testAWSKeyID, testAWSSecret, "\n"}}
	if code := h.runTerm(term, "secret", "set", "aws", "--sandbox", "box"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errs())
	}
	if v := storedAWSKey(t, h, "box/aws"); len(v) != 3 || v["SessionToken"] != nil {
		t.Errorf("stored key with no token has %d fields", len(v))
	}

	// An empty part, and --no-input.
	term = &seqTerm{fakeTerm: &fakeTerm{isTerm: true}, answers: []string{testAWSKeyID, ""}}
	if code := h.runTerm(term, "secret", "set", "aws"); code != 125 || !strings.Contains(h.errs(), "the secret access key is empty") {
		t.Errorf("empty secret key: exit %d, %q", code, h.errs())
	}
	term = &seqTerm{fakeTerm: &fakeTerm{isTerm: true}, answers: []string{testAWSKeyID, testAWSSecret, ""}}
	if code := h.runTerm(term, "--no-input", "secret", "set", "aws"); code != 125 || !strings.Contains(h.errs(), "--value-stdin") || len(term.answers) != 3 {
		t.Errorf("--no-input: exit %d, %q", code, h.errs())
	}

	// --value-stdin reads the JSON of the AWS CLI.
	h.stdin = strings.NewReader(`{"Version":1,"AccessKeyId":"` + testAWSKeyID + `","SecretAccessKey":"x"}` + "\n")
	term = &seqTerm{fakeTerm: &fakeTerm{isTerm: true}}
	if code := h.runTerm(term, "secret", "set", "aws", "--value-stdin"); code != 0 {
		t.Fatalf("--value-stdin: exit %d: %s", code, h.errs())
	}
	if v := storedAWSKey(t, h, "global/aws"); v["SecretAccessKey"] != "x" {
		t.Error("--value-stdin did not store the JSON as it is")
	}
}

func TestSecretImportEnvAWS(t *testing.T) {
	h := newHarness(t)
	withAWS(h)
	h.env["AWS_ACCESS_KEY_ID"] = testAWSKeyID
	h.env["AWS_SECRET_ACCESS_KEY"] = testAWSSecret
	h.env["AWS_SESSION_TOKEN"] = testAWSToken
	for _, v := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		h.srv.Lock()
		delete(h.srv.SecretValues, "global/aws")
		h.srv.Unlock()
		h.mustRun(0, "secret", "import-env", v)
		k := storedAWSKey(t, h, "global/aws")
		if k["AccessKeyId"] != testAWSKeyID || k["SecretAccessKey"] != testAWSSecret || k["SessionToken"] != testAWSToken {
			t.Errorf("import-env %s: the stored key has the wrong parts", v)
		}
		for _, s := range []string{testAWSKeyID, testAWSSecret, testAWSToken} {
			noValue(t, h, s)
		}
	}
	delete(h.env, "AWS_SESSION_TOKEN")
	h.mustRun(0, "secret", "import-env", "AWS_ACCESS_KEY_ID", "--sandbox", "box")
	if k := storedAWSKey(t, h, "box/aws"); len(k) != 3 {
		t.Errorf("import-env with no token: %d fields", len(k))
	}
	delete(h.env, "AWS_SECRET_ACCESS_KEY")
	if code := h.run("secret", "import-env", "AWS_ACCESS_KEY_ID"); code != 125 || !strings.Contains(h.errs(), "AWS_SECRET_ACCESS_KEY is not set") {
		t.Errorf("no secret key: exit %d, %q", code, h.errs())
	}
	// Another variable with --service aws holds the JSON.
	h.env["MY_AWS"] = `{"Version":1,"AccessKeyId":"` + testAWSKeyID + `","SecretAccessKey":"y"}`
	h.mustRun(0, "secret", "import-env", "MY_AWS", "--service", "aws")
	if k := storedAWSKey(t, h, "global/aws"); k["SecretAccessKey"] != "y" {
		t.Error("import-env MY_AWS --service aws did not store the JSON as it is")
	}
}
