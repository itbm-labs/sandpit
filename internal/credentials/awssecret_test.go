package credentials

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// awsSecretErrors are the fixed errors of ParseAWSSecret and
// EncodeAWSSecret.
var awsSecretErrors = []error{
	errAWSSecretSize, errAWSSecretJSON, errAWSSecretVersion, errAWSKeyIDMissing,
	errAWSKeyIDBad, errAWSSecretKeyMiss, errAWSSecretKeyBad, errAWSSessionTokenBad,
	errAWSExpirationBad,
}

const testToken = "IQoJb3JpZ2luX2VjEXAMPLE//////////wEaCXVzLWVhc3QtMSJHMEUCIQDEXAMPLE+TOKEN="

func TestParseAWSSecret(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want AWSSecret
	}{
		{
			"long-term key",
			`{"Version": 1, "AccessKeyId": "` + docKeyID + `", "SecretAccessKey": "` + docSecret + `"}`,
			AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret},
		},
		{
			"aws configure export-credentials",
			"\n  {\n    \"Version\": 1,\n    \"AccessKeyId\": \"ASIAIOSFODNN7EXAMPLE\",\n    \"SecretAccessKey\": \"" + docSecret +
				"\",\n    \"SessionToken\": \"" + testToken + "\",\n    \"Expiration\": \"2025-01-02T15:04:05+00:00\"\n  }\n",
			AWSSecret{AccessKeyID: "ASIAIOSFODNN7EXAMPLE", SecretAccessKey: docSecret, SessionToken: testToken,
				Expiration: time.Date(2025, 1, 2, 15, 4, 5, 0, time.UTC)},
		},
		{
			"other fields, null and an offset",
			`{"Version":1.0,"AccessKeyId":"` + docKeyID + `","SecretAccessKey":"` + docSecret +
				`","SessionToken":null,"Expiration":"2025-01-02T17:04:05.5+02:00","AccountId":"111122223333","Extra":{"a":[1,2]}}`,
			AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret,
				Expiration: time.Date(2025, 1, 2, 15, 4, 5, 500_000_000, time.UTC)},
		},
		{
			"empty session token",
			`{"Version":1,"AccessKeyId":"` + docKeyID + `","SecretAccessKey":"` + docSecret + `","SessionToken":""}`,
			AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret},
		},
		{
			"escaped characters",
			`{"Version":1,"AccessKeyId":"AKIAIOSFODNN7EXAMPLE","SecretAccessKey":"wJalrXUtnFEMI\/K7MDENG\/bPxRfiCYEXAMPLEKEY"}`,
			AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret},
		},
	}
	for _, tc := range cases {
		got, err := ParseAWSSecret([]byte(tc.in))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got.AccessKeyID != tc.want.AccessKeyID || got.SecretAccessKey != tc.want.SecretAccessKey ||
			got.SessionToken != tc.want.SessionToken || !got.Expiration.Equal(tc.want.Expiration) {
			t.Errorf("%s: wrong value", tc.name)
		}
		if got.Expiration.Location() != time.UTC {
			t.Errorf("%s: the expiration is not in UTC", tc.name)
		}
	}
}

