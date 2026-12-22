//go:build desktope2e && !linux

package e2e

// The tests run only on Linux. On other systems, TestMain skips all tests,
// and the run has nothing to remove.
func teardown() {}
