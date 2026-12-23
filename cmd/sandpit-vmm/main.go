// Command sandpit-vmm is the jailed helper process of one sandbox. The
// daemon starts it; do not run it by hand.
package main

import (
	"os"

	"github.com/itbm-labs/sandpit/internal/vmm"
)

func main() { os.Exit(vmm.Main(os.Args[1:])) }
