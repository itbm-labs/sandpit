//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCredentialHelperAWS runs the built-in helper aws against moto, a
// local server of the AWS API. The daemon finds the helper in its own
// folder (the bin folder of the build).
//
// SANDPIT_E2E_MOTO turns the test on:
//   - "1": the test starts moto_server from PATH on a free port of
//     127.0.0.1.
//   - a URL, for example http://127.0.0.1:5000: the test uses the moto
//     server at that URL.
//
// The AWS CLI (aws) must be in PATH. Install both tools in a Python
// virtual environment with "pip install 'moto[server]' awscli", and add
// its bin folder to PATH.
func TestCredentialHelperAWS(t *testing.T) {
	moto := os.Getenv("SANDPIT_E2E_MOTO")
	if moto == "" {
		t.Skip("set SANDPIT_E2E_MOTO to 1 or to the URL of a moto server to test the helper aws")
	}
	if _, err := exec.LookPath("aws"); err != nil {
		t.Fatalf("SANDPIT_E2E_MOTO is set, but the AWS CLI (aws) is not in PATH: %v", err)
	}
	endpoint := motoEndpoint(t, moto)

	// The helper gets the endpoint through credential_helpers.pass_env.
	// AWS_EC2_METADATA_DISABLED stops the AWS CLI from asking the
	// metadata service of EC2 for credentials.
	awsEnv := []string{"AWS_ENDPOINT_URL=" + endpoint, "AWS_EC2_METADATA_DISABLED=true"}
	f := NewFakeNet(t)
	d := NewDaemon(t, WithSettings(mergeMaps(f.Settings(), map[string]any{
		"credential_helpers": map[string]any{
			"cache_ttl": "0s",
			"pass_env":  []string{"AWS_ENDPOINT_URL", "AWS_EC2_METADATA_DISABLED"},
		},
	})), WithEnv(awsEnv...))
	events := collectEvents(t, d, "alert")
	writeAWSConfig(t, d.Home)

	// The secrets of the test. A moto server at a URL can be shared, so
	// the names are new for each run.
	prefix := "sandpit-e2e/" + UniqueName("aws")
	plainName, jsonName, missingName := prefix+"/plain", prefix+"/json", prefix+"/missing"
	value1 := fakeSecret("sk-ant-api03-aws-")
	value2 := fakeSecret("sk-ant-api03-aws-")
	values := []string{value1, value2}
	awsCLI := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("aws", args...)
		cmd.Env = append(d.Env(), awsEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			// The output can have a value: do not log it.
			t.Fatalf("aws %s: %v (%d bytes of output)", args[1], err, len(out))
		}
		return string(out)
	}
	awsCLI("secretsmanager", "create-secret", "--name="+plainName, "--secret-string="+value1, "--output=json")
	jsonValue, _ := json.Marshal(map[string]any{"api_key": value2, "other": 1})
	awsCLI("secretsmanager", "create-secret", "--name="+jsonName, "--secret-string="+string(jsonValue), "--output=json")

	// The daemon finds the built-in helper next to sandpitd.
	r := d.MustRun(t, "secret", "helpers", "ls")
	if !strings.Contains(r.Stdout, "aws") || !strings.Contains(r.Stdout, "sandpit-credential-aws") {
		t.Fatalf("secret helpers ls:\n%s", r.Stdout)
	}
	r = d.MustRun(t, "secret", "helpers", "keys", "aws")
	if !strings.Contains(r.Stdout, plainName) || !strings.Contains(r.Stdout, jsonName) {
		t.Fatalf("secret helpers keys aws:\n%s", r.Stdout)
	}

	d.MustRun(t, "secret", "set", "anthropic", "--helper", "aws", "--key", plainName)
	sec := secretOf(t, d, "global", "anthropic")
	if sec == nil || str(sec.Store) != "helper:aws" {
		t.Fatalf("secret ls: %+v", sec)
	}

	ws := NewWorkspace(t)
	name := UniqueName("claude")
	d.Create(t, "claude", ws, "--name", name)
	ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$ANTHROPIC_API_KEY"`))
	if !placeholderRE.MatchString(ph) {
		t.Fatalf("ANTHROPIC_API_KEY in the guest is %q, want a placeholder", ph)
	}

	// call sends a request with key, and checks that the server got want.
	call := func(t *testing.T, key, want string) {
		t.Helper()
		before := len(f.RequestsTo("api.anthropic.com"))
		g := d.wantStatus(t, name, fetch{
			URL:     "https://api.anthropic.com/v1/messages",
			Headers: []string{"x-api-key: " + key, "anthropic-version: 2023-06-01"},
		}, http.StatusOK)
		for _, v := range values {
			if strings.Contains(g.Res.Stdout+g.Res.Stderr, v) {
				t.Errorf("the guest got a value of AWS Secrets Manager")
			}
		}
		reqs := f.RequestsTo("api.anthropic.com")
		if len(reqs) != before+1 {
			t.Fatalf("the server got %d new requests, want 1", len(reqs)-before)
		}
		if got := reqs[len(reqs)-1].Header.Get("X-Api-Key"); got != want {
			t.Errorf("x-api-key at the server is not the expected value (it has %d characters)", len(got))
		}
	}

	t.Run("string secret", func(t *testing.T) {
		call(t, "$ANTHROPIC_API_KEY", value1)
	})

	t.Run("JSON field", func(t *testing.T) {
		d.MustRun(t, "secret", "set", "anthropic", "--helper", "aws", "--key", jsonName+"#api_key")
		call(t, "$ANTHROPIC_API_KEY", value2)
	})

	t.Run("missing secret", func(t *testing.T) {
		// The helper has no value for the key (exit code 2). The command
		// checks the value at once: it sets the secret, tells that it has
		// no value, and ends with the exit code 1.
		r := d.Run(t, "secret", "set", "anthropic", "--helper", "aws", "--key", missingName)
		if r.Code != 1 || !strings.Contains(r.Stdout, "Secret anthropic is set") ||
			!strings.Contains(r.Stderr, "the secret anthropic has no value") || !strings.Contains(r.Stderr, "Hint: Check the key.") {
			t.Fatalf("set a helper key with no value: %s", r)
		}
		// The secret counts as missing. A new session does not get the
		// variable. A program that has the placeholder can still use it:
		// the gateway sends the request as the guest made it.
		call(t, ph, ph)
	})

	t.Run("deleted secret", func(t *testing.T) {
		// The secret goes away in AWS after the user set it. The user did
		// not see an error in a command, so the daemon sends an alert.
		d.MustRun(t, "secret", "set", "anthropic", "--helper", "aws", "--key", plainName)
		call(t, "$ANTHROPIC_API_KEY", value1)
		awsCLI("secretsmanager", "delete-secret", "--secret-id="+plainName, "--force-delete-without-recovery", "--output=json")
		call(t, ph, ph)
		Poll(t, 30*time.Second, "an alert credential-helper for the helper aws", func() error {
			_, raw := events.events()
			for _, e := range raw {
				if strings.Contains(e, `"credential-helper"`) && strings.Contains(e, `"helper":"aws"`) {
					return nil
				}
			}
			return fmt.Errorf("no alert in %d events", len(raw))
		})
	})

	// No log and no event has a key or a value.
	_, raw := events.events()
	all := d.logTail(0) + strings.Join(raw, "\n")
	for _, s := range []string{plainName, jsonName, missingName} {
		if strings.Contains(all, s) {
			t.Errorf("the daemon log or an event has the key %q", s)
		}
	}
	for _, v := range values {
		if strings.Contains(all, v) {
			t.Errorf("the daemon log or an event has a value of AWS Secrets Manager")
		}
	}
}

