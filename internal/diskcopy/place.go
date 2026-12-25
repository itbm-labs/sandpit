package diskcopy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Place moves the entries names from the folder staged to the folder live.
// An entry that live has goes to the folder old first, so old then has the
// state before Place. The names are relative slash paths, for example
// "review/upper". The three folders must be on one file system.
//
// Each step is one rename. When the computer stops during Place, the same
// call completes it. An entry that staged does not have stays as it is in
// live. With no old, live must not have the entries.
func Place(live, staged, old string, names []string) error {
	dirs := map[string]bool{}
	move := func(from, to string) error {
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
		dirs[filepath.Dir(from)], dirs[filepath.Dir(to)] = true, true
		return nil
	}
	for _, n := range names {
		rel := filepath.FromSlash(n)
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("bad name %q", n)
		}
		from, to := filepath.Join(staged, rel), filepath.Join(live, rel)
		if ok, err := exists(from); err != nil {
			return err
		} else if !ok {
			continue
		}
		if ok, err := exists(to); err != nil {
			return err
		} else if ok {
			if old == "" {
				return fmt.Errorf("%s exists", to)
			}
			keep := filepath.Join(old, rel)
			if ok, err := exists(keep); err != nil {
				return err
			} else if ok {
				return fmt.Errorf("%s and %s exist", to, keep)
			}
			if err := move(to, keep); err != nil {
				return err
			}
		}
		if err := move(from, to); err != nil {
			return err
		}
	}
	for d := range dirs {
		if err := syncDir(d); err != nil {
			return err
		}
	}
	return nil
}

func exists(p string) (bool, error) {
	_, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
