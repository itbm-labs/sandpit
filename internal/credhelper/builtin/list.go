package builtin

import "time"

// Limits of the verb list. The daemon stops a helper after
// credential_helpers.timeout, 10 seconds by default. A list that needs
// many calls of the tool stops before that, and gives the keys that it
// has.
const (
	// listTime is the longest time of the verb list.
	listTime = 7 * time.Second
	// listCalls is the largest number of runs of the tool for one verb
	// list.
	listCalls = 64
)

// walk is a queue of folders or vaults for the verb list, with a limit of
// the number of items that it gives.
type walk struct {
	queue []string
	left  int
}

func newWalk(calls int) *walk { return &walk{left: calls} }

// push adds an item at the end of the queue.
func (w *walk) push(item string) { w.queue = append(w.queue, item) }

// next returns the first item of the queue. It returns false when the
// queue is empty or when the limit of items is used.
func (w *walk) next() (string, bool) {
	if len(w.queue) == 0 || w.left <= 0 {
		return "", false
	}
	item := w.queue[0]
	w.queue = w.queue[1:]
	w.left--
	return item, true
}

// firstOf returns a when it is not nil, else b.
func firstOf(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
