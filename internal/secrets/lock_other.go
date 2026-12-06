//go:build !unix && !windows

package secrets

// fileLock does nothing on this OS. The daemon is the only process that
// writes the secret file.
type fileLock struct{}

func lockFile(string) (*fileLock, error) { return &fileLock{}, nil }

func (l *fileLock) unlock() {}
