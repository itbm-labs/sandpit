package main

import (
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
)

// coverage is a number of statements and how many of them ran.
type coverage struct {
	statements, covered int
}

func (c coverage) percent() float64 {
	if c.statements == 0 {
		return 0
	}
	return 100 * float64(c.covered) / float64(c.statements)
}

// coverCmd writes the coverage of each package from the profile name.
func coverCmd(name, page string, out io.Writer) error {
	b, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	pkgs, err := parseProfile(string(b))
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	names := make([]string, 0, len(pkgs))
	var total coverage
	for p, c := range pkgs {
		names = append(names, p)
		total.statements += c.statements
		total.covered += c.covered
	}
	slices.Sort(names)
	var md strings.Builder
	fmt.Fprintf(&md, "### Coverage of the unit tests: %.1f %%\n\n", total.percent())
	md.WriteString("The end-to-end tests are not in this number.\n\n")
	md.WriteString("<details><summary>Packages</summary>\n\n| Package | Statements | Coverage |\n| --- | --- | --- |\n")
	for _, p := range names {
		c := pkgs[p]
		fmt.Fprintf(out, "%6.1f %%  %s\n", c.percent(), shortPackage(p))
		fmt.Fprintf(&md, "| `%s` | %d | %.1f %% |\n", shortPackage(p), c.statements, c.percent())
	}
	md.WriteString("\n</details>\n")
	fmt.Fprintf(out, "%6.1f %%  all packages\n", total.percent())
	return addToPage(page, md.String())
}

// parseProfile returns the coverage of each package in the text of a
// coverage profile. Each line has the form
//
//	import/path/file.go:12.34,56.78 3 1
//
// with the position of a block, the number of its statements and how often
// it ran. A block can be there more than one time.
func parseProfile(text string) (map[string]coverage, error) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "mode: ") {
		return nil, fmt.Errorf("not a coverage profile")
	}
	type block struct {
		statements int
		ran        bool
	}
	blocks := map[string]block{}
	for i, line := range lines[1:] {
		f := strings.Fields(line)
		bad := func() error { return fmt.Errorf("line %d is not a block: %q", i+2, line) }
		if len(f) != 3 || !strings.Contains(f[0], ".go:") {
			return nil, bad()
		}
		n, err := strconv.Atoi(f[1])
		if err != nil || n < 0 {
			return nil, bad()
		}
		b := blocks[f[0]]
		b.statements = n
		b.ran = b.ran || f[2] != "0"
		blocks[f[0]] = b
	}
	pkgs := map[string]coverage{}
	for pos, b := range blocks {
		file, _, _ := strings.Cut(pos, ".go:")
		c := pkgs[path.Dir(file)]
		c.statements += b.statements
		if b.ran {
			c.covered += b.statements
		}
		pkgs[path.Dir(file)] = c
	}
	return pkgs, nil
}
