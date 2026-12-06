package apispec

import (
	"context"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

// TestOpenAPIValid loads the OpenAPI file and validates it. A YAML mistake,
// for example a comma in an unquoted description of a flow mapping, makes
// an extra schema field that the code generator does not report.
func TestOpenAPIValid(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestNewPostsTakeIdempotencyKey checks that each POST of the review, login,
// template save and shutdown routes lists the Idempotency-Key parameter, as
// info.description promises.
func TestNewPostsTakeIdempotencyKey(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"applySandboxChanges": false,
		"startSecretLogin":    false,
		"submitOperationCode": false,
		"saveTemplate":        false,
		"shutdownDaemon":      false,
	}
	for _, item := range doc.Paths.Map() {
		op := item.Post
		if op == nil {
			continue
		}
		if _, ok := want[op.OperationID]; !ok {
			continue
		}
		for _, p := range op.Parameters {
			if p.Value != nil && p.Value.In == "header" && p.Value.Name == "Idempotency-Key" {
				want[op.OperationID] = true
			}
		}
	}
	for id, ok := range want {
		if !ok {
			t.Errorf("POST %s does not list the Idempotency-Key parameter", id)
		}
	}
}
