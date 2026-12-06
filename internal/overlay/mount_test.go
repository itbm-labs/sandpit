package overlay

import "testing"

func TestMountOptions(t *testing.T) {
	for _, tc := range []struct {
		fd          int
		upper, work string
		userXattr   bool
		want        string
	}{
		{7, "/data/review/upper", "/data/review/work", false,
			"lowerdir=/proc/self/fd/7,upperdir=/data/review/upper,workdir=/data/review/work,redirect_dir=nofollow,metacopy=off,index=off"},
		{12, "/u", "/w", true,
			"lowerdir=/proc/self/fd/12,upperdir=/u,workdir=/w,redirect_dir=nofollow,metacopy=off,index=off,userxattr"},
		{3, `/a,b:c\d/upper`, "/x,y", false,
			`lowerdir=/proc/self/fd/3,upperdir=/a\,b\:c\\d/upper,workdir=/x\,y,redirect_dir=nofollow,metacopy=off,index=off`},
	} {
		if got := MountOptions(tc.fd, tc.upper, tc.work, tc.userXattr); got != tc.want {
			t.Errorf("MountOptions = %q, want %q", got, tc.want)
		}
	}
}

func TestEntryPerm(t *testing.T) {
	if got := (Entry{Mode: 0o104755}).Perm(); got != 0o4755 {
		t.Fatalf("Perm = %o", got)
	}
}
