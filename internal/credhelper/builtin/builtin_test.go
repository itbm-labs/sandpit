package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/credhelper"
)

// The files in testdata are the output of the real tools: vault 2.2.2
// with a dev server, the AWS CLI 1.46 with moto 5, op 2.32, gcloud 596
// and az 2.94 with no login. access.json and list.json of gcloud come
// from the JSON printer of gcloud. The az files show.json, keyvault-list
// and secret-list-* follow the output format of az: this container has
// no Azure account.

// TestConstants checks that the copies of the protocol constants agree
// with package credhelper.
func TestConstants(t *testing.T) {
	pairs := []struct {
		name      string
		got, want any
	}{
		{"ProtocolVersion", protocolVersion, credhelper.ProtocolVersion},
		{"ProgramPrefix", programPrefix, credhelper.ProgramPrefix},
		{"VerbGet", verbGet, credhelper.VerbGet},
		{"VerbList", verbList, credhelper.VerbList},
		{"VerbVersion", verbVersion, credhelper.VerbVersion},
		{"ExitOK", exitOK, credhelper.ExitOK},
		{"ExitNotFound", exitNotFound, credhelper.ExitNotFound},
		{"ExitNeedsLogin", exitNeedsLogin, credhelper.ExitNeedsLogin},
		{"ExitBadRequest", exitBadRequest, credhelper.ExitBadRequest},
		{"MaxKeyLen", maxKeyLen, credhelper.MaxKeyLen},
		{"MaxValueSize", maxValueSize, credhelper.MaxValueSize},
		{"MaxOutput", maxOutput, credhelper.MaxOutput},
		{"MaxListKeys", maxListKeys, credhelper.MaxListKeys},
		{"MaxDescription", maxDescription, credhelper.MaxDescription},
		{"MaxHelperVersion", maxHelperVersion, credhelper.MaxHelperVersion},
	}
	for _, p := range pairs {
		if fmt.Sprint(p.got) != fmt.Sprint(p.want) {
			t.Errorf("%s = %v, credhelper has %v", p.name, p.got, p.want)
		}
	}
	for _, s := range []string{"", "a", "x\x00", strings.Repeat("k", maxKeyLen+1), "op://a/b/c", "a\u2028b"} {
		if validKey(s) != credhelper.ValidKey(s) {
			t.Errorf("validKey(%q) = %v, credhelper.ValidKey gives %v", s, validKey(s), credhelper.ValidKey(s))
		}
	}
	if exitFailed == exitOK || exitFailed == exitNotFound || exitFailed == exitNeedsLogin || exitFailed == exitBadRequest {
		t.Errorf("exitFailed %d is a code of the protocol", exitFailed)
	}
}

