// Package parallel runs a function for the items of a list, some at the
// same time, and gives the results in the order of the list.
package parallel

// Limit is the number of items that one command works on at the same time,
// for example the sandboxes that it stops.
const Limit = 8

// Results runs fn for each item, for up to limit items at the same time. It
// calls done with each result, in the goroutine of the caller and in the
// order of items, so the output of a command does not depend on which item
// ends first. Results returns after the last call of done.
func Results[T, R any](items []T, limit int, fn func(T) R, done func(T, R)) {
	results := make([]chan R, len(items))
	for i := range results {
		results[i] = make(chan R, 1)
	}
	slots := make(chan struct{}, max(limit, 1))
	go func() {
		for i, item := range items {
			slots <- struct{}{}
			go func() {
				defer func() { <-slots }()
				results[i] <- fn(item)
			}()
		}
	}()
	for i, item := range items {
		done(item, <-results[i])
	}
}
