package workspace

import (
	"bufio"
	"io"
	"os/exec"
	"strings"
	"testing"
)

const (
	id1 = "1111111111111111111111111111111111111111"
	id2 = "2222222222222222222222222222222222222222"
)

func readBundle(s string) (*Bundle, string, error) {
	r := bufio.NewReader(strings.NewReader(s))
	b, err := ReadBundle(r)
	if err != nil {
		return nil, "", err
	}
	rest, _ := io.ReadAll(r)
	return b, string(rest), nil
}

func TestReadBundle(t *testing.T) {
	long := strings.Repeat("subject ", 2000)
	b, rest, err := readBundle("# v2 git bundle\n-" + id1 + " " + long + "\n-" + id2 + "\n" + id2 + " refs/heads/main\n" + id1 + " HEAD\n\nPACK...")
	if err != nil {
		t.Fatal(err)
	}
	if rest != "PACK..." || b.SHA256 || len(b.Prerequisites) != 2 || b.Prerequisites[0] != id1 ||
		len(b.Refs) != 2 || b.Refs[0] != (Ref{Name: "refs/heads/main", Object: id2}) || b.Refs[1].Name != "HEAD" {
		t.Errorf("bundle %+v, rest %q", b, rest)
	}
	sha256 := strings.Repeat("ab", 32)
	b, _, err = readBundle("# v3 git bundle\n@object-format=sha256\n" + sha256 + " refs/heads/main\n\n")
	if err != nil || !b.SHA256 || b.Refs[0].Object != sha256 {
		t.Errorf("bundle of version 3: %+v %v", b, err)
	}
	for name, s := range map[string]string{
		"empty":             "",
		"no bundle":         "PACK\n",
		"version 4":         "# v4 git bundle\n\n",
		"cut":               "# v2 git bundle\n" + id1 + " refs/heads/ma",
		"no end":            "# v2 git bundle\n" + id1 + " refs/heads/main\n",
		"filter":            "# v3 git bundle\n@filter=blob:none\n\n",
		"capability in v2":  "# v2 git bundle\n@object-format=sha1\n\n",
		"late capability":   "# v3 git bundle\n" + id1 + " refs/heads/main\n@object-format=sha256\n\n",
		"short ID":          "# v2 git bundle\n1234 refs/heads/main\n\n",
		"uppercase ID":      "# v2 git bundle\n" + strings.Repeat("A", 40) + " refs/heads/main\n\n",
		"zero ID":           "# v2 git bundle\n" + strings.Repeat("0", 40) + " refs/heads/main\n\n",
		"other hash":        "# v2 git bundle\n" + sha256 + " refs/heads/main\n\n",
		"no name":           "# v2 git bundle\n" + id1 + "\n\n",
		"control character": "# v2 git bundle\n" + id1 + " refs/heads/a\x1b[2J\n\n",
		"space":             "# v2 git bundle\n" + id1 + " refs/heads/a b\n\n",
		"long name":         "# v2 git bundle\n" + id1 + " refs/heads/" + strings.Repeat("a", maxBundleLine) + "\n\n",
		"long header":       "# v2 git bundle\n-" + id1 + " " + strings.Repeat("a", maxBundleHeader) + "\n\n",
	} {
		if b, _, err := readBundle(s); err == nil {
			t.Errorf("%s: no error, %+v", name, b)
		}
	}
}

func FuzzReadBundle(f *testing.F) {
	f.Add([]byte("# v2 git bundle\n-" + id1 + " subject\n" + id2 + " refs/heads/main\n\nPACK"))
	f.Add([]byte("# v3 git bundle\n@object-format=sha256\n" + strings.Repeat("ab", 32) + " HEAD\n\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := ReadBundle(bufio.NewReader(strings.NewReader(string(data))))
		if err != nil {
			return
		}
		for _, r := range b.Refs {
			if !ValidObjectID(r.Object) || r.Name == "" || strings.ContainsFunc(r.Name, notInRef) {
				t.Errorf("bad ref %q", r.Name)
			}
		}
		for _, id := range b.Prerequisites {
			if !ValidObjectID(id) {
				t.Errorf("bad prerequisite %q", id)
			}
		}
	})
}

func TestValidBranch(t *testing.T) {
	needGit(t)
	// The names for which ValidBranch and Git agree.
	for name, want := range map[string]bool{
		"main": true, "feature/x": true, "a.b": true, "fix-1_2": true, "\u00e9t\u00e9": true, "a@b": true, "a{b": true,
		"": false, "/a": false, "a/": false, "a//b": false, ".a": false, "a/.b": false, "a.lock": false, "a.lock/b": false,
		"a..b": false, "a.": false, "a@{b": false, "a b": false, "a\nb": false, "a~b": false, "a^b": false, "a:b": false,
		"a?b": false, "a*b": false, "a[b": false, `a\b`: false, "a\x7fb": false,
	} {
		if got := ValidBranch(name); got != want {
			t.Errorf("ValidBranch(%q) = %v", name, got)
		}
		if err := exec.Command("git", "check-ref-format", "refs/heads/"+name).Run(); (err == nil) != want {
			t.Errorf("git check-ref-format of %q: %v, want %v", name, err, want)
		}
	}
	// The names that Git accepts and Sandpit refuses.
	for _, name := range []string{"HEAD", "@", "-a", "a\xffb", "a\u200bb", strings.Repeat("a", maxBranchName+1)} {
		if ValidBranch(name) {
			t.Errorf("ValidBranch(%q) = true", name)
		}
	}
}
