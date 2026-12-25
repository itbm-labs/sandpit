package kits

import (
	"errors"
	"runtime/debug"
	"strings"
	"testing"
)

// TestSpecVersion checks that SpecVersion is the version of the library in
// the build.
func TestSpecVersion(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Skip("no build information")
	}
	for _, d := range info.Deps {
		if d.Path != "github.com/docker/sandbox-kit-spec/v3" {
			continue
		}
		v := d.Version
		if d.Replace != nil && d.Replace.Version != "" {
			v = d.Replace.Version
		}
		if v != "v"+SpecVersion {
			t.Errorf("SpecVersion = %q, but the build uses %s", SpecVersion, v)
		}
		return
	}
	t.Error("the build does not use the Kit Specification library")
}

func TestLimits(t *testing.T) {
	if MaxDescriptorBytes != 512<<10 || WarnDescriptorBytes != 64<<10 {
		t.Errorf("descriptor limits %d and %d", MaxDescriptorBytes, WarnDescriptorBytes)
	}
	if Inventory.Layers != MaxLayers || MaxKitLayers > MaxLayers {
		t.Errorf("layer limits: inventory %d, kit %d, composition %d", Inventory.Layers, MaxKitLayers, MaxLayers)
	}
	if MaxKitBytes > MaxCompositionBytes {
		t.Errorf("MaxKitBytes %d > MaxCompositionBytes %d", MaxKitBytes, MaxCompositionBytes)
	}
	if MaxStateBytes != 1<<20 {
		t.Errorf("MaxStateBytes = %d", MaxStateBytes)
	}
	if MaxFiles <= 0 || MaxFileBytes <= 0 || MaxHooks <= 0 {
		t.Errorf("lifecycle limits %d, %d, %d", MaxFiles, MaxFileBytes, MaxHooks)
	}
}

func TestError(t *testing.T) {
	cause := errors.New("cause")
	err := wrapError(ReasonTooLarge, cause, nil)
	var e *Error
	if !errors.As(err, &e) || e.ErrorReason() != ReasonTooLarge || !errors.Is(err, cause) {
		t.Errorf("wrapError = %#v", err)
	}
	// wrapError keeps an Error of this package.
	inner := errorf(ReasonCapabilityUnsupported, "inner")
	if got := wrapError(ReasonInvalid, inner, nil); got != inner {
		t.Errorf("wrapError replaced an *Error: %v", got)
	}
	if got := errorf(ReasonInvalid, "a\nb\u202ec"); got.Error() != "a b c" {
		t.Errorf("errorf = %q", got)
	}
}

func TestRedact(t *testing.T) {
	tests := []struct {
		msg    string
		values []string
		want   string
	}{
		{"value secret1 here", []string{"secret1"}, "value <value> here"},
		{`value "line\nnext" here`, []string{"line\nnext"}, `value "<value>" here`},
		{`value "say \"hi\"" here`, []string{`say "hi"`}, `value "<value>" here`},
		{"short abc stays", []string{"abc"}, "short abc stays"},
		{"none", nil, "none"},
	}
	for _, tt := range tests {
		if got := redact(tt.msg, tt.values); got != tt.want {
			t.Errorf("redact(%q) = %q, want %q", tt.msg, got, tt.want)
		}
	}
}

func TestCleanText(t *testing.T) {
	tests := []struct {
		in   string
		max  int
		want string
	}{
		{"plain", 100, "plain"},
		{"a\x00b\tc d e\u200ff", 100, "a b c d e f"},
		{"bad \xff utf8", 100, "bad   utf8"},
		{"  trim  ", 100, "trim"},
		{"abcdef", 3, "abc..."},
		{"ééé", 3, "é..."},
	}
	for _, tt := range tests {
		got := cleanText(tt.in, tt.max)
		if got != tt.want {
			t.Errorf("cleanText(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
		}
		if !plainText(got) {
			t.Errorf("cleanText(%q) = %q is not plain", tt.in, got)
		}
	}
	if got := cleanText(strings.Repeat("x", maxErrText*2), maxErrText); len(got) > maxErrText+3 {
		t.Errorf("cleanText gave %d bytes", len(got))
	}
}
