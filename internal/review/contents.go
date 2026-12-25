package review

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Contents gets the content of the sandbox files of changes from f, and
// calls fn for each of them, in order. Each change must have a file on the
// sandbox side, of at most max bytes. The content is guest data. A read of it
// gives an error in place of io.EOF when it is not the content of the list,
// so fn must read all of it before it uses it.
func Contents(ctx context.Context, changes []*Change, f Fetcher, max int64, fn func(c *Change, data io.Reader) error) error {
	for len(changes) > 0 {
		batch := changes[:min(len(changes), guestproto.MaxReviewGetPaths)]
		changes = changes[len(batch):]
		want := make([]guestproto.ReviewEntry, len(batch))
		paths := make([]string, len(batch))
		for i, c := range batch {
			if c.entry == nil || c.entry.Type != guestproto.ReviewFile {
				return fmt.Errorf("the change %s has no sandbox file", quote(c.Path))
			}
			want[i], paths[i] = *c.entry, c.entry.Path
		}
		if f == nil {
			return errors.New("there is no fetcher for the content of the sandbox files")
		}
		rc, err := f.Fetch(ctx, paths)
		if err != nil {
			return cleanErr("get the files of the sandbox", err)
		}
		i := 0
		err = readGuestTar(ctx, rc, want, max, func(_ *guestproto.ReviewEntry, r io.Reader) error {
			c := batch[i]
			i++
			return fn(c, r)
		})
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
