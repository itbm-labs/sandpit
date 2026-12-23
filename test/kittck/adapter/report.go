package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The size limits of check-report.
const (
	maxReportBytes = 32 << 20
	maxWaiverBytes = 1 << 20
	maxWaivers     = 4096
	maxDetail      = 400
)

// tckReport is the part of the JSON report of "kit-tck --format json" that
// check-report reads.
type tckReport struct {
	Tool     string      `json:"tool"`
	Version  string      `json:"version"`
	Suite    string      `json:"suite"`
	Conforms bool        `json:"conforms"`
	Results  []tckResult `json:"results"`
}

type tckResult struct {
	Summary struct {
		Checks  int `json:"checks"`
		Failed  int `json:"failed"`
		Warned  int `json:"warned"`
		Skipped int `json:"skipped"`
		Passed  int `json:"passed"`
	} `json:"summary"`
	Findings []tckFinding `json:"findings"`
}

type tckFinding struct {
	Severity    string `json:"severity"`
	Check       string `json:"check"`
	Requirement string `json:"requirement"`
	Detail      string `json:"detail"`
}

// waiver is one line of a waiver file: a check name, or a prefix of check
// names that ends with "*".
type waiver struct {
	pattern string
	used    bool
}

func (w *waiver) matches(check, requirement string) bool {
	if p, ok := strings.CutSuffix(w.pattern, "*"); ok {
		return strings.HasPrefix(check, p) || strings.HasPrefix(requirement, p)
	}
	return check == w.pattern || requirement == w.pattern
}

// checkReport runs the verb check-report. It exits with 1 when the report
// has a failed check that no waiver names, or when the report has no
// checks.
func checkReport(inv *invocation, stdout, stderr io.Writer) int {
	rep, err := readReport(inv.Report)
	if err != nil {
		fmt.Fprintln(stderr, prefix+termtext.Clean(err.Error(), 4000))
		return exitFailed
	}
	var waivers []*waiver
	if inv.Waivers != "" {
		if waivers, err = readWaivers(inv.Waivers); err != nil {
			fmt.Fprintln(stderr, prefix+termtext.Clean(err.Error(), 4000))
			return exitFailed
		}
	}
	return judge(rep, waivers, stdout)
}

// judge writes the verdict on rep and returns the exit code.
func judge(rep *tckReport, waivers []*waiver, out io.Writer) int {
	var checks, failed, warned, skipped, passed, waived int
	var open []tckFinding
	for _, r := range rep.Results {
		checks += r.Summary.Checks
		failed += r.Summary.Failed
		warned += r.Summary.Warned
		skipped += r.Summary.Skipped
		passed += r.Summary.Passed
		for _, f := range r.Findings {
			if !strings.EqualFold(f.Severity, "fail") {
				continue
			}
			if w := findWaiver(waivers, f); w != nil {
				w.used = true
				waived++
				continue
			}
			open = append(open, f)
		}
	}
	fmt.Fprintf(out, "kit-tck %s suite %s: %d checks, %d passed, %d failed (%d waived), %d warned, %d skipped\n",
		termtext.OneLine(rep.Version, 80), termtext.OneLine(rep.Suite, 40),
		checks, passed, failed, waived, warned, skipped)
	for _, w := range waivers {
		if !w.used {
			fmt.Fprintf(out, "note: no failure matches the waiver %s\n", termtext.OneLine(w.pattern, 200))
		}
	}
	for _, f := range open {
		fmt.Fprintf(out, "FAIL %s (%s): %s\n", termtext.OneLine(f.Check, 200),
			termtext.OneLine(f.Requirement, 200), termtext.OneLine(f.Detail, maxDetail))
	}
	switch {
	case checks == 0:
		fmt.Fprintln(out, "result: the report has no checks")
		return exitFailed
	case len(open) > 0:
		fmt.Fprintf(out, "result: %d failed checks are not waived\n", len(open))
		return exitFailed
	}
	fmt.Fprintln(out, "result: no failures that are not waived")
	return exitOK
}

func findWaiver(waivers []*waiver, f tckFinding) *waiver {
	for _, w := range waivers {
		if w.matches(f.Check, f.Requirement) {
			return w
		}
	}
	return nil
}

// readReport reads and decodes the JSON report in the file p.
func readReport(p string) (*tckReport, error) {
	data, err := readLimited(p, maxReportBytes)
	if err != nil {
		return nil, err
	}
	rep, err := parseReport(data)
	if err != nil {
		return nil, fmt.Errorf("report %s: %w", p, err)
	}
	return rep, nil
}

// parseReport decodes a JSON report of the suite.
func parseReport(data []byte) (*tckReport, error) {
	var rep tckReport
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&rep); err != nil {
		return nil, errors.New("the report is not valid JSON")
	}
	if rep.Tool != "kit-tck" {
		return nil, errors.New("the report is not a kit-tck report")
	}
	return &rep, nil
}

// readWaivers reads a waiver file. Each line names one check, or a prefix
// of check names that ends with "*". The text after "#" is a comment.
func readWaivers(p string) ([]*waiver, error) {
	data, err := readLimited(p, maxWaiverBytes)
	if err != nil {
		return nil, err
	}
	return parseWaivers(data)
}

// parseWaivers decodes the text of a waiver file.
func parseWaivers(data []byte) ([]*waiver, error) {
	var out []*waiver
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), maxWaiverBytes)
	line := 0
	for sc.Scan() {
		line++
		text, _, _ := strings.Cut(sc.Text(), "#")
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		// A check name can have a space, as in "SPEC-v3 §6/env-expanded".
		if strings.Contains(text, "\t") || strings.Contains(text, "  ") || strings.Count(text, "*") > 1 ||
			strings.Contains(text, "*") && !strings.HasSuffix(text, "*") || text == "*" ||
			termtext.OneLine(text, 400) != text {
			return nil, fmt.Errorf("waiver file line %d: give one check name, or one prefix that ends with *", line)
		}
		if seen[text] {
			continue
		}
		if len(out) == maxWaivers {
			return nil, fmt.Errorf("waiver file: more than %d waivers", maxWaivers)
		}
		seen[text] = true
		out = append(out, &waiver{pattern: text})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("waiver file line %d: %w", line+1, err)
	}
	return out, nil
}

// readLimited reads the regular file p, up to limit bytes.
func readLimited(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, limit)
	}
	return data, nil
}
