// Command sandpit-credential-aws is a credential helper that comes with
// Sandpit. It gets a value with the AWS CLI (aws): it runs
// "aws secretsmanager get-secret-value". The key is the name or the ARN
// of a secret of AWS Secrets Manager, with an optional #FIELD.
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
	os.Exit(builtin.Main(builtin.AWS))
}
