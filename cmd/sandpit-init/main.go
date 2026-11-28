// Command sandpit-init is the guest agent and PID 1 of each sandbox. Build
// it with CGO_ENABLED=0 so that it is a static binary.
package main

import (
	"os"

	"github.com/itbm/sandpit/internal/guest/agent"
)

func main() { os.Exit(agent.Main(os.Args[1:])) }
