// Command sandpit-credential-azure is a credential helper that comes with
// Sandpit. It gets a value with the Azure CLI (az): it runs
// "az keyvault secret show". The key is VAULT/NAME[/VERSION], with the
// name of a key vault of Azure Key Vault.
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
	os.Exit(builtin.Main(builtin.Azure))
}