func TestParseAWSSecretErrors(t *testing.T) {
	const key, secret = `"AccessKeyId":"AKIAIOSFODNN7EXAMPLE"`, `"SecretAccessKey":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"`
	obj := func(parts ...string) string { return "{" + strings.Join(parts, ",") + "}" }
	cases := []struct {
		in   string
		want error
	}{
		{"", errAWSSecretJSON},
		{"   ", errAWSSecretJSON},
		{"AKIAIOSFODNN7EXAMPLE:wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", errAWSSecretJSON},
		{`["Version", 1]`, errAWSSecretJSON},
		{`{"Version":1,` + key + `,` + secret, errAWSSecretJSON},
		{obj(`"Version":1`, key, secret) + `{}`, errAWSSecretJSON},
		{obj(`"Version":1`, key, secret) + ` x`, errAWSSecretJSON},
		{obj(key, secret), errAWSSecretVersion},
		{obj(`"Version":2`, key, secret), errAWSSecretVersion},
		{obj(`"Version":"1"`, key, secret), errAWSSecretVersion},
		{obj(`"Version":null`, key, secret), errAWSSecretVersion},
		{obj(`"version":1`, key, secret), errAWSSecretVersion},
		{obj(`"Version":1`, secret), errAWSKeyIDMissing},
		{obj(`"Version":1`, `"AccessKeyId":""`, secret), errAWSKeyIDMissing},
		{obj(`"Version":1`, `"AccessKeyId":null`, secret), errAWSKeyIDMissing},
		{obj(`"Version":1`, `"accesskeyid":"AKIAIOSFODNN7EXAMPLE"`, secret), errAWSKeyIDMissing},
		{obj(`"Version":1`, `"AccessKeyId":12345678901234567890`, secret), errAWSKeyIDBad},
		{obj(`"Version":1`, `"AccessKeyId":"AKIA-IOSFODNN7EXAMPLE"`, secret), errAWSKeyIDBad},
		{obj(`"Version":1`, `"AccessKeyId":"AKIAIOSFODNN7EXAMPLE "`, secret), errAWSKeyIDBad},
		{obj(`"Version":1`, `"AccessKeyId":"AKIASHORT"`, secret), errAWSKeyIDBad},
		{obj(`"Version":1`, `"AccessKeyId":"`+strings.Repeat("A", 129)+`"`, secret), errAWSKeyIDBad},
		{obj(`"Version":1`, key), errAWSSecretKeyMiss},
		{obj(`"Version":1`, key, `"SecretAccessKey":""`), errAWSSecretKeyMiss},
		{obj(`"Version":1`, key, `"SecretAccessKey":["x"]`), errAWSSecretKeyBad},
		{obj(`"Version":1`, key, `"SecretAccessKey":"wJalrXUtnFEMI K7MDENG/bPxRfiCYEXAMPLEKEY"`), errAWSSecretKeyBad},
		{obj(`"Version":1`, key, `"SecretAccessKey":"wJalrXUtnFEMI\nK7MDENG/bPxRfiCYEXAMPLEKEY"`), errAWSSecretKeyBad},
		{obj(`"Version":1`, key, `"SecretAccessKey":"wJalrXUtnFEMIéK7MDENG/bPxRfiCYEXAMPLEKEY"`), errAWSSecretKeyBad},
		{obj(`"Version":1`, key, `"SecretAccessKey":"short"`), errAWSSecretKeyBad},
		{obj(`"Version":1`, key, secret, `"SessionToken":1`), errAWSSessionTokenBad},
		{obj(`"Version":1`, key, secret, `"SessionToken":"a\r\nX-Injected: 1"`), errAWSSessionTokenBad},
		{obj(`"Version":1`, key, secret, `"SessionToken":"`+strings.Repeat("t", maxAWSSessionTokenLen+1)+`"`), errAWSSessionTokenBad},
		{obj(`"Version":1`, key, secret, `"Expiration":"tomorrow"`), errAWSExpirationBad},
		{obj(`"Version":1`, key, secret, `"Expiration":""`), errAWSExpirationBad},
		{obj(`"Version":1`, key, secret, `"Expiration":"2025-01-02T15:04:05"`), errAWSExpirationBad},
		{obj(`"Version":1`, key, secret, `"Expiration":1735830245`), errAWSExpirationBad},
		{obj(`"Version":1`, key, secret, `"Expiration":"0000-01-01T00:00:00Z"`), errAWSExpirationBad},
		{strings.Repeat(" ", secrets.MaxValueSize+1), errAWSSecretSize},
	}
	for _, tc := range cases {
		_, err := ParseAWSSecret([]byte(tc.in))
		if err != tc.want {
			t.Errorf("ParseAWSSecret(%.80q) error = %v, want %v", tc.in, err, tc.want)
		}
		if err != nil {
			for _, s := range []string{"wJalrXUtnFEMI", "IOSFODNN7", "AKIASHORT", "tomorrow", "Injected"} {
				if strings.Contains(err.Error(), s) {
					t.Errorf("the error %q quotes the value", err)
				}
			}
		}
	}
}

