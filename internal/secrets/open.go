package secrets

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Tests replace these to keep away from the real keychain and from
// systemd-creds. On Windows, dpapi_windows.go sets findCryptersFn to the
// DPAPI check.
var (
	probeKeychainFn = probeKeychain
	findCryptersFn  = findCrypters
	// probeWriteFn checks that a keychain that has no secrets of Sandpit
	// takes a write, before a store without a record selects it.
	probeWriteFn = probeKeychainWrite
)

// open implements Open.
//
// With Backend "" or "auto", the store stays on the backend that the index
// file records, so that secrets do not seem to go away when the keychain is
// not available for one start. With no record, it uses the keychain when the
// keychain works, else the file.
func open(opts Options) (Store, error) {
	if opts.Service != "" && !ValidService(opts.Service) {
		return nil, fmt.Errorf("invalid keychain service %q: use 1 to %d letters, digits, '.', '_' or '-', and start with a letter or a digit", truncate(opts.Service), maxServiceLen)
	}
	switch opts.Backend {
	case "", "auto", BackendKeychain, BackendFile:
	default:
		return nil, fmt.Errorf("unknown secret backend %q: use auto, %s or %s", opts.Backend, BackendKeychain, BackendFile)
	}
	idx, err := loadIndex(opts.IndexPath)
	if err != nil {
		return nil, err
	}
	switch opts.Backend {
	case BackendKeychain:
		if err := probeKeychainFn(); err != nil {
			return nil, fmt.Errorf("the OS keychain is not available: %w", err)
		}
		return newServiceKeychainStore(opts.Service, idx), nil
	case BackendFile:
		return openFileStore(opts.FilePath, idx, findCryptersFn())
	}

	switch idx.recordedBackend() {
	case BackendKeychain:
		kerr := probeKeychainFn()
		if kerr == nil && len(idx.list()) == 0 {
			kerr = probeWriteFn()
		}
		if kerr == nil {
			return newServiceKeychainStore(opts.Service, idx), nil
		}
		if len(idx.list()) > 0 {
			return nil, fmt.Errorf("the secrets are in the OS keychain, but the keychain is not available (%w); start the keychain, or set the secret backend to %q to use a new secret file", kerr, BackendFile)
		}
		// The keychain held no secrets, so nothing is lost.
		return openFileStore(opts.FilePath, idx, findCryptersFn())
	case BackendFile, BackendFileSDCreds, BackendFileDPAPI:
		if fileExists(opts.FilePath) {
			return openFileStore(opts.FilePath, idx, findCryptersFn())
		}
	}
	if opts.FilePath != "" && fileExists(opts.FilePath) {
		// A secret file with no index record: keep using it.
		return openFileStore(opts.FilePath, idx, findCryptersFn())
	}
	if probeKeychainFn() == nil && probeWriteFn() == nil {
		return newServiceKeychainStore(opts.Service, idx), nil
	}
	return openFileStore(opts.FilePath, idx, findCryptersFn())
}

func newKeychainStore(idx *index) *store { return newServiceKeychainStore("", idx) }

// newServiceKeychainStore returns a store on the keychain items of service
// ("" is DefaultService).
func newServiceKeychainStore(service string, idx *index) *store {
	return newStore(keychainBackend{service: service}, idx, keychainNegativeTTL)
}

// openFileStore opens the file backend and makes the index agree with the
// file.
func openFileStore(path string, idx *index, crypters []crypter) (*store, error) {
	be, err := openFileBackend(path, crypters)
	if err != nil {
		return nil, err
	}
	list, _, err := be.entries()
	if err != nil {
		return nil, err
	}
	if err := idx.replace(list, be.name()); err != nil {
		return nil, err
	}
	return newStore(be, idx, 0), nil
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}
