//go:build !((dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd || windows)

package secrets

// probeKeychain tells if the OS keychain answers in time.
func probeKeychain() error { return probeKeychainItem() }
