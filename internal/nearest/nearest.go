// Package nearest finds the names that a user probably means when a name is
// not known: a command, an agent or a key of a settings file.
package nearest

import (
	"slices"
	"strings"
)

// maxCompare is the longest text, in bytes, that Distance compares.
const maxCompare = 64

// Matches returns the names of names that s probably means, sorted: the
// same letters in another style ("maxWatches", "max-watches"), a short form
// ("mem" for "memory"), or a small typing error. When more names are
// equally near, it returns all of them. It returns nil when no name is near.
func Matches(s string, names []string) []string {
	want := plain(s)
	if want == "" {
		return nil
	}
	var best []string
	dist := 0
	for _, name := range names {
		p := plain(name)
		d := Distance(want, p)
		if len(want) >= 3 && strings.HasPrefix(p, want) {
			d = min(d, 1)
		}
		if d > max(1, len(p)/3) || d >= len(p) || len(want) > 2*len(p) {
			continue
		}
		switch {
		case best == nil || d < dist:
			best, dist = []string{name}, d
		case d == dist && !slices.Contains(best, name):
			best = append(best, name)
		}
	}
	slices.Sort(best)
	return best
}

// plain removes the differences of style from a name.
func plain(s string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(s))
}

// Distance returns the number of single changes (a letter more, a letter
// less, another letter, or two letters in the wrong order) that make b from
// a.
func Distance(a, b string) int {
	if len(a) > maxCompare || len(b) > maxCompare {
		return maxCompare
	}
	var prev2 []int
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev = prev, cur
	}
	return prev[len(b)]
}
