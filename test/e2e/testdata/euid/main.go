// Command euid prints its effective user ID. The setuid test of the e2e
// suite runs it in a sandbox.
package main

import (
	"fmt"
	"os"
)

func main() { fmt.Println(os.Geteuid()) }
