// Command sandpit is the Sandpit command-line tool.
package main

import (
	"os"

	"github.com/itbm/sandpit/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
