package builtin

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/credhelper"
)

// FuzzParseRequest checks that parseRequest does not panic, accepts only
// protocol version 1 and never puts the request in an error.
func FuzzParseRequest(f *testing.F) {
	for _, s := range []string{
		`{"version":1,"key":"op://a/b/c"}`, `{"version":1}`, `{"version":2,"key":"x"}`, `{"key":"x"}`,
		`{"version":1,"key":"x"} {}`, `[]`, `null`, `{"version":1.5}`, `{"version":1,"key":null}`, "",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := parseRequest(data)
		if err != nil {
			// An error text has no "{", so a request with "{" must not be
			// in it.
			if bytes.ContainsRune(data, '{') && strings.Contains(err.Error(), string(data)) {
				t.Errorf("the error %q has the request", err)
			}
			return
		}
		if r.Version == nil || *r.Version != protocolVersion {
			t.Errorf("accepted version %v", r.Version)
		}
	})
}

// FuzzParseKey checks the key parsers of all helpers: no panic, no key in
// an error, and an accepted key gives arguments that a tool cannot read as
// an option.
func FuzzParseKey(f *testing.F) {
	for _, s := range []string{
		"op://Private/GitHub/token", "op://a/b/c/d?attribute=otp", "op://a//c",
		"secret/app/db#password", "secret/../x#f", "-x#f",
		"e2e/json#api_key", "arn:aws:secretsmanager:eu-west-2:123456789012:secret:x-AbCdEf", "arn:aws:s3:::b",
		"projects/p/secrets/s", "projects/p/locations/europe-west2/secrets/s/versions/latest", "projects/p/secrets/s/versions/-1",
		"myvault/tok", "myvault/tok/0123456789abcdef0123456789abcdef", "my_vault/x",
		"op://~/b/c", "secret/~#f", "~", "projects/~/secrets/s", "my~vault/x",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, key string) {
		// An error text is fixed. A key with a character that no error
		// text has must not be in the error.
		noKey := func(err error) {
			if err != nil && strings.ContainsAny(key, "~|^\x01") && strings.Contains(err.Error(), key) {
				t.Errorf("the error %q has the key", err)
			}
		}
		if parts, err := parseOPKey(key); err == nil {
			if !strings.HasPrefix(key, opPrefix) || len(parts) < 3 {
				t.Errorf("1password accepted %q", key)
			}
		} else {
			noKey(err)
		}
		if path, field, err := parseVaultKey(key); err == nil {
			if path == "" || field == "" || strings.HasPrefix(path, "-") || path+"#"+field != key {
				t.Errorf("vault accepted %q as %q %q", key, path, field)
			}
		} else {
			noKey(err)
		}
		if k, err := parseAWSKey(key); err == nil {
			if !awsNameRE.MatchString(k.id) && !awsARNRE.MatchString(k.id) || strings.Contains(k.id, "#") {
				t.Errorf("aws accepted %q as the secret %q", key, k.id)
			}
		} else {
			noKey(err)
		}
		if k, err := parseGCPKey(key); err == nil {
			for _, p := range []string{k.project, k.secret, k.version} {
				if p == "" {
					t.Errorf("gcp accepted %q with an empty part", key)
				}
			}
			// The version is a positional argument of gcloud.
			if strings.HasPrefix(k.version, "-") {
				t.Errorf("gcp version %q starts with -", k.version)
			}
			// gcloud is a batch file on Windows (see checkBatchArgs).
			if strings.ContainsAny(key, batchSpecial) {
				t.Errorf("gcp accepted %q with a character of batchSpecial", key)
			}
		} else {
			noKey(err)
		}
		if k, err := parseAzureKey(key); err == nil {
			if !azureVaultRE.MatchString(k.vault) || !azureNameRE.MatchString(k.name) {
				t.Errorf("azure accepted %q", key)
			}
			// az is a batch file on Windows (see checkBatchArgs).
			if strings.ContainsAny(key, batchSpecial) {
				t.Errorf("azure accepted %q with a character of batchSpecial", key)
			}
		} else {
			noKey(err)
		}
	})
}

// FuzzParseCLIOutput checks the parsers of the output of the tools: no
// panic, an answer that package credhelper accepts, and no output in an
// error.
func FuzzParseCLIOutput(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join("testdata", "*", "*.json"))
	for _, p := range files {
		if data, err := os.ReadFile(p); err == nil {
			f.Add(data)
		}
	}
	for _, s := range []string{`"x"`, `null`, `{}`, `[]`, `{"payload":{"data":"YWJj","dataCrc32c":"1"}}`,
		`{"SecretBinary":"/w=="}`, `{"value":null}`, `[{"name":"a"},{"id":"https://v/secrets/b"}]`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		check := func(name string, err error) {
			if err == nil {
				return
			}
			if len(data) >= 8 && bytes.ContainsAny(data, "{[") && strings.Contains(err.Error(), string(data)) {
				t.Errorf("%s: the error %q has the output", name, err)
			}
		}
		value := func(name string, v []byte, err error) {
			check(name, err)
			if err != nil {
				return
			}
			out, err := valueAnswer(v)
			if err != nil {
				if len(v) > 0 && len(v) <= maxValueSize && utf8.Valid(v) {
					t.Errorf("%s: valueAnswer of a valid value: %v", name, err)
				}
				return
			}
			got, err := credhelper.ParseGetOutput(out)
			if err != nil || !bytes.Equal(got.Data, v) {
				t.Errorf("%s: credhelper reads %q, %v; want %q", name, got.Data, err, v)
			}
		}
		list := func(name string, keys []Key, err error) {
			check(name, err)
			if err != nil {
				return
			}
			if _, err := credhelper.ParseListOutput(listAnswer(keys)); err != nil {
				t.Errorf("%s: credhelper refuses the answer: %v", name, err)
			}
		}
		v, err := parseVaultValue(data)
		value("vault", v, err)
		v, err = parseAWSValue(data)
		value("aws", v, err)
		v, err = parseGCPValue(data)
		value("gcp", v, err)
		v, err = parseAzureValue(data)
		value("azure", v, err)
		v, err = jsonField(data, "api_key")
		value("field", v, err)

		mounts, err := parseVaultMounts(data)
		check("vault mounts", err)
		for _, m := range mounts {
			if !strings.HasSuffix(m, "/") || strings.HasPrefix(m, "-") || !validKey(m) {
				t.Errorf("vault mount %q", m)
			}
		}
		names, err := parseVaultKeys(data)
		check("vault keys", err)
		for _, n := range names {
			if strings.Contains(n, "#") || !validKey(n) {
				t.Errorf("vault name %q", n)
			}
		}
		keys, err := parseAWSList(data)
		list("aws list", keys, err)
		keys, err = parseGCPList(data)
		list("gcp list", keys, err)
		vaults, err := parseAzureVaults(data)
		check("azure vaults", err)
		for _, name := range vaults {
			if !azureVaultRE.MatchString(name) {
				t.Errorf("azure vault %q", name)
			}
		}
		keys, err = parseAzureSecrets("myvault", data)
		list("azure secrets", keys, err)
		for _, k := range keys {
			if _, err := parseAzureKey(k.Key); err != nil {
				t.Errorf("azure list gives the key %q that get refuses", k.Key)
			}
		}
	})
}
