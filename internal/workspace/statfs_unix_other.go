//go:build unix && !linux && !darwin

package workspace

func networkFS(string) (string, bool) { return "", false }
