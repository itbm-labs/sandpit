package tokens

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// valueRE is the form of a token value.
var valueRE = regexp.MustCompile(`^sandpit_[a-z2-7]{16}_[A-Za-z0-9_-]{43}$`)

// testValue returns a valid token value with the ID id and a secret of 32
// copies of b.
func testValue(id string, b byte) string {
	secret := make([]byte, secretBytes)
	for i := range secret {
		secret[i] = b
	}
	return Prefix + id + "_" + base64.RawURLEncoding.EncodeToString(secret)
}

func TestNewValue(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		id, value, err := newValue()
		if err != nil {
			t.Fatal(err)
		}
		if len(value) != ValueLength || !valueRE.MatchString(value) {
			t.Fatalf("newValue gave a value with a bad form (length %d)", len(value))
		}
		gotID, secret, err := Parse(value)
		if err != nil {
			t.Fatalf("Parse of a new value: %v", err)
		}
		if gotID != id || len(secret) != secretBytes {
			t.Fatalf("Parse gave ID %q and %d secret bytes, want %q and %d", gotID, len(secret), id, secretBytes)
		}
		if seen[id] || seen[value] {
			t.Fatal("newValue gave the same ID or value two times")
		}
		seen[id], seen[value] = true, true
	}
}

func TestParse(t *testing.T) {
	id := "abcdefghijklmn23"
	good := testValue(id, 0x5a)
	gotID, secret, err := Parse(good)
	if err != nil || gotID != id || len(secret) != secretBytes || secret[0] != 0x5a {
		t.Fatalf("Parse(good) = %q, %x, %v", gotID, secret, err)
	}

	// The last character of 43 base64url characters has 2 bits that are
	// not used. A value with one of them set is not canonical.
	const b64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(b64, good[len(good)-1])
	if last < 0 || last&3 != 0 {
		t.Fatalf("the last character of the good value is not canonical")
	}
	nonCanonical := good[:len(good)-1] + string(b64[last|1])
	bad := map[string]string{
		"empty":              "",
		"short":              good[:len(good)-1],
		"long":               good + "A",
		"no prefix":          "xandpit_" + good[len(Prefix):],
		"upper prefix":       "SANDPIT_" + good[len(Prefix):],
		"upper ID":           Prefix + strings.ToUpper(id) + good[len(Prefix)+IDLength:],
		"ID with 0":          Prefix + "abcdefghijklmn20" + good[len(Prefix)+IDLength:],
		"ID with 1":          Prefix + "1bcdefghijklmn23" + good[len(Prefix)+IDLength:],
		"ID with 8":          Prefix + "abcdefghijklmn28" + good[len(Prefix)+IDLength:],
		"ID with dash":       Prefix + "abcdefghijklmn-3" + good[len(Prefix)+IDLength:],
		"no separator":       good[:len(Prefix)+IDLength] + "-" + good[len(Prefix)+IDLength+1:],
		"standard base64":    good[:len(good)-2] + "+/",
		"padding":            good[:len(good)-1] + "=",
		"space":              good[:len(good)-1] + " ",
		"NUL":                good[:len(good)-1] + "\x00",
		"non-canonical tail": nonCanonical,
		"UTF-8":              good[:len(good)-2] + "é",
		"bearer":             "Bearer " + good[:len(good)-7],
	}
	for name, v := range bad {
		t.Run(name, func(t *testing.T) {
			_, _, err := Parse(v)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Parse = %v, want ErrInvalid", err)
			}
			if len(v) > 12 && strings.Contains(err.Error(), v[len(v)-12:]) {
				t.Fatalf("the error shows a part of the value: %v", err)
			}
		})
	}
}