// motoEndpoint returns the URL of the moto server of SANDPIT_E2E_MOTO.
// For "1", it starts moto_server and stops it at the end of the test.
func motoEndpoint(t *testing.T, moto string) string {
	t.Helper()
	if moto != "1" {
		u, err := url.Parse(moto)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			t.Fatalf("SANDPIT_E2E_MOTO must be 1 or the http or https URL of a moto server, not %q", moto)
		}
		return strings.TrimSuffix(moto, "/")
	}
	if _, err := exec.LookPath("moto_server"); err != nil {
		t.Fatalf("SANDPIT_E2E_MOTO=1, but moto_server is not in PATH: %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	logFile, err := os.Create(filepath.Join(t.TempDir(), "moto.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("moto_server", "-H", "127.0.0.1", "-p", port)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = logFile.Close()
	})
	addr := "127.0.0.1:" + port
	Poll(t, 60*time.Second, "moto_server at "+addr, func() error {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return err
		}
		return c.Close()
	})
	return "http://" + addr
}

// writeAWSConfig writes the configuration of the AWS CLI in the home
// folder of the daemon: test credentials for moto, and a region.
func writeAWSConfig(t *testing.T, home string) {
	t.Helper()
	dir := filepath.Join(home, ".aws")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"credentials": "[default]\naws_access_key_id = testing\naws_secret_access_key = testing\n",
		"config":      "[default]\nregion = us-east-1\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