// TestHelperNames checks the names, the program names and the order of
// All.
func TestHelperNames(t *testing.T) {
	want := []string{"1password", "aws", "azure", "gcp", "vault"}
	var got []string
	for _, h := range All() {
		got = append(got, h.Name)
		if !credhelper.ValidName(h.Name) {
			t.Errorf("%q is not a valid helper name", h.Name)
		}
		if h.Program() != programPrefix+h.Name {
			t.Errorf("Program() = %q", h.Program())
		}
		if h.list == nil && h.listHint == "" {
			t.Errorf("%s cannot list keys and has no hint", h.Name)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("All() = %v, want %v", got, want)
	}
}

func TestVersion(t *testing.T) {
	for _, h := range All() {
		t.Run(h.Name, func(t *testing.T) {
			// The verb version does not need the tool.
			a := runHelper(context.Background(), h, verbVersion, "", []string{"PATH="})
			if a.code != exitOK {
				t.Fatalf("exit %d, stderr %q", a.code, a.stderr)
			}
			v, err := credhelper.ParseVersionOutput([]byte(a.stdout))
			if err != nil {
				t.Fatal(err)
			}
			if v.Name != h.Name || v.Protocol != protocolVersion {
				t.Errorf("version = %+v", v)
			}
		})
	}
}

// getCase is a get of a helper against a fake tool.
type getCase struct {
	name  string
	h     *Helper
	key   string
	calls []fakeCall
	// code is the exit code. value is the value for exitOK. stderr is a
	// text that stderr has.
	code   int
	value  string
	stderr string
	// hidden are texts that stderr must not have, more than the key.
	hidden []string
	// noCall means that the helper must not run the tool.
	noCall bool
}

func TestGet(t *testing.T) {
	const opKey = "op://Private/GitHub/token"
	const vaultArgs = "kv get -format=json"
	vault := func(field, path string) []string {
		return append(strings.Fields(vaultArgs), "-field="+field, "--", path)
	}
	awsGet := func(id string, more ...string) []string {
		return append([]string{"secretsmanager", "get-secret-value", "--secret-id=" + id, "--output=json"}, more...)
	}
	gcpAccess := func(version, secret, project string, more ...string) []string {
		args := []string{"secrets", "versions", "access", version, "--secret=" + secret, "--project=" + project}
		return append(append(args, more...), "--format=json")
	}
	azShow := func(vault, name string, more ...string) []string {
		args := []string{"keyvault", "secret", "show", "--vault-name=" + vault, "--name=" + name}
		return append(append(args, more...), "--output=json")
	}
	const awsARN = "arn:aws:secretsmanager:eu-west-2:123456789012:secret:e2e/plain-siLgqf"
	cases := []getCase{
		// 1password.
		{name: "op value", h: OnePassword, key: opKey,
			calls: []fakeCall{{Args: []string{"read", "--", opKey}, Stdout: "s3cr\"et<>\n"}},
			value: "s3cr\"et<>"},
		{name: "op value with a new line", h: OnePassword, key: opKey,
			calls: []fakeCall{{Args: []string{"read", "--", opKey}, Stdout: "line1\nline2\n\n"}},
			value: "line1\nline2\n"},
		{name: "op query", h: OnePassword, key: "op://Private/GitHub/one-time password?attribute=otp",
			calls: []fakeCall{{Args: []string{"read", "--", "op://Private/GitHub/one-time password?attribute=otp"}, Stdout: "123456\n"}},
			value: "123456"},
		{name: "op section", h: OnePassword, key: "op://Private/GitHub/api/token",
			calls: []fakeCall{{Args: []string{"read", "--", "op://Private/GitHub/api/token"}, Stdout: "v\n"}},
			value: "v"},
		{name: "op no accounts", h: OnePassword, key: opKey,
			calls: []fakeCall{{Args: []string{"read", "--", opKey}, StderrFile: "op/stderr-no-accounts.txt", Code: 1}},
			code:  exitNeedsLogin, stderr: "op is not signed in", hidden: []string{"Private", "GitHub"}},
		{name: "op no item", h: OnePassword, key: "op://Private/Nope/pin-code",
			calls: []fakeCall{{Args: []string{"read", "--", "op://Private/Nope/pin-code"}, Code: 1,
				Stderr: "[ERROR] 2026/12/20 20:00:00 could not read secret 'op://Private/Nope/pin-code': could not get item Private/Nope: \"Nope\" isn't an item in the \"Private\" vault. Specify the item with its UUID, name, or domain.\n"}},
			code: exitNotFound, hidden: []string{"Private", "Nope", "pin-code"}},
		{name: "op refuses the reference", h: OnePassword, key: "op://Private/GitHub/token/x",
			calls: []fakeCall{{Args: []string{"read", "--", "op://Private/GitHub/token/x"}, Code: 1,
				Stderr: "[ERROR] 2026/12/20 20:00:00 could not read secret 'op://Private/GitHub/token/x': invalid secret reference 'op://Private/GitHub/token/x': ...\n"}},
			code: exitBadRequest},
		{name: "op other error", h: OnePassword, key: opKey,
			calls: []fakeCall{{Args: []string{"read", "--", opKey}, Code: 1, Stderr: "[ERROR] something odd\n"}},
			code:  exitFailed, stderr: "op read failed (op says: [ERROR] something odd)"},
		{name: "op not a reference", h: OnePassword, key: "Private/GitHub/token", code: exitBadRequest, noCall: true},
		{name: "op too few parts", h: OnePassword, key: "op://Private/GitHub", code: exitBadRequest, noCall: true},
		{name: "op empty part", h: OnePassword, key: "op://Private//token", code: exitBadRequest, noCall: true},
		{name: "op too many parts", h: OnePassword, key: "op://a/b/c/d/e", code: exitBadRequest, noCall: true},
		{name: "op empty value", h: OnePassword, key: opKey,
			calls: []fakeCall{{Args: []string{"read", "--", opKey}, Stdout: "\n"}}, code: exitNotFound},

		// vault.
		{name: "vault value", h: Vault, key: "secret/app/db#password",
			calls: []fakeCall{{Args: vault("password", "secret/app/db"), StdoutFile: "vault/get-password.json"}},
			value: "s3cr\"et<>"},
		{name: "vault number", h: Vault, key: "secret/app/nested#n",
			calls: []fakeCall{{Args: vault("n", "secret/app/nested"), StdoutFile: "vault/get-number.json"}},
			value: "42"},
		{name: "vault object", h: Vault, key: "secret/app/nested#obj",
			calls: []fakeCall{{Args: vault("obj", "secret/app/nested"), StdoutFile: "vault/get-obj.json"}},
			value: `{"a":1,"b":[true,null]}`},
		{name: "vault field with #", h: Vault, key: "secret/app/db#pass#word",
			calls: []fakeCall{{Args: vault("pass#word", "secret/app/db"), Stdout: `"x"`}},
			value: "x"},
		{name: "vault null", h: Vault, key: "secret/app/db#password",
			calls: []fakeCall{{Args: vault("password", "secret/app/db"), Stdout: "null"}}, code: exitNotFound},
		{name: "vault no field", h: Vault, key: "secret/app/db#nope",
			calls: []fakeCall{{Args: vault("nope", "secret/app/db"), StderrFile: "vault/stderr-no-field.txt", Code: 1}},
			code:  exitNotFound, hidden: []string{"nope"}},
		{name: "vault no value", h: Vault, key: "secret/app/nope#x",
			calls: []fakeCall{{Args: vault("x", "secret/app/nope"), StderrFile: "vault/stderr-no-value.txt", Code: 2}},
			code:  exitNotFound, stderr: "Vault has no value for the key", hidden: []string{"app", "nope"}},
		{name: "vault bad token", h: Vault, key: "secret/app/db#password",
			calls: []fakeCall{{Args: vault("password", "secret/app/db"), StderrFile: "vault/stderr-bad-token.txt", Code: 2}},
			code:  exitNeedsLogin, stderr: "vault login", hidden: []string{"app/db"}},
		{name: "vault no server", h: Vault, key: "secret/app/db#password",
			calls: []fakeCall{{Args: vault("password", "secret/app/db"), StderrFile: "vault/stderr-refused.txt", Code: 2}},
			code:  exitFailed, stderr: "VAULT_ADDR"},
		{name: "vault bad JSON", h: Vault, key: "secret/app/db#password",
			calls: []fakeCall{{Args: vault("password", "secret/app/db"), Stdout: `"s3cr`}}, code: exitFailed},
		{name: "vault no field in key", h: Vault, key: "kv/svc/api", code: exitBadRequest, stderr: "#FIELD", noCall: true},
		{name: "vault empty field", h: Vault, key: "kv/svc/api#", code: exitBadRequest, noCall: true},
		{name: "vault option path", h: Vault, key: "-address=x#f", code: exitBadRequest, noCall: true},
		{name: "vault dot dot", h: Vault, key: "secret/../sys#f", code: exitBadRequest, noCall: true},
		{name: "vault empty part", h: Vault, key: "secret//db#f", code: exitBadRequest, noCall: true},
		{name: "vault space", h: Vault, key: "secret/a b#f", code: exitBadRequest, noCall: true},

		// aws.
		{name: "aws string", h: AWS, key: "e2e/plain",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), StdoutFile: "aws/get-plain.json"}},
			value: "s3cr\"et<>"},
		{name: "aws JSON secret", h: AWS, key: "e2e/json",
			calls: []fakeCall{{Args: awsGet("e2e/json"), StdoutFile: "aws/get-json.json"}},
			value: `{"api_key":"k1","n":5,"o":{"a":1},"z":null}`},
		{name: "aws field", h: AWS, key: "e2e/json#api_key",
			calls: []fakeCall{{Args: awsGet("e2e/json"), StdoutFile: "aws/get-json.json"}},
			value: "k1"},
		{name: "aws number field", h: AWS, key: "e2e/json#n",
			calls: []fakeCall{{Args: awsGet("e2e/json"), StdoutFile: "aws/get-json.json"}},
			value: "5"},
		{name: "aws object field", h: AWS, key: "e2e/json#o",
			calls: []fakeCall{{Args: awsGet("e2e/json"), StdoutFile: "aws/get-json.json"}},
			value: `{"a":1}`},
		{name: "aws null field", h: AWS, key: "e2e/json#z",
			calls: []fakeCall{{Args: awsGet("e2e/json"), StdoutFile: "aws/get-json.json"}}, code: exitNotFound},
		{name: "aws no field", h: AWS, key: "e2e/json#nope",
			calls: []fakeCall{{Args: awsGet("e2e/json"), StdoutFile: "aws/get-json.json"}}, code: exitNotFound},
		{name: "aws field of a string", h: AWS, key: "e2e/plain#x",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), StdoutFile: "aws/get-plain.json"}}, code: exitBadRequest,
			hidden: []string{"s3cr"}},
		{name: "aws binary", h: AWS, key: "e2e/bin",
			calls: []fakeCall{{Args: awsGet("e2e/bin"), StdoutFile: "aws/get-binary.json"}},
			value: "bin\x01\x02"},
		{name: "aws binary not UTF-8", h: AWS, key: "e2e/bin",
			calls: []fakeCall{{Args: awsGet("e2e/bin"), Stdout: `{"SecretBinary":"/w=="}`}}, code: exitFailed, stderr: "UTF-8"},
		{name: "aws ARN", h: AWS, key: awsARN,
			calls: []fakeCall{{Args: awsGet(awsARN, "--region=eu-west-2"), StdoutFile: "aws/get-plain.json"}},
			value: "s3cr\"et<>"},
		{name: "aws ARN with field", h: AWS, key: awsARN + "#api_key",
			calls: []fakeCall{{Args: awsGet(awsARN, "--region=eu-west-2"), StdoutFile: "aws/get-json.json"}},
			value: "k1"},
		{name: "aws not found", h: AWS, key: "e2e/nope",
			calls: []fakeCall{{Args: awsGet("e2e/nope"), StderrFile: "aws/stderr-not-found.txt", Code: 255}},
			code:  exitNotFound, stderr: "ResourceNotFoundException"},
		{name: "aws deleted", h: AWS, key: "e2e/gone",
			calls: []fakeCall{{Args: awsGet("e2e/gone"), StderrFile: "aws/stderr-deleted.txt", Code: 255}},
			code:  exitNotFound},
		{name: "aws no credentials", h: AWS, key: "e2e/plain",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), StderrFile: "aws/stderr-no-credentials.txt", Code: 255}},
			code:  exitNeedsLogin, stderr: "aws sso login"},
		{name: "aws expired SSO", h: AWS, key: "e2e/plain",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), Code: 255,
				Stderr: "\nError when retrieving token from sso: Token has expired and refresh failed\n"}},
			code: exitNeedsLogin},
		{name: "aws no region", h: AWS, key: "e2e/plain",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), StderrFile: "aws/stderr-no-region.txt", Code: 255}},
			code:  exitFailed, stderr: "no region"},
		{name: "aws no endpoint", h: AWS, key: "e2e/plain",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), StderrFile: "aws/stderr-no-endpoint.txt", Code: 255}},
			code:  exitFailed},
		{name: "aws access denied", h: AWS, key: "e2e/plain",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), Code: 254,
				Stderr: "\nAn error occurred (AccessDeniedException) when calling the GetSecretValue operation: User is not authorized\n"}},
			code: exitFailed},
		{name: "aws usage", h: AWS, key: "e2e/plain",
			calls: []fakeCall{{Args: awsGet("e2e/plain"), Code: 252, Stderr: "usage: aws [options]\n"}},
			code:  exitBadRequest},
		{name: "aws bad name", h: AWS, key: "bad name", code: exitBadRequest, noCall: true},
		{name: "aws bad ARN", h: AWS, key: "arn:aws:s3:::bucket", code: exitBadRequest, noCall: true},
		{name: "aws empty field", h: AWS, key: "e2e/json#", code: exitBadRequest, noCall: true},

		// gcp.
		{name: "gcp version", h: GCP, key: "projects/123456789012/secrets/tok/versions/3",
			calls: []fakeCall{{Args: gcpAccess("3", "tok", "123456789012"), StdoutFile: "gcloud/access.json"}},
			value: "s3cr\"et<>\u00e9?~"},
		{name: "gcp latest", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), StdoutFile: "gcloud/access.json"}},
			value: "s3cr\"et<>\u00e9?~"},
		{name: "gcp location", h: GCP, key: "projects/my-proj/locations/europe-west2/secrets/tok/versions/prod",
			calls: []fakeCall{{Args: gcpAccess("prod", "tok", "my-proj", "--location=europe-west2"), StdoutFile: "gcloud/access.json"}},
			value: "s3cr\"et<>\u00e9?~"},
		{name: "gcp domain project", h: GCP, key: "projects/example.com:proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "example.com:proj"), Stdout: `{"payload":{"data":"YWJj"}}`}},
			value: "abc"},
		{name: "gcp bad checksum", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), Stdout: `{"payload":{"data":"YWJj","dataCrc32c":"1"}}`}},
			code:  exitFailed, stderr: "checksum"},
		{name: "gcp number checksum", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), Stdout: `{"payload":{"data":"YWJj","dataCrc32c":910901175}}`}},
			value: "abc"},
		{name: "gcp no data", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), Stdout: `{"name":"x"}`}}, code: exitNotFound},
		{name: "gcp no account", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), StderrFile: "gcloud/stderr-no-account.txt", Code: 1}},
			code:  exitNeedsLogin, stderr: "gcloud auth login"},
		{name: "gcp not found", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), Code: 1,
				Stderr: "ERROR: (gcloud.secrets.versions.access) NOT_FOUND: Secret [projects/1234/secrets/tok] not found or has no versions.\n"}},
			code: exitNotFound, hidden: []string{"my-proj"}},
		{name: "gcp disabled", h: GCP, key: "projects/my-proj/secrets/tok/versions/2",
			calls: []fakeCall{{Args: gcpAccess("2", "tok", "my-proj"), Code: 1,
				Stderr: "ERROR: (gcloud.secrets.versions.access) FAILED_PRECONDITION: projects/1234/secrets/tok/versions/2 is in DISABLED state.\n"}},
			code: exitNotFound},
		{name: "gcp permission", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), Code: 1,
				Stderr: "ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied\n"}},
			code: exitFailed},
		{name: "gcp unknown flag", h: GCP, key: "projects/my-proj/secrets/tok",
			calls: []fakeCall{{Args: gcpAccess("latest", "tok", "my-proj"), StderrFile: "gcloud/stderr-bad-flag.txt", Code: 2}},
			code:  exitBadRequest},
		{name: "gcp short key", h: GCP, key: "projects/p/secrets", code: exitBadRequest, noCall: true},
		{name: "gcp bad project", h: GCP, key: "projects/-p/secrets/tok", code: exitBadRequest, noCall: true},
		{name: "gcp bad secret", h: GCP, key: "projects/p/secrets/a.b", code: exitBadRequest, noCall: true},
		{name: "gcp option version", h: GCP, key: "projects/p/secrets/tok/versions/-1", code: exitBadRequest, noCall: true},
		{name: "gcp zero version", h: GCP, key: "projects/p/secrets/tok/versions/0", code: exitBadRequest, noCall: true},
		{name: "gcp bad location", h: GCP, key: "projects/p/locations/EU/secrets/tok", code: exitBadRequest, noCall: true},
		{name: "gcp extra part", h: GCP, key: "projects/p/secrets/tok/versions/1/x", code: exitBadRequest, noCall: true},

		// azure.
		{name: "azure value", h: Azure, key: "myvault/tok",
			calls: []fakeCall{{Args: azShow("myvault", "tok"), StdoutFile: "az/show.json"}},
			value: "s3cr\"et<>"},
		{name: "azure version", h: Azure, key: "myvault/tok/0123456789abcdef0123456789abcdef",
			calls: []fakeCall{{Args: azShow("myvault", "tok", "--version=0123456789abcdef0123456789abcdef"), StdoutFile: "az/show.json"}},
			value: "s3cr\"et<>"},
		{name: "azure null value", h: Azure, key: "myvault/tok",
			calls: []fakeCall{{Args: azShow("myvault", "tok"), Stdout: `{"value":null}`}}, code: exitNotFound},
		{name: "azure no login", h: Azure, key: "myvault/tok",
			calls: []fakeCall{{Args: azShow("myvault", "tok"), StderrFile: "az/stderr-no-login.txt", Code: 1}},
			code:  exitNeedsLogin, stderr: "az login"},
		{name: "azure not found", h: Azure, key: "myvault/nope",
			calls: []fakeCall{{Args: azShow("myvault", "nope"), Code: 3,
				Stderr: "ERROR: (SecretNotFound) A secret with (name/id) nope was not found in this key vault. If you recently deleted this secret you may be able to recover it using the correct recovery command.\nCode: SecretNotFound\n"}},
			code: exitNotFound, hidden: []string{"nope"}},
		{name: "azure forbidden", h: Azure, key: "myvault/tok",
			calls: []fakeCall{{Args: azShow("myvault", "tok"), Code: 1,
				Stderr: "ERROR: (Forbidden) Caller is not authorized to perform action on resource.\n"}},
			code: exitFailed},
		{name: "azure unknown flag", h: Azure, key: "myvault/tok",
			calls: []fakeCall{{Args: azShow("myvault", "tok"), StderrFile: "az/stderr-bad-flag.txt", Code: 2}},
			code:  exitBadRequest},
		{name: "azure no name", h: Azure, key: "myvault", code: exitBadRequest, noCall: true},
		{name: "azure bad vault", h: Azure, key: "my_vault/tok", code: exitBadRequest, noCall: true},
		{name: "azure bad name", h: Azure, key: "myvault/tok.x", code: exitBadRequest, noCall: true},
		{name: "azure bad version", h: Azure, key: "myvault/tok/123", code: exitBadRequest, noCall: true},
	}
	for _, c := range cases {
		t.Run(c.h.Name+" "+c.name, func(t *testing.T) {
			// Run gets the environment as an argument, so the cases can
			// run in parallel.
			t.Parallel()
			f := newFake(t, c.calls...)
			a := f.run(t, c.h, verbGet, getRequest(c.key))
			checkAnswer(t, c, a)
			calls := f.calls(t)
			if c.noCall && len(calls) != 0 {
				t.Errorf("the helper ran the tool: %+v", calls)
			}
			for _, call := range calls {
				if call.Tool != c.h.Tool {
					t.Errorf("the helper ran %s, not %s", call.Tool, c.h.Tool)
				}
			}
		})
	}
}

