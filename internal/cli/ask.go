package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// This file has the questions of the commands that ask more than one
// question, for example sandpit setup. The questions are plain lines of
// text: they never draw over the text on the screen, and they use no
// colour. So they work in each terminal and with a screen reader.

// maxAsk is how many times the CLI asks a question when the answer is not
// valid.
const maxAsk = 5

// readAnswer reads one line of the terminal. The read runs in a goroutine,
// so that Ctrl-C stops the wait. After Ctrl-C, the goroutine still waits
// for a line, so the command must end and ask no other question.
func (a *app) readAnswer(ctx context.Context) (string, error) {
	type result struct {
		ans string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		ans, err := a.readLine()
		ch <- result{ans, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			fmt.Fprintln(a.errOut)
			return "", &cmdError{msg: "no answer: " + r.err.Error()}
		}
		return r.ans, nil
	case <-ctx.Done():
		fmt.Fprintln(a.errOut)
		return "", ctx.Err()
	}
}

// askDefault asks a yes or no question in the terminal. def is the answer of
// the Enter key.
func (a *app) askDefault(ctx context.Context, question string, def bool) (bool, error) {
	keys := "[y/N]"
	if def {
		keys = "[Y/n]"
	}
	for range maxAsk {
		fmt.Fprintf(a.errOut, "%s %s ", clean(question), keys)
		ans, err := a.readAnswer(ctx)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(ans) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(a.errOut, "Type y for yes or n for no, then press Enter.")
	}
	return false, &cmdError{msg: "no valid answer"}
}

// option is one line of askOption.
type option struct {
	name string
	// text explains the option in one sentence or less.
	text string
}

// askOption asks the user to select one of the options in the terminal, by
// its number or its name. It returns the index. def is the index of the
// Enter key.
func (a *app) askOption(ctx context.Context, title string, opts []option, def int) (int, error) {
	fmt.Fprintln(a.errOut, clean(title))
	width := 0
	for _, o := range opts {
		if o.text != "" {
			width = max(width, len(o.name))
		}
	}
	for i, o := range opts {
		line := fmt.Sprintf("  %2d) %-*s  %s", i+1, width, clean(o.name), clean(o.text))
		fmt.Fprintln(a.errOut, strings.TrimRight(line, " "))
	}
	for range maxAsk {
		fmt.Fprintf(a.errOut, "Number [%d]: ", def+1)
		ans, err := a.readAnswer(ctx)
		if err != nil {
			return 0, err
		}
		if ans == "" {
			return def, nil
		}
		if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(opts) {
			return n - 1, nil
		}
		for i, o := range opts {
			if strings.EqualFold(ans, o.name) {
				return i, nil
			}
		}
		fmt.Fprintf(a.errOut, "Type a number from 1 to %d, then press Enter.\n", len(opts))
	}
	return 0, &cmdError{msg: "no valid answer"}
}

// shellQuote writes a command as a line that the user can copy into a POSIX
// shell. It puts an argument with a special character in single quotes.
func shellQuote(argv []string) string {
	out := make([]string, len(argv))
	for i, s := range argv {
		if s != "" && strings.IndexFunc(s, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,@%+", r))
		}) < 0 {
			out[i] = s
			continue
		}
		out[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}
