//go:build e2e

package e2e

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// lowerLayer makes the files of the first saved template. The random file
// makes the layer larger than the minimum of a shared base disk
// (minSharedBytes of internal/templates).
const lowerLayer = `set -e
umask 022
dd if=/dev/urandom of=/opt/big bs=1M count=80 2>/dev/null
mkdir -p /opt/keep /opt/replaced/sub /opt/changed
echo lower > /opt/gone
echo lower > /opt/keep/file
echo lower > /opt/replaced/old
echo lower > /opt/replaced/sub/old
echo lower > /opt/changed/file
echo lower > /opt/linked
printf 'lower\n' > /opt/program
chmod 4755 /opt/program
chown 12:34 /opt/keep/file
chmod 0750 /opt/keep
ln -s keep/file /opt/link`

// upperLayer changes the files of lowerLayer: it removes a file, puts a new
// folder in the place of a folder, changes a file and the mode of a folder,
// and makes a hard link to a file of the lower layer.
const upperLayer = `set -e
umask 022
rm /opt/gone
rm -r /opt/replaced
mkdir /opt/replaced
echo upper > /opt/replaced/new
echo upper >> /opt/changed/file
chmod 0700 /opt/changed
ln /opt/linked /opt/linked2
rm /opt/link
mkdir /opt/link
echo upper > /opt/link/file`

// readLayers prints the files of the two layers.
const readLayers = `set -e
cd /opt
cat keep/file replaced/new changed/file linked2 link/file program
ls -A replaced
ls -A link
stat -c '%n %a %u %g %F' keep keep/file changed program link
[ "$(stat -c %i linked)" = "$(stat -c %i linked2)" ] && echo same
[ ! -e gone ] && [ ! -e replaced/old ] && echo removed
stat -c %s big
echo write > keep/new && cat keep/new`

const wantLayers = `lower
upper
lower
upper
lower
upper
lower
new
file
keep 750 0 0 directory
keep/file 644 12 34 regular file
changed 700 0 0 directory
program 4755 0 0 regular file
link 755 0 0 directory
same
removed
83886080
write
`

// TestSharedLayers saves a template from a sandbox of a saved template. The
// second template shares the layers of the first one: the folders on the
// gVisor backend, and the base disk on a microVM backend. A sandbox of it has
// the right files, also after the removal of the first template and a new
// start of the daemon.
func TestSharedLayers(t *testing.T) {
	requireSuite(t)
	// A daemon of its own: the test removes templates.
	d := NewDaemon(t)
	lower, lowerNorm := d.saveRef(t, "lower")
	upper, upperNorm := d.saveRef(t, "upper")

	sb := d.CreateShell(t, "")
	d.rootSh(t, sb.Name, lowerLayer)
	if r := d.saveTemplate(t, "--stop", sb.Name, lower); r.Code != 0 {
		t.Fatalf("save: %s", r)
	}
	name := d.runSaved(t, lower)
	d.rootSh(t, name, upperLayer)
	r := d.saveTemplate(t, "--stop", name, upper)
	if r.Code != 0 {
		t.Fatalf("save: %s", r)
	}
	t.Logf("the second save:\n%s", r)
	saved := d.runSaved(t, upper)
	if out := d.rootSh(t, saved, readLayers); out != wantLayers {
		t.Errorf("the files of a sandbox of %s:\n%s\nwant:\n%s", upper, out, wantLayers)
	}

	// The new template needs only the space of its own layer.
	tp := d.findTemplate(t, upperNorm)
	if tp == nil || tp.DiskBytes == nil || tp.SharedBytes == nil {
		t.Fatalf("the template %s: %+v", upper, tp)
	}
	t.Logf("disk_bytes %d, shared_bytes %d", *tp.DiskBytes, *tp.SharedBytes)
	if own := *tp.DiskBytes - *tp.SharedBytes; *tp.SharedBytes < 80<<20 || own > 60<<20 {
		t.Errorf("the template %s has %d bytes of its own and shares %d", upper, own, *tp.SharedBytes)
	}
	checkLayersDisk(t, d, saved, *tp, d.findTemplate(t, lowerNorm))

	// The first template goes. The files that the second one uses stay.
	d.MustRun(t, "rm", "-f", sb.Name, name)
	d.MustRun(t, "template", "rm", lowerNorm)
	d.MustRun(t, "stop", saved)
	d.Restart(t)
	d.MustRun(t, "start", saved)
	d.WaitState(t, saved, api.SandboxStateRunning, stateTimeout)
	if out := d.rootSh(t, saved, `cat /opt/keep/file /opt/keep/new /opt/replaced/new`); out != "lower\nwrite\nupper\n" {
		t.Errorf("the files after the removal of %s: %q", lower, out)
	}
	if r := d.Run(t, "template", "rm", upperNorm); r.Code == 0 || !strings.Contains(r.Stderr, "in use") {
		t.Errorf("template rm of a template in use: %s", r)
	}
}