// checkAnswer checks the answer a of the get case c.
func checkAnswer(t *testing.T, c getCase, a answer) {
	t.Helper()
	if a.code != c.code {
		t.Fatalf("exit %d, want %d; stderr %q", a.code, c.code, a.stderr)
	}
	if c.code == exitOK {
		v, err := credhelper.ParseGetOutput([]byte(a.stdout))
		if err != nil {
			t.Fatalf("output %q: %v", a.stdout, err)
		}
		if string(v.Data) != c.value {
			t.Errorf("value %q, want %q", v.Data, c.value)
		}
		if a.stderr != "" {
			t.Errorf("stderr %q", a.stderr)
		}
		return
	}
	if a.stdout != "" {
		t.Errorf("stdout %q on failure", a.stdout)
	}
	if !strings.HasPrefix(a.stderr, c.h.Program()+": ") || strings.Count(a.stderr, "\n") != 1 {
		t.Errorf("stderr %q is not one line with the program name", a.stderr)
	}
	if c.stderr != "" && !strings.Contains(a.stderr, c.stderr) {
		t.Errorf("stderr %q does not have %q", a.stderr, c.stderr)
	}
	for _, s := range append([]string{c.key, "s3cr\"et", "s3cr\\\"et"}, c.hidden...) {
		if strings.Contains(a.stderr, s) {
			t.Errorf("stderr %q has %q", a.stderr, s)
		}
	}
}

