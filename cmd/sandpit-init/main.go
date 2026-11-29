//go:build linux

// Command sandpit-init is the guest agent and PID 1 of each sandbox. Build
// it with CGO_ENABLED=0 so that it is a static binary. The guest is always
// Linux, so the command builds only for GOOS=linux, also on a macOS host.
package main

import (
	"os"

	"github.com/itbm/sandpit/internal/guest/agent"
)

func main() { os.Exit(agent.Main(os.Args[1:])) }
