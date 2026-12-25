//go:build linux

package agent

import (
	"slices"
	"sync"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The optional features of this guest agent. The hello and health answers
// list them in Response.Features. The daemon uses an optional operation
// only when its feature is in that list.
var (
	featureMu    sync.Mutex
	featureNames []string
)

// registerFeature adds an optional feature, for example
// guestproto.FeaturePortForward. Call it from an init function in the file
// of the feature. Call it only when the operation of the feature works.
func registerFeature(name string) {
	if name == "" {
		panic("agent: registerFeature with an empty name")
	}
	featureMu.Lock()
	defer featureMu.Unlock()
	if !slices.Contains(featureNames, name) {
		featureNames = append(featureNames, name)
		slices.Sort(featureNames)
	}
}

// features returns the registered features, sorted. It returns nil when no
// feature is registered.
func features() []string {
	featureMu.Lock()
	defer featureMu.Unlock()
	return slices.Clone(featureNames)
}

// limitedSet holds the features that work only in part in this guest, for
// example guestproto.LimitedDockerNetwork. The hello and health answers
// list them in Response.Limited. A boot step adds a name when it finds the
// problem. The agent answers hello before the boot steps end, so the first
// hello answer can have fewer names than a later health answer. The zero
// value is an empty set. It is safe for concurrent use.
type limitedSet struct {
	mu    sync.Mutex
	names []string
}

// add adds a name to the set.
func (l *limitedSet) add(name string) {
	if name == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.names, name) {
		l.names = append(l.names, name)
		slices.Sort(l.names)
	}
}

// remove removes a name from the set.
func (l *limitedSet) remove(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names = slices.DeleteFunc(l.names, func(n string) bool { return n == name })
}

// has tells if the set has the name.
func (l *limitedSet) has(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Contains(l.names, name)
}

// list returns the names, sorted. It returns nil when the set is empty.
func (l *limitedSet) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.names)
}

// notSupported is the answer of an optional operation that this guest
// agent does not support.
func notSupported(op string) guestproto.Response {
	return errResp("%s is not supported by this guest agent", op)
}
