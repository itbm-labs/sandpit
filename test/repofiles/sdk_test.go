package repofiles

import "testing"

// TestSDKLicence checks that each SDK folder has the licence of the
// repository, because the npm package and the Python packages contain only
// files of their own folder.
func TestSDKLicence(t *testing.T) {
	want := read(t, "LICENSE")
	for _, dir := range []string{"sdk/typescript", "sdk/python"} {
		if read(t, dir+"/LICENSE") != want {
			t.Errorf("%s/LICENSE is not the same as LICENSE", dir)
		}
	}
}
