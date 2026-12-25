package cli

import (
	"slices"
	"strings"
	"testing"
)

func TestParseEnvFile(t *testing.T) {
	file := "\ufeff# keys\n" +
		"ANTHROPIC_API_KEY=sk-ant-1\r\n" +
		"  export OPENAI_API_KEY = sk-2  # the key\n" +
		"SINGLE='a $HOME \\n b' # note\n" +
		"DOUBLE=\"a\\nb \\\"c\\\" \\$X\"\n" +
		"PEM=\"-----BEGIN\nline=2\n-----END\"\n" +
		"AFTER=x#y\n" +
		"REF=${OTHER}\n" +
		"CMD=\"$(pass show x)\"\n" +
		"PRICE=5$\n" +
		"VAULT=op://vault/item/field\n" +
		"EMPTY=\n" +
		"HASH=#c\n" +
		"no value here\n" +
		"BAD-NAME=x\n" +
		"JUNK='a' b\n" +
		"SINGLE=last\n" +
		"OPEN=\"never closed\n" +
		"END=1"
	vars, bad := parseEnvFile([]byte(file))
	var got []string
	for _, v := range vars {
		s := v.name + "=" + v.value
		if v.note != "" {
			s = v.name + "!" + v.note
		}
		got = append(got, s)
	}
	want := []string{
		"ANTHROPIC_API_KEY=sk-ant-1", "OPENAI_API_KEY=sk-2", "SINGLE=last", "DOUBLE=a\nb \"c\" $X",
		"PEM=-----BEGIN\nline=2\n-----END", "AFTER=x#y", "REF!it uses another variable or a command", "CMD!it uses another variable or a command",
		"PRICE=5$", "VAULT!it is a reference to a password manager", "EMPTY=", "HASH=", "END=1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("variables:\n%q\nwant:\n%q", got, want)
	}
	if want := []int{16, 17, 18, 20}; !slices.Equal(bad, want) {
		t.Errorf("bad lines = %v, want %v", bad, want)
	}
	if got := linesText(bad); got != "lines 16, 17, 18, 20" {
		t.Errorf("text = %q", got)
	}
	if got := linesText([]int{1, 2, 3, 4, 5, 6, 7}); got != "lines 1, 2, 3, 4, 5, and 2 more" {
		t.Errorf("text = %q", got)
	}
}

func FuzzParseEnvFile(f *testing.F) {
	for _, s := range []string{"A=1\nB='x\ny'\n", "export A=\"\\\"\n\"\n", "=", "A=\"", "A='", "A=\"\\", "\ufeffA=$", "A=\n\n\n#"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		vars, bad := parseEnvFile([]byte(s))
		lines := strings.Count(s, "\n") + 1
		if len(vars)+len(bad) > lines {
			t.Fatalf("%d variables and %d bad lines in %d lines", len(vars), len(bad), lines)
		}
		seen := map[string]bool{}
		for _, v := range vars {
			if !validEnvName(v.name) || seen[v.name] {
				t.Fatalf("bad or double name %q", v.name)
			}
			seen[v.name] = true
			if strings.ContainsRune(v.value, 0) {
				t.Fatalf("a NUL in %q", v.name)
			}
		}
		last := 0
		for _, n := range bad {
			if n <= last || n > lines {
				t.Fatalf("bad lines %v of %d", bad, lines)
			}
			last = n
		}
	})
}
