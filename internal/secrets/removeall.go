package secrets

import (
	"errors"
	"fmt"
	"strings"
)

// Stored returns the secrets that the index file at path lists, also the
// ones of ScopeSystem, sorted by scope and name. It does not open the store.
// A missing index lists no secret.
func Stored(path string) ([]Entry, error) {
	idx, err := loadIndex(path)
	if err != nil {
		return nil, err
	}
	return idx.list(), nil
}

// RemoveAll deletes the keychain items of the store of opts: each secret
// that its index lists, also the ones of ScopeSystem, which List leaves out.
// It returns the number of the secrets that it deleted. It does nothing for
// a store that keeps its values in the secret file. It does not change the
// index and the secret file, so that the caller can try again after an
// error, and then remove the two files.
//
// The keychain has one item for each service, scope and name, also when two
// config folders are in use. keep is the index files of the other config
// folders: RemoveAll does not delete a secret that one of them lists.
//
// No program may use the store at the same time.
func RemoveAll(opts Options, keep ...string) (int, error) {
	if opts.Service != "" && !ValidService(opts.Service) {
		return 0, fmt.Errorf("invalid keychain service %q", truncate(opts.Service))
	}
	idx, err := loadIndex(opts.IndexPath)
	if err != nil {
		return 0, err
	}
	list := idx.list()
	switch b := idx.recordedBackend(); {
	case len(list) == 0:
		return 0, nil
	case b == "" && fileExists(opts.FilePath):
		return 0, nil
	case b != "" && b != BackendKeychain:
		return 0, nil
	}
	shared := map[key]bool{}
	for _, path := range keep {
		if path == opts.IndexPath {
			continue
		}
		other, err := loadIndex(path)
		if err != nil {
			return 0, err
		}
		if b := other.recordedBackend(); b != "" && b != BackendKeychain {
			continue
		}
		for _, e := range other.list() {
			shared[key{e.Scope, e.Name}] = true
		}
	}
	if err := probeKeychainFn(); err != nil {
		return 0, fmt.Errorf("the OS keychain is not available: %w", err)
	}
	be := keychainBackend{service: opts.Service}
	n := 0
	var failed []string
	var first error
	for _, e := range list {
		k := key{e.Scope, e.Name}
		if shared[k] {
			continue
		}
		switch err := be.del(k); {
		case err == nil:
			n++
		case errors.Is(err, ErrNotFound):
		case errors.Is(err, errTimeout):
			// The next calls would wait too.
			return n, fmt.Errorf("delete secret %s: %w", k, err)
		default:
			failed = append(failed, k.String())
			if first == nil {
				first = err
			}
		}
	}
	if first != nil {
		return n, fmt.Errorf("delete %s: %w", strings.Join(failed, ", "), first)
	}
	return n, nil
}
