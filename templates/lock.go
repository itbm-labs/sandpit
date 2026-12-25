package officialtemplates

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// Pi has more than 100 packages of the npm registry, so its template folder
// has a package-lock.json in place of one build argument for each package.
// npm makes the file, and the recipe takes the downloads from it.

// lockName is the name of the lock file in a template folder.
const lockName = "package-lock.json"

// lockFile is the part of a package-lock.json that this package reads.
type lockFile struct {
	Version int `json:"lockfileVersion"`
	// Packages has the folder of each package as the key, for example
	// "node_modules/a/node_modules/b". The key "" is the project.
	Packages map[string]lockPackage `json:"packages"`
}

type lockPackage struct {
	// Name is the name of the package when it is not the name of its
	// folder.
	Name      string            `json:"name"`
	Version   string            `json:"version"`
	Resolved  string            `json:"resolved"`
	Integrity string            `json:"integrity"`
	Bin       map[string]string `json:"bin"`
	OS        []string          `json:"os"`
	CPU       []string          `json:"cpu"`
	Link      bool              `json:"link"`
}

const lockModules = "node_modules/"

// npmLock adds each package of the lock file of the template folder below
// the folder dir, and the package pkg first. The build arguments versionArg
// and pin have the version and the integrity value of pkg. It returns the
// commands of pkg, with the path of each file in the package.
func (b *layerBuilder) npmLock(pkg, versionArg, pin, dir string) map[string]string {
	version := b.version(versionArg)
	var lf lockFile
	if err := json.Unmarshal(b.files[lockName], &lf); err != nil {
		b.fail("read %s: %w", lockName, err)
		return nil
	}
	first := lockModules + pkg
	main, ok := lf.Packages[first]
	if lf.Version != 3 || !ok {
		b.fail("%s has the version %d, and must have the version 3 and the package %s", lockName, lf.Version, pkg)
		return nil
	}
	if main.Version != version {
		b.fail("%s has %s %s, and ARG %s has %s", lockName, pkg, main.Version, versionArg, version)
		return nil
	}
	p := Pin{Arg: pin, Value: b.arg(pin), URL: NPMTarball(pkg, version), Package: pkg, Version: version, Locked: true}
	if _, p.err = decodeIntegrity(p.Value); p.err == nil && p.Value != main.Integrity {
		p.err = fmt.Errorf("%s has another integrity value", lockName)
	}
	b.pins = append(b.pins, p)

	keys := slices.Sorted(maps.Keys(lf.Packages))
	slices.SortStableFunc(keys, func(x, y string) int { return boolInt(y == first) - boolInt(x == first) })
	for _, key := range keys {
		if key != "" {
			b.lockPackage(key, lf.Packages[key], dir)
		}
	}
	return main.Bin
}

// lockPackage adds one package of a lock file.
func (b *layerBuilder) lockPackage(key string, l lockPackage, dir string) {
	i := strings.LastIndex(key, lockModules)
	if !strings.HasPrefix(key, lockModules) || path.Clean(key) != key || l.Link || len(l.OS)+len(l.CPU) > 0 {
		b.fail("%s: the recipe cannot install %s", lockName, key)
		return
	}
	name, parent := l.Name, ""
	if name == "" {
		name = key[i+len(lockModules):]
	}
	if i > 0 {
		j := strings.LastIndex(key[:i-1], lockModules)
		parent = " of " + key[j+len(lockModules):i-1]
	}
	digest, err := decodeIntegrity(l.Integrity)
	if err != nil || l.Resolved != NPMTarball(name, l.Version) {
		b.fail("%s: %s is not a package of the npm registry with a SHA-512 value", lockName, key)
		return
	}
	var exec []string
	for _, f := range l.Bin {
		if f = path.Clean(f); !slices.Contains(exec, f) {
			exec = append(exec, f)
		}
	}
	slices.Sort(exec)
	b.add(Download{
		Name: name + " " + l.Version + parent, URL: l.Resolved, Hosts: []string{npmHost},
		Algorithm: "sha512", Digest: digest, Format: FormatTarGzip,
		Dir: path.Join(dir, key), Exec: exec, Need: []string{"package.json"}, Repeats: true,
	})
}
