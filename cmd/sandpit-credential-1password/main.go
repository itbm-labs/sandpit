// Command sandpit-credential-1password is a credential helper that comes with
// Sandpit. It gets a value with the 1Password CLI (op): it runs
// "op read". The key is a secret reference,
// op://VAULT/ITEM/[SECTION/]FIELD.
//
// The daemon runs the helper. The helper speaks the protocol of package
// credhelper: the verb is the argument (get, list or version) and the
// request is JSON on stdin. See package builtin.
package main

import (
	"os"

	"github.com/itbm-labs/sandpit/internal/credhelper/builtin"
)

func main() {
	os.Exit(builtin.Main(builtin.OnePassword))
}
