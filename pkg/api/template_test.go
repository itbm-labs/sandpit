package api_test

import (
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func ptr[T any](v T) *T { return &v }

// TestTemplateSpace checks that the space of several templates adds up: the
// own space of each one, and each shared part one time.
func TestTemplateSpace(t *testing.T) {
	list := []api.Template{
		{DiskBytes: ptr(int64(1000)), SharedBytes: ptr(int64(700)), Shares: &[]api.TemplateShare{{Id: "all", Bytes: 600}, {Id: "two", Bytes: 100}}},
		{DiskBytes: ptr(int64(900)), SharedBytes: ptr(int64(700)), Shares: &[]api.TemplateShare{{Id: "all", Bytes: 600}, {Id: "two", Bytes: 100}}},
		{DiskBytes: ptr(int64(650)), SharedBytes: ptr(int64(600)), Shares: &[]api.TemplateShare{{Id: "all", Bytes: 600}}},
		{DiskBytes: ptr(int64(40)), SharedBytes: ptr(int64(0))},
		// A daemon of an earlier version.
		{SizeBytes: 7, BaseDiskBytes: ptr(int64(3))},
	}
	for i, want := range [][2]int64{{1000, 700}, {900, 700}, {650, 600}, {40, 0}, {10, 0}} {
		if d, s := list[i].Space(); d != want[0] || s != want[1] {
			t.Errorf("template %d: %d, %d; want %v", i, d, s, want)
		}
	}
	if d, s := api.TemplatesSpace(list); d != 300+200+50+40+10+700 || s != 700 {
		t.Errorf("all templates: %d, %d", d, s)
	}
	if d, s := api.TemplatesSpace(nil); d != 0 || s != 0 {
		t.Errorf("no templates: %d, %d", d, s)
	}
}
