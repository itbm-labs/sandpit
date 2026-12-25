//go:build unix

package diskcopy

import "os"

// syncDir writes the names in the folder dir to the disk.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
