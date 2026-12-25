package cli

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// removeTree removes a file or a folder of Sandpit. The gVisor backend keeps
// files that belong to the subordinate IDs of the user, which the user
// cannot remove. For these, it uses the driver of the backend, which removes
// them in a user namespace that has the IDs (sandpit-vmm rm).
func removeTree(ctx context.Context, p paths.Paths, tree string) error {
	err := os.RemoveAll(tree)
	if err == nil {
		return nil
	}
	drv, derr := gvisor.New(gvisor.Options{Paths: p})
	if tr, ok := drv.(interface {
		RemoveTree(ctx context.Context, dir string) error
	}); derr == nil && ok {
		if err = tr.RemoveTree(ctx, filepath.Clean(tree)); err == nil {
			return nil
		}
	}
	makeRemovable(tree)
	if os.RemoveAll(tree) == nil {
		return nil
	}
	return err
}

// mountsBelow returns the mount points below dir, with no dir itself.
func mountsBelow(dir string) []string {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	if target, err := realpath.Eval(dir); err == nil {
		dir = target
	}
	return mountsIn(string(b), dir)
}

// mountsIn returns the mount points below dir in the text of
// /proc/self/mountinfo.
func mountsIn(info, dir string) []string {
	prefix := strings.TrimSuffix(filepath.Clean(dir), "/") + "/"
	var out []string
	for line := range strings.Lines(info) {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		if p := unescapeMount(f[4]); strings.HasPrefix(p, prefix) {
			out = append(out, p)
		}
	}
	return out
}

// unescapeMount decodes the octal escapes of mountinfo, for example \040 for
// a space.
func unescapeMount(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
