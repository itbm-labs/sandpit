//go:build e2e && !linux

package e2e

import (
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// checkLayersDisk has a check only for libkrun.
func checkLayersDisk(*testing.T, *Daemon, string, api.Template, *api.Template) {}
