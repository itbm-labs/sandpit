//go:build !linux && !darwin

package update

// userWritable is false on systems other than Linux and macOS. On
// Windows, the installer is per machine (see Installable). The app has
// no builds for other systems.
func userWritable(string) (bool, string) {
	return false, noteManaged
}
