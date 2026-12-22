package oauth

import (
	"strings"
	"testing"
)

func TestPKCE(t *testing.T) {
	// The example of RFC 7636, appendix B.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := PKCEChallenge(verifier); got != challenge {
		t.Fatalf("PKCEChallenge = %q, want %q", got, challenge)
	}
	if !CheckPKCE(verifier, challenge) {
		t.Fatal("CheckPKCE is false for the RFC example")
	}
	if CheckPKCE(verifier, challenge[:42]+"x") || CheckPKCE(verifier+"x", challenge) || CheckPKCE("short", PKCEChallenge("short")) {
		t.Fatal("CheckPKCE is true for a bad pair")
	}
	v, c := NewPKCE()
	if len(v) != 43 || !ValidVerifier(v) || !CheckPKCE(v, c) {
		t.Fatalf("NewPKCE = %q, %q", v, c)
	}
	if v2, _ := NewPKCE(); v2 == v {
		t.Fatal("two verifiers are the same")
	}
	for _, bad := range []string{"", strings.Repeat("a", 42), strings.Repeat("a", 129), strings.Repeat("a", 42) + "+", strings.Repeat("a", 42) + " "} {
		if ValidVerifier(bad) {
			t.Errorf("ValidVerifier(%q) is true", bad)
		}
	}
	if !ValidVerifier(strings.Repeat("aZ9-._~", 19)[:128]) {
		t.Error("ValidVerifier is false for 128 unreserved characters")
	}
}

func TestNewState(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		s := NewState()
		if len(s) != 43 || strings.Trim(s, alphanumeric+"-_") != "" {
			t.Fatalf("NewState = %q", s)
		}
		if seen[s] {
			t.Fatal("NewState gave a value two times")
		}
		seen[s] = true
	}
}
