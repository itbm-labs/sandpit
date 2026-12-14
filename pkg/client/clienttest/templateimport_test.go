package clienttest

import (
	"context"
	"strings"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func TestTemplateImportStub(t *testing.T) {
	expectStubs(t, "Moving a sandbox", []stubCall{
		{"ImportTemplate", func(ctx context.Context, c *client.Client) error {
			_, err := c.ImportTemplate(ctx, strings.NewReader("not a tar stream"),
				client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive})
			return err
		}},
	})
}