func TestGetEnvironment(t *testing.T) {
	for _, h := range []*Helper{AWS, GCP, Azure, Vault, OnePassword} {
		t.Run(h.Name, func(t *testing.T) {
			key := map[*Helper]string{AWS: "e2e/plain", GCP: "projects/p/secrets/s", Azure: "myvault/tok",
				Vault: "secret/a#f", OnePassword: "op://a/b/c"}[h]
			f := newFake(t)
			a := f.run(t, h, verbGet, getRequest(key), "AWS_PAGER=less", "VAULT_ADDR=http://127.0.0.1:1")
			if a.code != exitFailed {
				t.Fatalf("exit %d; stderr %q", a.code, a.stderr)
			}
			calls := f.calls(t)
			if len(calls) != 1 {
				t.Fatalf("calls %+v", calls)
			}
			env := calls[0].Env
			for _, want := range append(slices.Clone(h.env), "HOME="+f.home, "VAULT_ADDR=http://127.0.0.1:1") {
				if !slices.Contains(env, want) {
					t.Errorf("the tool has no %q in %q", want, env)
				}
			}
			if h == AWS && slices.Contains(env, "AWS_PAGER=less") {
				t.Errorf("AWS_PAGER of the daemon reached the tool")
			}
			for _, kv := range env {
				if strings.Contains(kv, key) {
					t.Errorf("the environment of the tool has the key: %q", kv)
				}
			}
		})
	}
}