func TestExpiryFromSeconds(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	maxSeconds := int64(MaxExpiry / time.Second)
	for _, tc := range []struct {
		in   *int64
		want time.Duration
		ok   bool
	}{
		{nil, 0, true},
		{n(0), NoExpiry, true},
		{n(1), time.Second, true},
		{n(7776000), DefaultExpiry, true},
		{n(maxSeconds), MaxExpiry, true},
		{n(maxSeconds + 1), 0, false},
		{n(1 << 62), 0, false},
		{n(-1), 0, false},
	} {
		got, err := ExpiryFromSeconds(tc.in)
		if tc.ok != (err == nil) || got != tc.want {
			t.Errorf("ExpiryFromSeconds(%v) = %v, %v; want %v (ok %v)", tc.in, got, err, tc.want, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("ExpiryFromSeconds error %v does not wrap ErrInvalidOptions", err)
		}
	}
}

func TestValidName(t *testing.T) {
	for _, s := range []string{"a", "ci", "laptop-ci", "my_token.2", "0", strings.Repeat("z", MaxNameLength), "...", "-x", "_"} {
		if !validName(s) || checkName(s) != nil {
			t.Errorf("validName(%q) = false", s)
		}
	}
	for _, s := range []string{"", ".", "..", "CI", "a b", "a/b", "a\\b", "é", "a\x00", strings.Repeat("z", MaxNameLength+1), testValue("abcdefghijklmnop", 1)} {
		if validName(s) {
			t.Errorf("validName(%q) = true", s)
		}
		if err := checkName(s); !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("checkName(%q) = %v, want ErrInvalidOptions", s, err)
		}
	}
}

func TestCheckDescription(t *testing.T) {
	for _, s := range []string{"", "CI runner on the build host", "Größe ✓", strings.Repeat("x", MaxDescription)} {
		if err := checkDescription(s); err != nil {
			t.Errorf("checkDescription(%q) = %v", s, err)
		}
	}
	for _, s := range []string{strings.Repeat("x", MaxDescription+1), "a\nb", "a\tb", "\x1b[31mred", "a\u202eb", "\xff", "a\u2028b", "\ufeff"} {
		if err := checkDescription(s); !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("checkDescription(%q) = %v, want ErrInvalidOptions", s, err)
		}
	}
}

func TestCleanRoots(t *testing.T) {
	base := absPath(t, "work")
	other := absPath(t, "other")
	got, err := cleanRoots(ScopeRun, []string{base + string(filepath.Separator), other, filepath.Join(base, "x", ".."), other})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != base || got[1] != other {
		t.Fatalf("cleanRoots = %q, want [%q %q]", got, base, other)
	}
	if got, err := cleanRoots(ScopeRead, nil); got != nil || err != nil {
		t.Fatalf("cleanRoots(read, nil) = %q, %v", got, err)
	}
	if got, err := cleanRoots(ScopeRun, []string{}); got != nil || err != nil {
		t.Fatalf("cleanRoots(run, empty) = %q, %v", got, err)
	}

	tooMany := make([]string, MaxRoots+1)
	for i := range tooMany {
		tooMany[i] = filepath.Join(base, string(rune('a'+i)))
	}
	secretLike := testValue("abcdefghijklmnop", 7)
	for name, tc := range map[string]struct {
		scope Scope
		roots []string
	}{
		"read scope":   {ScopeRead, []string{base}},
		"admin scope":  {ScopeAdmin, []string{base}},
		"relative":     {ScopeRun, []string{"work"}},
		"empty":        {ScopeRun, []string{""}},
		"control":      {ScopeRun, []string{base + "\n"}},
		"too long":     {ScopeRun, []string{base + strings.Repeat("a", MaxRootLength)}},
		"too many":     {ScopeRun, tooMany},
		"token value":  {ScopeRun, []string{secretLike}},
		"bad UTF-8":    {ScopeRun, []string{base + "\xff"}},
		"bidi control": {ScopeRun, []string{base + "\u202e"}},
	} {
		_, err := cleanRoots(tc.scope, tc.roots)
		if !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("%s: cleanRoots = %v, want ErrInvalidOptions", name, err)
			continue
		}
		if strings.Contains(err.Error(), secretLike[len(Prefix):]) {
			t.Errorf("%s: the error shows the root: %v", name, err)
		}
	}
}

func TestTokenExpired(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if (Token{}).Expired(now) {
		t.Error("a token with no expiry time expired")
	}
	tok := Token{ExpiresAt: now}
	if !tok.Expired(now) || !tok.Expired(now.Add(time.Second)) || tok.Expired(now.Add(-time.Nanosecond)) {
		t.Error("Expired is wrong at the expiry time")
	}
}

// absPath returns an absolute path for name in a temporary folder.
func absPath(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(t.TempDir(), name)
}
