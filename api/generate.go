// Package apispec holds the OpenAPI 3.1 file of the sandpitd API and the
// code generation step for the Go server stubs and the Go client.
package apispec

import _ "embed"

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen -config oapi-codegen.yaml openapi.yaml
//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen -config oapi-codegen-spec.yaml openapi.yaml

// OpenAPI is the OpenAPI 3.1 document of the sandpitd API.
//
//go:embed openapi.yaml
var OpenAPI []byte