func TestEncodeAWSSecret(t *testing.T) {
	s := AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret, SessionToken: testToken,
		Expiration: time.Date(2025, 1, 2, 17, 4, 5, 0, time.FixedZone("x", 2*3600))}
	b, err := EncodeAWSSecret(s)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"Version":1,"AccessKeyId":"AKIAIOSFODNN7EXAMPLE","SecretAccessKey":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",` +
		`"SessionToken":"` + testToken + `","Expiration":"2025-01-02T15:04:05Z"}`
	if string(b) != want {
		t.Errorf("EncodeAWSSecret = %s\nwant %s", b, want)
	}
	got, err := ParseAWSSecret(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessKeyID != s.AccessKeyID || got.SecretAccessKey != s.SecretAccessKey || got.SessionToken != s.SessionToken || !got.Expiration.Equal(s.Expiration) {
		t.Error("the value changed in a round trip")
	}

	b, err = EncodeAWSSecret(docCred)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"Version":1,"AccessKeyId":"AKIAIOSFODNN7EXAMPLE","SecretAccessKey":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}`; string(b) != want {
		t.Errorf("EncodeAWSSecret = %s, want %s", b, want)
	}

	for _, tc := range []struct {
		s    AWSSecret
		want error
	}{
		{AWSSecret{SecretAccessKey: docSecret}, errAWSKeyIDMissing},
		{AWSSecret{AccessKeyID: docKeyID}, errAWSSecretKeyMiss},
		{AWSSecret{AccessKeyID: "AKIA IOSFODNN7EXAMPLE", SecretAccessKey: docSecret}, errAWSKeyIDBad},
		{AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret + "\x00"}, errAWSSecretKeyBad},
		{AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret, SessionToken: "a b"}, errAWSSessionTokenBad},
		{AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret, Expiration: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, errAWSExpirationBad},
	} {
		if _, err := EncodeAWSSecret(tc.s); err != tc.want {
			t.Errorf("EncodeAWSSecret error = %v, want %v", err, tc.want)
		}
	}
}

func TestAWSSecretExpired(t *testing.T) {
	now := time.Date(2025, 1, 2, 15, 0, 0, 0, time.UTC)
	if docCred.Expired(now) {
		t.Error("a value with no expiration is expired")
	}
	s := docCred
	s.Expiration = now.Add(time.Minute)
	if s.Expired(now) {
		t.Error("a value that expires later is expired")
	}
	if !s.Expired(now.Add(time.Minute)) || !s.Expired(now.Add(time.Hour)) {
		t.Error("a value is not expired at or after its expiration")
	}
}

// awsSecretTexts returns the forms that a log or an error can give for s.
func awsSecretTexts(s AWSSecret) []string {
	var out []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%10.3f"} {
		out = append(out, fmt.Sprintf(verb, s), fmt.Sprintf(verb, &s), fmt.Sprintf(verb, []AWSSecret{s}))
	}
	out = append(out, fmt.Sprint(s), fmt.Errorf("value %v", s).Error(), fmt.Sprintf("%v", struct{ S AWSSecret }{s}))
	// No time in the records, so that the texts for two values compare.
	opts := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}
	for _, h := range []func(*bytes.Buffer) slog.Handler{
		func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, opts) },
		func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, opts) },
	} {
		var b bytes.Buffer
		slog.New(h(&b)).Info("x", "secret", s, "ptr", &s)
		out = append(out, b.String())
	}
	j, _ := json.Marshal(s)
	jp, _ := json.Marshal(struct{ S AWSSecret }{s})
	out = append(out, string(j), string(jp))
	return out
}

func TestAWSSecretRedacted(t *testing.T) {
	s := AWSSecret{AccessKeyID: docKeyID, SecretAccessKey: docSecret, SessionToken: testToken,
		Expiration: time.Date(2025, 1, 2, 15, 4, 5, 0, time.UTC)}
	for _, text := range awsSecretTexts(s) {
		for _, part := range []string{docKeyID, docSecret, testToken, "IOSFODNN7", "2025"} {
			if strings.Contains(text, part) {
				t.Errorf("%q shows a part of the value", text)
			}
		}
	}
	if got := fmt.Sprint(s); got != Redacted {
		t.Errorf("fmt.Sprint = %q, want %q", got, Redacted)
	}
	if got := fmt.Sprintf("%#v", s); got != "credentials.AWSSecret{[redacted]}" {
		t.Errorf("%%#v = %q", got)
	}
	if got, _ := json.Marshal(s); string(got) != "{}" {
		t.Errorf("json.Marshal = %s, want {}", got)
	}
}

// FuzzParseAWSSecret reads any value. An error must be one of the fixed
// errors, so that it quotes nothing. A value that passes must be valid,
// must survive a round trip, and must not show in a log.
func FuzzParseAWSSecret(f *testing.F) {
	for _, s := range []string{
		`{"Version":1,"AccessKeyId":"AKIAIOSFODNN7EXAMPLE","SecretAccessKey":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}`,
		`{"Version":1,"AccessKeyId":"ASIAIOSFODNN7EXAMPLE","SecretAccessKey":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY","SessionToken":"` + testToken + `","Expiration":"2025-01-02T15:04:05+00:00"}`,
		`{"Version":1.0,"AccessKeyId":"AKIAIOSFODNN7EXAMPLE","SecretAccessKey":"x","AccountId":"1"}`,
		`{"Version":2}`,
		`{"Version":1,"AccessKeyId":null,"SecretAccessKey":{}}`,
		`{"Version":1,"AccessKeyId":"AKIA\u0000IOSFODNN7EXAMPLE","SecretAccessKey":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY","Expiration":"9999-12-31T23:59:59.999999999-23:59"}`,
		`[]`, `null`, `{`, `"string"`, "", "\xff\xfe{",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		s, err := ParseAWSSecret(in)
		if err != nil {
			if !slices.Contains(awsSecretErrors, err) {
				t.Fatalf("error %q is not one of the fixed errors", err)
			}
			return
		}
		if s.validate() != nil || s.AccessKeyID == "" || s.SecretAccessKey == "" {
			t.Fatal("ParseAWSSecret returned a value that is not valid")
		}
		if !s.Expiration.IsZero() && s.Expiration.Location() != time.UTC {
			t.Fatal("the expiration is not in UTC")
		}
		enc, err := EncodeAWSSecret(s)
		if err != nil {
			t.Fatalf("EncodeAWSSecret: %v", err)
		}
		s2, err := ParseAWSSecret(enc)
		if err != nil {
			t.Fatalf("parse the encoded value: %v", err)
		}
		if s2.AccessKeyID != s.AccessKeyID || s2.SecretAccessKey != s.SecretAccessKey ||
			s2.SessionToken != s.SessionToken || !s2.Expiration.Equal(s.Expiration) {
			t.Fatal("the value changed in a round trip")
		}
		// A log or an error shows the same text for each value.
		if got, want := awsSecretTexts(s), awsSecretTexts(AWSSecret{}); !slices.Equal(got, want) {
			t.Fatalf("the texts depend on the value:\n%q\n%q", got, want)
		}
	})
}
