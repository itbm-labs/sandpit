//go:build !linux

package main

import "errors"

// dropCache does nothing on this system.
func dropCache(string) error { return nil }

func newInotifyWaiter(string) (waiter, error) {
	return nil, errors.New("inotify-server needs Linux")
}
