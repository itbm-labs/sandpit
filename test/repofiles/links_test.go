package repofiles

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// repoURL is the start of a link to a file of the main branch. The issue
// forms need such links, because GitHub shows them outside the repository.
const repoURL = "https://github.com/itbm-labs/sandpit/blob/main/"

var (
	inlineLink = regexp.MustCompile(`\]\(<?([^)\s>]+)>?(?:\s+"[^"]*")?\)`)
	refLink    = regexp.MustCompile(`(?m)^\[[^\]]+\]:\s+<?(\S+?)>?\s*$`)
	codeSpan   = regexp.MustCompile("`+[^`]*`+")
	linkText   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	heading    = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*#*$`)
)

// prose returns the text with no fenced code blocks.
func prose(text string) string {
	var out []string
	fence := false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fence = !fence
			continue
		}
		if !fence {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// links returns the targets of the links of a Markdown text.
func links(text string) []string {
	text = codeSpan.ReplaceAllString(prose(text), "")
	var out []string
	for _, re := range []*regexp.Regexp{inlineLink, refLink} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
	}
	return out
}

// slug returns the anchor that GitHub gives to a heading: lower case, with
// only letters, digits, hyphens and underscores, and a hyphen for each
// space.
func slug(s string) string {
	s = linkText.ReplaceAllString(s, "$1")
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-', r == '_', unicode.IsLetter(r), unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// anchors returns the anchors of the headings of a Markdown text. The
// second heading with the same text gets the suffix -1.
func anchors(text string) map[string]bool {
	out := map[string]bool{}
	count := map[string]int{}
	for line := range strings.SplitSeq(prose(text), "\n") {
		m := heading.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		s := slug(m[1])
		if n := count[s]; n > 0 {
			out[fmt.Sprintf("%s-%d", s, n)] = true
		} else {
			out[s] = true
		}
		count[s]++
	}
	return out
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Install from the tarball":               "install-from-the-tarball",
		"MCP server (`sandpit mcp serve`)":       "mcp-server-sandpit-mcp-serve",
		"openvmm.exe for Windows":                "openvmmexe-for-windows",
		"The `drivers.plugins` key":              "the-driversplugins-key",
		"A [link](x.md) in a heading, for SDK_1": "a-link-in-a-heading-for-sdk_1",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAnchors(t *testing.T) {
	got := anchors("# One\n\n## Two\n\n```sh\n# not a heading\n```\n\n## Two\n")
	for _, a := range []string{"one", "two", "two-1"} {
		if !got[a] {
			t.Errorf("no anchor %q in %v", a, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("anchors %v, want 3", got)
	}
}

func TestLinksOfText(t *testing.T) {
	got := links("[a](b.md#c) `[no](code.md)` ![i](p.png \"title\")\n\n[r]: d.md\n\n```\n[no](fence.md)\n```\n")
	if want := "b.md#c p.png d.md"; strings.Join(got, " ") != want {
		t.Errorf("links %q, want %q", got, want)
	}
}

// TestLinks checks each link of a Markdown page and of an issue form to a
// file of the repository: the file exists, and it has the anchor of the
// link. It does not open the links to other sites.
func TestLinks(t *testing.T) {
	pages := map[string]map[string]bool{}
	check := func(file string) {
		for _, l := range links(read(t, file)) {
			target := l
			dir := path.Dir(file)
			if rest, ok := strings.CutPrefix(l, repoURL); ok {
				target, dir = rest, "."
			}
			u, err := url.Parse(target)
			if err != nil {
				t.Errorf("%s: link %q: %v", file, l, err)
				continue
			}
			if u.Scheme != "" || u.Host != "" {
				continue
			}
			p := file
			if u.Path != "" {
				p = path.Join(dir, u.Path)
			}
			if p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(p) {
				t.Errorf("%s: link %q points out of the repository", file, l)
				continue
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
				t.Errorf("%s: link %q: there is no file %s", file, l, p)
				continue
			}
			if u.Fragment == "" || !strings.HasSuffix(p, ".md") {
				continue
			}
			if pages[p] == nil {
				pages[p] = anchors(read(t, p))
			}
			if !pages[p][u.Fragment] {
				t.Errorf("%s: link %q: %s has no heading for #%s", file, l, p, u.Fragment)
			}
		}
	}
	n := 0
	walk(t, func(p string) {
		if strings.HasSuffix(p, ".md") || strings.HasPrefix(p, ".github/ISSUE_TEMPLATE/") {
			n++
			check(p)
		}
	}, ".md", ".yml")
	if n < 40 {
		t.Errorf("found only %d pages: is %s the root of the repository?", n, root)
	}
}

// TestDocsIndex checks that docs/index.md has a link to each page of docs/.
func TestDocsIndex(t *testing.T) {
	const index = "docs/index.md"
	linked := map[string]bool{index: true}
	for _, l := range links(read(t, index)) {
		p, _, _ := strings.Cut(l, "#")
		linked[path.Join("docs", p)] = true
	}
	walk(t, func(p string) {
		if strings.HasPrefix(p, "docs/") && !linked[p] {
			t.Errorf("%s has no link to %s", index, p)
		}
	}, ".md")
}
