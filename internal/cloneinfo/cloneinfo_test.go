package cloneinfo

import "testing"

func TestTexts(t *testing.T) {
	for _, c := range []struct {
		commits, files, stashes int
		lost, short             string
	}{
		{0, 0, 0, "", ""},
		{1, 0, 0, "1 commit that is not on the host", "1 commit"},
		{2, 1, 0, "2 commits that are not on the host and 1 file that is not committed", "2 commits, 1 file"},
		{0, 3, 1, "3 files that are not committed and 1 Git stash entry", "3 files, 1 stash"},
		{1, 2, 2, "1 commit that is not on the host, 2 files that are not committed and 2 Git stash entries", "1 commit, 2 files, 2 stashes"},
	} {
		if got := Lost(c.commits, c.files, c.stashes); got != c.lost {
			t.Errorf("Lost(%d, %d, %d) = %q", c.commits, c.files, c.stashes, got)
		}
		if got := Short(c.commits, c.files, c.stashes); got != c.short {
			t.Errorf("Short(%d, %d, %d) = %q", c.commits, c.files, c.stashes, got)
		}
	}
}
