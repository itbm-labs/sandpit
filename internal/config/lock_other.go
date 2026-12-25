//go:build !unix && !windows

package config

// fileLock does nothing on this OS: ReplaceFile finds most changes of
// another program, because it compares the file first.
type fileLock struct{}

func lockFile(string) (*fileLock, error) { return &fileLock{}, nil }

func (l *fileLock) unlock() {}