// listCase is a list of a helper against a fake tool.
type listCase struct {
	name  string
	h     *Helper
	calls []fakeCall
	code  int
	keys  []credhelper.Key
}

func TestList(t *testing.T) {
	vaultHint := vaultFieldHint
	cases := []listCase{
		{name: "vault", h: Vault, calls: []fakeCall{
			{Args: []string{"read", "-format=json", "sys/internal/ui/mounts"}, StdoutFile: "vault/mounts.json"},
			{Args: []string{"kv", "list", "-format=json", "--", "kv1/"}, StdoutFile: "vault/list-kv1.json"},
			{Args: []string{"kv", "list", "-format=json", "--", "secret/"}, Stdout: `["app/","empty/"]`},
			{Args: []string{"kv", "list", "-format=json", "--", "secret/app/"}, StdoutFile: "vault/list-secret-app.json"},
			{Args: []string{"kv", "list", "-format=json", "--", "secret/empty/"}, StdoutFile: "vault/list-empty.json", Code: 2},
		}, keys: []credhelper.Key{
			{Key: "kv1/svc", Description: vaultHint},
			{Key: "secret/app/db", Description: vaultHint},
			{Key: "secret/app/num", Description: vaultHint},
		}},
		{name: "vault no mounts", h: Vault, calls: []fakeCall{
			{Args: []string{"read", "-format=json", "sys/internal/ui/mounts"}, Stdout: `{"data":{"secret":{"sys/":{"type":"system"}}}}`},
		}, keys: []credhelper.Key{}},
		{name: "vault denied", h: Vault, calls: []fakeCall{
			{Args: []string{"read", "-format=json", "sys/internal/ui/mounts"}, StdoutFile: "vault/mounts.json"},
			{Args: []string{"kv", "list", "-format=json", "--", "kv1/"}, Code: 2, Stderr: "Error listing kv1/: Code: 403. Errors:\n* permission denied\n"},
			{Args: []string{"kv", "list", "-format=json", "--", "secret/"}, Code: 2, Stderr: "Error listing secret/: Code: 403. Errors:\n* permission denied\n"},
		}, code: exitNeedsLogin},
		{name: "vault bad token", h: Vault, calls: []fakeCall{
			{Args: []string{"read", "-format=json", "sys/internal/ui/mounts"}, StderrFile: "vault/stderr-bad-token.txt", Code: 2},
		}, code: exitNeedsLogin},
		{name: "aws", h: AWS, calls: []fakeCall{
			{Args: []string{"secretsmanager", "list-secrets", "--output=json", "--max-items=10000"}, StdoutFile: "aws/list.json"},
		}, keys: []credhelper.Key{{Key: "e2e/plain"}, {Key: "e2e/json", Description: "A JSON secret"}, {Key: "e2e/bin"}}},
		{name: "aws no credentials", h: AWS, calls: []fakeCall{
			{Args: []string{"secretsmanager", "list-secrets", "--output=json", "--max-items=10000"}, StderrFile: "aws/stderr-no-credentials.txt", Code: 255},
		}, code: exitNeedsLogin},
		{name: "gcp", h: GCP, calls: []fakeCall{
			{Args: []string{"secrets", "list", "--format=json", "--limit=10000"}, StdoutFile: "gcloud/list.json"},
		}, keys: []credhelper.Key{{Key: "projects/123456789012/secrets/tok"}, {Key: "projects/123456789012/secrets/db-password"}}},
		{name: "gcp no project", h: GCP, calls: []fakeCall{
			{Args: []string{"secrets", "list", "--format=json", "--limit=10000"}, StderrFile: "gcloud/stderr-no-project.txt", Code: 1},
		}, code: exitFailed},
		{name: "azure", h: Azure, calls: []fakeCall{
			{Args: []string{"keyvault", "list", "--output=json"}, StdoutFile: "az/keyvault-list.json"},
			{Args: []string{"keyvault", "secret", "list", "--vault-name=myvault", "--output=json"}, StdoutFile: "az/secret-list-myvault.json"},
			{Args: []string{"keyvault", "secret", "list", "--vault-name=other-vault", "--output=json"}, StdoutFile: "az/secret-list-other-vault.json"},
		}, keys: []credhelper.Key{{Key: "myvault/tok", Description: "text/plain"}, {Key: "other-vault/db-password"}}},
		{name: "azure one vault fails", h: Azure, calls: []fakeCall{
			{Args: []string{"keyvault", "list", "--output=json"}, StdoutFile: "az/keyvault-list.json"},
			{Args: []string{"keyvault", "secret", "list", "--vault-name=myvault", "--output=json"}, Code: 1, Stderr: "ERROR: (Forbidden) no access\n"},
			{Args: []string{"keyvault", "secret", "list", "--vault-name=other-vault", "--output=json"}, StdoutFile: "az/secret-list-other-vault.json"},
		}, keys: []credhelper.Key{{Key: "other-vault/db-password"}}},
		{name: "azure no login", h: Azure, calls: []fakeCall{
			{Args: []string{"keyvault", "list", "--output=json"}, StderrFile: "az/stderr-no-login.txt", Code: 1},
		}, code: exitNeedsLogin},
		{name: "1password", h: OnePassword, code: exitBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t, c.calls...)
			a := f.run(t, c.h, verbList, "")
			if a.code != c.code {
				t.Fatalf("exit %d, want %d; stderr %q", a.code, c.code, a.stderr)
			}
			for _, call := range f.calls(t) {
				if !slices.ContainsFunc(c.calls, func(fc fakeCall) bool { return slices.Equal(fc.Args, call.Args) }) {
					t.Errorf("unexpected call %q", call.Args)
				}
			}
			if c.code != exitOK {
				return
			}
			keys, err := credhelper.ParseListOutput([]byte(a.stdout))
			if err != nil {
				t.Fatalf("output %q: %v", a.stdout, err)
			}
			if !slices.Equal(keys, c.keys) {
				t.Errorf("keys %+v, want %+v", keys, c.keys)
			}
		})
	}
}

