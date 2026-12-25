package cli

import (
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// maxParallel is the number of sandboxes that one command starts, stops or
// removes at the same time.
const maxParallel = 8

// eachParallel is each for work that takes time: it runs fn for up to
// maxParallel names at the same time. It uses a name that comes more than
// one time only once.
//
// done gets the result of fn. It runs in the goroutine of the caller, in
// the sequence of names, so the output of a command does not depend on
// which name ends first. fn can write to stderr (infof, warnf), but not to
// stdout.
func eachParallel[T any](a *app, names []string, fn func(name string) (T, error), done func(name string, v T)) error {
	names = uniqueNames(names)
	type result struct {
		v   T
		err error
	}
	results := make([]chan result, len(names))
	for i := range results {
		results[i] = make(chan result, 1)
	}
	var mu sync.Mutex
	out, errOut := a.out, a.errOut
	a.out, a.errOut = &syncWriter{&mu, out}, &syncWriter{&mu, errOut}
	defer func() { a.out, a.errOut = out, errOut }()
	slots := make(chan struct{}, maxParallel)
	go func() {
		for i, name := range names {
			slots <- struct{}{}
			go func() {
				defer func() { <-slots }()
				v, err := fn(name)
				results[i] <- result{v, err}
			}()
		}
	}()
	next := 0
	return a.each(names, func(name string) error {
		r := <-results[next]
		next++
		if r.err != nil {
			return r.err
		}
		done(name, r.v)
		return nil
	})
}

// eachOperation is eachParallel for operations. It prints each name when
// its operation is done, or with --format json the operations of all the
// names.
func (a *app) eachOperation(names []string, fn func(name string) (*api.Operation, error), done func(name string, op *api.Operation)) error {
	ops := []api.Operation{}
	err := eachParallel(a, names, fn, func(name string, op *api.Operation) {
		ops = append(ops, *op)
		if !a.jsonOut() {
			fmt.Fprintln(a.out, clean(name))
		}
		if done != nil {
			done(name, op)
		}
	})
	if a.jsonOut() {
		if perr := a.printJSON(ops); perr != nil {
			return perr
		}
	}
	return err
}

// working prints what a command does for names, for example "Stopping
// x1...", when it runs in a terminal: a stop can take 10 seconds. A script
// gets no such line.
func (a *app) working(verb string, names []string) {
	if !a.term.StdoutIsTerminal() || a.jsonOut() {
		return
	}
	names = uniqueNames(names)
	if len(names) == 1 {
		a.infof("%s %s...", verb, clean(names[0]))
		return
	}
	a.infof("%s %d sandboxes...", verb, len(names))
}

// uniqueNames returns names with no name two times.
func uniqueNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// syncWriter lets more than one goroutine write to w. Each Write is one
// piece in the output.
type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
