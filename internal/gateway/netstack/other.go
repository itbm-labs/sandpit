//go:build !linux

package netstack

import (
	"context"
	"errors"
)

// stack on other systems only tells that the network stack needs Linux.
type stack struct{}

func newStack(Options) (*Stack, error) {
	return nil, errors.New("the user-space network stack needs Linux")
}

func (*stack) run(context.Context) error {
	return errors.New("the user-space network stack needs Linux")
}

func (*stack) stats() Stats { return Stats{} }
