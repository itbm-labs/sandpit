package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/itbm/sandpit/pkg/client"
)

func TestClassifyUnsafeEntry(t *testing.T) {
	link := fmt.Errorf("copy x: %w", &client.UnsafeEntryError{Name: "os-release", Reason: "link target points out of the target folder"})
	code, msg, hint := classify(link)
	if code != exitFailed || !strings.Contains(msg, "os-release") || !strings.Contains(hint, "-L") {
		t.Errorf("link: %d %q %q", code, msg, hint)
	}
	dev := &client.UnsafeEntryError{Name: "null", Reason: "device file"}
	if _, _, hint := classify(dev); strings.Contains(hint, "-L") {
		t.Errorf("device file hint %q", hint)
	}
}
