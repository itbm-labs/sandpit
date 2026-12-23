//go:build !unix && !windows

package editor

// fileLock does nothing on this OS.
type fileLock struct{}

func lockFile(string) (*fileLock, error) { return &fileLock{}, nil }

func (l *fileLock) unlock() {}
