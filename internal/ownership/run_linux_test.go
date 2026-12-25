package ownership

import (
	"slices"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/userns"
)

func TestArgs(t *testing.T) {
	plan := userns.Plan{Rootless: true, HostUID: 1000, HostGID: 1000,
		SubUID: userns.Range{Start: 100000, Count: 65536}, SubGID: userns.Range{Start: 100000, Count: 65536}}
	got, err := Args(plan, []string{"/src/-x"}, Options{RootOnly: true, DryRun: true, Since: time.Unix(5, 7), Timeout: time.Second, Skip: []string{"/a"}})
	want := []string{Command, "--root", "1", "--root-only", "--dry-run", "--since", "5000000007", "--timeout", "1s", "--skip", "/a", "--", "/src/-x"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("args %q %v", got, err)
	}
	if err := Main(t.Context(), []string{"--root", "1"}); err == nil {
		t.Error("a command with no path works")
	}
}
