//go:build tools

// This file keeps the build tools in go.mod. The code generator of pkg/api
// runs with "go generate ./api/...".
package sandpit

import (
	_ "github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen"
)
