package update

import (
	"slices"
	"strings"
	"testing"
)

func TestParseVersion(t *testing.T) {
	for _, s := range []string{"0.1.0", "v0.1.0", "10.20.30", "1.0.0-rc.1", "1.0.0-alpha-1.x"} {
		v, err := ParseVersion(s)
		if err != nil || v.String() != strings.TrimPrefix(s, "v") {
			t.Errorf("ParseVersion(%q) = %q, %v", s, v, err)
		}
	}
	for _, s := range []string{"", "v", "1", "1.2", "1.2.3.4", "01.2.3", "1.2.3-", "1.2.3-a..b", "1.2.3+meta", "1.2.3 ", "1.2.3\n",
		"../1.2.3", "1.2.3/../..", "vv1.2.3", "99999999999999999999.0.0", "1.2.3-" + strings.Repeat("a", 64)} {
		if v, err := ParseVersion(s); err == nil {
			t.Errorf("ParseVersion(%q) = %q, want an error", s, v)
		}
	}
}

func TestCompare(t *testing.T) {
	// The order of https://semver.org/#spec-item-11, and more.
	order := []string{"0.9.9", "0.10.0-rc.1", "0.10.0", "1.0.0-1", "1.0.0-2", "1.0.0-10", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta",
		"1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "2.0.0"}
	for i, a := range order {
		for j, b := range order {
			va, _ := ParseVersion(a)
			vb, _ := ParseVersion(b)
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := va.Compare(vb); got != want {
				t.Errorf("%s compared to %s: %d, want %d", a, b, got, want)
			}
		}
	}
}

func TestRelease(t *testing.T) {
	for build, want := range map[string]bool{
		"0.1.0": true, "0.2.0-rc.1": true, "0.2.0-beta.12": true,
		"0.1.0-dev": false, "0.1.0-3-g0b1cf235e0cf": false, "0.2.0-rc.1-12-gabcdef0": false, "0.1.1-next": false, "": false, "unknown": false,
	} {
		if _, got := Release(build); got != want {
			t.Errorf("Release(%q) = %v, want %v", build, got, want)
		}
	}
}

func FuzzParseVersion(f *testing.F) {
	for _, s := range []string{"0.1.0", "v1.2.3-rc.1", "1.2.3-0.a.-", "x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := ParseVersion(s)
		if err != nil {
			return
		}
		// The version goes into addresses, file names and messages.
		if len(v.String()) > maxVersion || strings.Trim(v.String(), "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ.-") != "" {
			t.Errorf("ParseVersion(%q) = %q", s, v)
		}
		if w, err := ParseVersion(v.String()); err != nil || v.Compare(w) != 0 || !slices.Equal(v.pre, w.pre) {
			t.Errorf("%q does not read back: %v", v, err)
		}
	})
}