func TestListRequest(t *testing.T) {
	f := newFake(t, fakeCall{Args: []string{"secretsmanager", "list-secrets", "--output=json", "--max-items=10000"}, StdoutFile: "aws/list.json"})
	for _, req := range []string{"", "\n", `{"version":1}`} {
		if a := f.run(t, AWS, verbList, req); a.code != exitOK {
			t.Errorf("request %q: exit %d, stderr %q", req, a.code, a.stderr)
		}
	}
	for _, req := range []string{`{"version":2}`, `[1]`, `{"version":1} x`} {
		if a := f.run(t, AWS, verbList, req); a.code != exitBadRequest {
			t.Errorf("request %q: exit %d, stderr %q", req, a.code, a.stderr)
		}
	}
}

func TestBadRequest(t *testing.T) {
	cases := []struct {
		name, request string
	}{
		{"not JSON", "op://a/b/c"},
		{"no version", `{"key":"op://a/b/c"}`},
		{"version 2", `{"version":2,"key":"op://a/b/c"}`},
		{"no key", `{"version":1}`},
		{"empty key", `{"version":1,"key":""}`},
		{"control character", `{"version":1,"key":"op://a/b/c\u0007"}`},
		{"long key", getRequest("op://a/b/" + strings.Repeat("c", maxKeyLen))},
		{"two objects", `{"version":1,"key":"op://a/b/c"}{}`},
		{"too large", `{"version":1,"key":"op://a/b/c","x":"` + strings.Repeat("x", maxRequest) + `"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			a := f.run(t, OnePassword, verbGet, c.request)
			if a.code != exitBadRequest {
				t.Fatalf("exit %d; stderr %q", a.code, a.stderr)
			}
			if strings.Contains(a.stderr, "op://a/b/c") {
				t.Errorf("stderr %q has the key", a.stderr)
			}
			if len(f.calls(t)) != 0 {
				t.Error("the helper ran the tool")
			}
		})
	}
	// A field that this version does not know is ignored.
	f := newFake(t, fakeCall{Args: []string{"read", "--", "op://a/b/c"}, Stdout: "v\n"})
	if a := f.run(t, OnePassword, verbGet, `{"version":1,"key":"op://a/b/c","later":true}`); a.code != exitOK {
		t.Errorf("unknown field: exit %d, stderr %q", a.code, a.stderr)
	}
}

func TestBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"get", "x"}, {"delete"}, {"--help"}} {
		var stdout, stderr strings.Builder
		code := Run(context.Background(), AWS, args, strings.NewReader(""), &stdout, &stderr, nil)
		if code != exitBadRequest || stdout.Len() != 0 || !strings.Contains(stderr.String(), "sandpit-credential-aws") {
			t.Errorf("args %q: exit %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestToolNotInstalled(t *testing.T) {
	h := *AWS
	h.Tool = "sandpit-test-no-such-tool"
	for _, verb := range []string{verbGet, verbList} {
		a := runHelper(context.Background(), &h, verb, getRequest("e2e/plain"), []string{"PATH=" + t.TempDir(), "HOME=" + t.TempDir()})
		if a.code != exitFailed || !strings.Contains(a.stderr, "is not installed") || !strings.Contains(a.stderr, "PATH") {
			t.Errorf("%s: exit %d, stderr %q", verb, a.code, a.stderr)
		}
	}
}

func TestFindTool(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test uses Unix modes")
	}
	dir1, dir2, home := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(p string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir1, "tool-a"), 0o644) // not executable
	write(filepath.Join(dir2, "tool-a"), 0o755)
	if err := os.Mkdir(filepath.Join(dir1, "tool-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(home, ".local", "bin", "tool-b"), 0o755)

	pathList := strings.Join([]string{"", "relative", dir1, dir2}, string(os.PathListSeparator))
	if p, ok := findTool("tool-a", pathList, home, ""); !ok || p != filepath.Join(dir2, "tool-a") {
		t.Errorf("tool-a: %q %v", p, ok)
	}
	if p, ok := findTool("tool-b", pathList, home, ""); !ok || p != filepath.Join(home, ".local", "bin", "tool-b") {
		t.Errorf("tool-b in the home folder: %q %v", p, ok)
	}
	if _, ok := findTool("tool-b", pathList, "relative-home", ""); ok {
		t.Error("tool-b found with a home folder that is not absolute")
	}
	if _, ok := findTool("tool-dir", pathList, home, ""); ok {
		t.Error("a folder is not a tool")
	}
	if got := windowsExts(".COM;.EXE;bad;;.Cmd"); !slices.Equal(got, []string{".com", ".exe", ".cmd"}) {
		t.Errorf("windowsExts = %q", got)
	}
	if got := windowsExts(""); len(got) == 0 {
		t.Error("windowsExts of an empty PATHEXT is empty")
	}
}

func TestToolEnv(t *testing.T) {
	got := toolEnv([]string{"A=1", "AWS_PAGER=less", "B=2", "noequals"}, []string{"AWS_PAGER=", "C=3"})
	want := []string{"A=1", "B=2", "noequals", "AWS_PAGER=", "C=3"}
	if !slices.Equal(got, want) {
		t.Errorf("toolEnv = %q, want %q", got, want)
	}
	if getenv([]string{"PATH=/a", "PATH=/b"}, "PATH") != "/b" {
		t.Error("getenv does not use the last value")
	}
}

func TestTimeout(t *testing.T) {
	f := newFake(t, fakeCall{Args: []string{"read", "--", "op://a/b/c"}, Stdout: "late\n", Sleep: time.Minute})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	a := runHelper(ctx, OnePassword, verbGet, getRequest("op://a/b/c"), f.env())
	if a.code != exitFailed || !strings.Contains(a.stderr, "did not answer in time") {
		t.Errorf("exit %d, stderr %q", a.code, a.stderr)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("the run took %v", d)
	}
}

func TestOutputLimits(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", maxToolOutput+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(large, []byte(strings.Repeat("y", maxValueSize+1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		file   string
		stderr string
	}{
		{"tool output", big, "larger than"},
		{"value", large, "larger than 65536 bytes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, fakeCall{Args: []string{"read", "--", "op://a/b/c"}, StdoutFile: c.file})
			a := f.run(t, OnePassword, verbGet, getRequest("op://a/b/c"))
			if a.code != exitFailed || !strings.Contains(a.stderr, c.stderr) {
				t.Errorf("exit %d, stderr %q", a.code, a.stderr)
			}
			if strings.Contains(a.stderr, "xxxx") || strings.Contains(a.stderr, "yyyy") {
				t.Errorf("stderr %q has the output", a.stderr)
			}
		})
	}
}

// TestFailureHidesOutput checks that a failed tool that writes a value to
// stdout does not put the value in the error text.
func TestFailureHidesOutput(t *testing.T) {
	f := newFake(t, fakeCall{Args: []string{"read", "--", "op://a/b/c"}, Stdout: "s3cr3t-value-ZQX\n",
		Stderr: "error: cannot finish\n", Code: 1})
	a := f.run(t, OnePassword, verbGet, getRequest("op://a/b/c"))
	if a.code != exitFailed || a.stdout != "" || strings.Contains(a.stderr, "ZQX") {
		t.Errorf("exit %d, stdout %q, stderr %q", a.code, a.stdout, a.stderr)
	}
}

func TestSummary(t *testing.T) {
	tl := &tool{h: Vault, hide: []string{"secret/app/db", "secret", "app", "db", "a"}}
	cases := []struct{ stderr, want string }{
		{"", ""},
		{"\n\n", ""},
		{"one line", "one line"},
		{"Error making API request.\n\nURL: GET http://x/v1/secret/app/db\nCode: 403.\n", "Error making API request. ... Code: 403."},
		{"first\nlast", "last"},
		{"ERROR: x\x1b[31m\u202e", "ERROR: x [31m"},
		{"error at secret/app/db and secret/app", "error at [hidden] and [hidden]/[hidden]"},
		{strings.Repeat("e", 1000), strings.Repeat("e", maxSummary) + "..."},
		// A short part goes only where it is a full word.
		{"Error listing db/: a is not here", "Error listing [hidden]/: [hidden] is not here"},
		{"dbx, xdb, db_1 and a1 stay", "dbx, xdb, db_1 and a1 stay"},
		{"db", "[hidden]"},
	}
	for _, c := range cases {
		if got := tl.summary([]byte(c.stderr)); got != c.want {
			t.Errorf("summary(%q) = %q, want %q", c.stderr, got, c.want)
		}
	}
}

func TestReplaceWord(t *testing.T) {
	cases := []struct{ s, p, want string }{
		{"", "ab", ""},
		{"ab", "ab", "[hidden]"},
		{"ab ab", "ab", "[hidden] [hidden]"},
		{"abab", "ab", "abab"},
		{"xab ab abx", "ab", "xab [hidden] abx"},
		{"é-ab-é", "ab", "é-[hidden]-é"},
		{"éab", "ab", "éab"},
		{"/-/", "-", "/[hidden]/"},
		{"a-b", "-", "a-b"},
	}
	for _, c := range cases {
		if got := replaceWord(c.s, c.p); got != c.want {
			t.Errorf("replaceWord(%q, %q) = %q, want %q", c.s, c.p, got, c.want)
		}
	}
}

// TestStderrCut checks that the summary drops the last line of a stderr
// that the limit cut, because that line can have the start of a key.
func TestStderrCut(t *testing.T) {
	stderr := strings.Repeat("x", maxToolStderr-20) + "\nError reading secret/app/database: denied\n"
	f := newFake(t, fakeCall{Args: []string{"kv", "get", "-format=json", "-field=password", "--", "secret/app/database"},
		Stderr: stderr, Code: 1})
	a := f.run(t, Vault, verbGet, getRequest("secret/app/database#password"))
	if a.code != exitFailed {
		t.Fatalf("exit %d; stderr %q", a.code, a.stderr)
	}
	if strings.Contains(a.stderr, "secre") || strings.Contains(a.stderr, "Error reading") {
		t.Errorf("stderr %q has the line that the limit cut", a.stderr)
	}
}

func TestCheckBatchArgs(t *testing.T) {
	safe := []string{"keyvault", "secret", "show", "--vault-name=myvault", "--name=tok", "--output=json"}
	for _, path := range []string{`C:\az\az.cmd`, `C:\gcloud\gcloud.CMD`, "/x/tool.bat", "/usr/bin/az", `C:\op\op.exe`} {
		if err := checkBatchArgs(path, safe); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	for _, bad := range []string{"a&b", "a|b", "a<b", "a>b", "a^b", "a%PATH%", "a!b!", `a"b`, "a(b)"} {
		args := append(slices.Clone(safe), "--name="+bad)
		err := checkBatchArgs(`C:\az\az.cmd`, args)
		var f *failure
		if !errors.As(err, &f) || f.code != exitBadRequest {
			t.Errorf("%q: %v", bad, err)
			continue
		}
		if strings.Contains(err.Error(), bad) {
			t.Errorf("the error %q has the argument", err)
		}
		if err := checkBatchArgs(`C:\op\op.exe`, args); err != nil {
			t.Errorf("%q for a program: %v", bad, err)
		}
	}
}

func TestValueAnswer(t *testing.T) {
	for _, v := range []string{"x", "a\"b\\c\n\t<>&\u2028", strings.Repeat("z", maxValueSize), "\u00e9\U0001F600"} {
		data, err := valueAnswer([]byte(v))
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		got, err := credhelper.ParseGetOutput(data)
		if err != nil || string(got.Data) != v {
			t.Errorf("%q: %q %v", v, got.Data, err)
		}
	}
	for _, v := range []string{"", strings.Repeat("z", maxValueSize+1), "\xff"} {
		if _, err := valueAnswer([]byte(v)); err == nil {
			t.Errorf("%q: no error", v)
		}
	}
}

func TestListAnswer(t *testing.T) {
	var keys []Key
	keys = append(keys, Key{Key: "dup"}, Key{Key: "dup", Description: "second"}, Key{Key: ""},
		Key{Key: "bad\x00key"}, Key{Key: "desc", Description: strings.Repeat("d", 1000) + "\x07"})
	for i := range maxListKeys + 10 {
		keys = append(keys, Key{Key: fmt.Sprintf("k%05d", i)})
	}
	data := listAnswer(keys)
	if len(data) > maxOutput {
		t.Fatalf("answer of %d bytes", len(data))
	}
	got, err := credhelper.ParseListOutput(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxListKeys {
		t.Errorf("%d keys", len(got))
	}
	if got[0] != (credhelper.Key{Key: "dup"}) || got[1].Key != "desc" || len(got[1].Description) > maxDescription {
		t.Errorf("first keys %+v", got[:2])
	}
	// Long keys: the answer stops before maxOutput.
	keys = nil
	for i := range 2000 {
		keys = append(keys, Key{Key: fmt.Sprintf("%04d", i) + strings.Repeat("\u2603", 1300), Description: strings.Repeat("d", 200)})
	}
	data = listAnswer(keys)
	if len(data) > maxOutput {
		t.Fatalf("answer of %d bytes", len(data))
	}
	if _, err := credhelper.ParseListOutput(data); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeBase64(t *testing.T) {
	for _, s := range []string{"-_8gaGVsbG8-Pw==", "+/8gaGVsbG8+Pw==", "-_8gaGVsbG8-Pw", "+/8gaGVsbG8+Pw"} {
		b, ok := decodeBase64(s)
		if !ok || string(b) != "\xfb\xff hello>?" {
			t.Errorf("%q: %q %v", s, b, ok)
		}
	}
	if _, ok := decodeBase64("not base64!"); ok {
		t.Error("no error for bad base64")
	}
}

// TestRunner runs the helper aws as a program through credhelper.Runner,
// as the daemon does.
func TestRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test uses Unix modes")
	}
	f := newFake(t,
		fakeCall{Args: []string{"secretsmanager", "get-secret-value", "--secret-id=e2e/json", "--output=json"}, StdoutFile: "aws/get-json.json"},
		fakeCall{Args: []string{"secretsmanager", "get-secret-value", "--secret-id=e2e/nope", "--output=json"}, StderrFile: "aws/stderr-not-found.txt", Code: 255},
		fakeCall{Args: []string{"secretsmanager", "list-secrets", "--output=json", "--max-items=10000"}, StdoutFile: "aws/list.json"},
	)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	copyTestBinary(t, filepath.Join(dir, AWS.Program()))
	t.Setenv("PATH", f.dir)
	t.Setenv(envFakeScenario, f.scenario)
	r := credhelper.NewRunner(credhelper.Options{Config: func() credhelper.Config {
		return credhelper.Config{Dirs: []string{dir}, PassEnv: []string{envFakeScenario}}
	}})
	ctx := context.Background()
	v, err := r.Get(ctx, "aws", "e2e/json#api_key")
	if err != nil {
		t.Fatal(err)
	}
	if string(v.Data) != "k1" {
		t.Errorf("value %q", v.Data)
	}
	_, err = r.Get(ctx, "aws", "e2e/nope")
	if !errors.Is(err, credhelper.ErrNotFound) {
		t.Errorf("missing secret: %v", err)
	}
	keys, err := r.List(ctx, "aws")
	if err != nil || len(keys) != 3 {
		t.Errorf("list: %+v %v", keys, err)
	}
	info, err := r.Version(ctx, "aws")
	if err != nil || info.Name != "aws" {
		t.Errorf("version: %+v %v", info, err)
	}
	// The tool got the marker of the daemon and the key only in argv.
	for _, call := range f.calls(t) {
		if !slices.Contains(call.Env, credhelper.EnvMarker+"=1") {
			t.Errorf("the tool has no %s", credhelper.EnvMarker)
		}
	}
}

// copyTestBinary copies the test binary to dst with mode 0755.
func copyTestBinary(t *testing.T, dst string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, src); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dst, 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestFixtures checks that the parsers accept each JSON file in testdata.
func TestFixtures(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "*", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !json.Valid(data) {
			t.Errorf("%s is not valid JSON", p)
		}
	}
}
