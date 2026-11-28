package ca

import (
	"crypto/tls"

	"github.com/itbm/sandpit/internal/secrets"
)

// This file holds the stubs of the implementation. Replace each stub.

type authority struct{}

func loadOrCreate(secrets.Store, string) (*CA, error)               { panic("unimplemented") }
func (a *authority) certPEM() []byte                                { panic("unimplemented") }
func (a *authority) leaf(string) (*tls.Certificate, error)          { panic("unimplemented") }
func (a *authority) serverConfig(string, bool) (*tls.Config, error) { panic("unimplemented") }
