package client

import (
	"os"
	"strings"
)

// The environment variables that NewFromEnv and OptionsFromEnv read.
const (
	// EnvHost is the host of the daemon, as New reads it. Empty selects the
	// local daemon.
	EnvHost = "SANDPIT_HOST"
	// EnvToken is the API token (WithToken).
	EnvToken = "SANDPIT_TOKEN"
	// EnvTLSBundle is the path of a client bundle file for a tcp:// host
	// (WithTLSBundle).
	EnvTLSBundle = "SANDPIT_TLS_BUNDLE"
	// EnvSSHCommand is the path of the ssh program for an ssh:// host
	// (WithSSHCommand): one program, with no arguments.
	EnvSSHCommand = "SANDPIT_SSH_COMMAND"
	// EnvHeaders has the extra headers for an https:// or an http:// host
	// (WithHeaders): one "Name: value" on each line.
	EnvHeaders = "SANDPIT_HEADERS"
)

// NewFromEnv returns a client for the host in SANDPIT_HOST, with the
// options of OptionsFromEnv, then opts. An option in opts comes after the
// option from a variable, so opts wins: for example, WithToken in opts
// replaces SANDPIT_TOKEN. With no SANDPIT_HOST, the client uses the local
// daemon.
func NewFromEnv(opts ...Option) (*Client, error) {
	all := append(OptionsFromEnv(os.Getenv), opts...)
	return New(os.Getenv(EnvHost), all...)
}

// OptionsFromEnv returns the options that the variables SANDPIT_TOKEN,
// SANDPIT_TLS_BUNDLE, SANDPIT_SSH_COMMAND and SANDPIT_HEADERS give. getenv
// reads a variable, for example os.Getenv. An empty variable gives no
// option. The token has no spaces at its start and at its end.
func OptionsFromEnv(getenv func(string) string) []Option {
	var opts []Option
	if v := strings.TrimSpace(getenv(EnvToken)); v != "" {
		opts = append(opts, WithToken(v))
	}
	if v := getenv(EnvTLSBundle); v != "" {
		opts = append(opts, WithTLSBundle(v))
	}
	if v := getenv(EnvSSHCommand); v != "" {
		opts = append(opts, WithSSHCommand(v))
	}
	if v := getenv(EnvHeaders); strings.TrimSpace(v) != "" {
		opts = append(opts, withEnvHeaders(v))
	}
	return opts
}
