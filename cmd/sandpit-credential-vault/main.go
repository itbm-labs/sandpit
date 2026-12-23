// Command sandpit-credential-vault is a credential helper that comes with
// Sandpit. It gets a value with the Vault CLI (vault): it runs
// "vault kv get". The key is PATH#FIELD of the KV secrets engine, for
// example secret/app/db#password.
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
	os.Exit(builtin.Main(builtin.Vault))
}
