// Command sandpit-credential-gcp is a credential helper that comes with
// Sandpit. It gets a value with the Google Cloud CLI (gcloud): it runs
// "gcloud secrets versions access". The key is the name of a secret of
// Secret Manager:
// projects/PROJECT/[locations/LOCATION/]secrets/SECRET[/versions/VERSION].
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
	os.Exit(builtin.Main(builtin.GCP))
}
