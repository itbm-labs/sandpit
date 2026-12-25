package officialtemplates

import "fmt"

// Pin is a pinned checksum of a Dockerfile: the value of one build
// argument. Tools use the pins to update and to check the values after a
// change of a version ("make agent-pins").
type Pin struct {
	// Arg is the name of the build argument, and Value its value in the
	// Dockerfile. The value can be out of date or not valid.
	Arg   string
	Value string
	// URL is the https URL of the file with this checksum.
	URL string

	// Package and Version name the npm package. They are empty for a file
	// that is not in the npm registry: Value is then the SHA-256 of the
	// file.
	Package string
	Version string
	// Parent is the package that has this one as a dependency, with the
	// name Dependency. It is empty for the package of the agent.
	Parent     string
	Dependency string

	// err tells why Value is not valid.
	err error
}

// Pins returns each pinned checksum of the template, for all platforms. It
// also accepts a value that is not valid, so that a tool can correct it.
func (t Template) Pins() ([]Pin, error) {
	fl, err := t.Files()
	if err != nil {
		return nil, err
	}
	recipe := recipes[t.Name]
	if recipe == nil {
		return nil, fmt.Errorf("the template %s has no recipe", t.Name)
	}
	df, err := parseDockerfile(string(fl[t.Dockerfile()]))
	if err != nil {
		return nil, fmt.Errorf("read the Dockerfile of the template %s: %w", t.Name, err)
	}
	var out []Pin
	seen := map[string]bool{}
	for _, p := range Platforms() {
		b := &layerBuilder{p: p, df: df, hosts: t.Hosts}
		recipe(b)
		if b.err != nil {
			return nil, fmt.Errorf("the %s template: %w", t.Name, b.err)
		}
		for _, pin := range b.pins {
			if !seen[pin.Arg] {
				seen[pin.Arg] = true
				out = append(out, pin)
			}
		}
	}
	return out, nil
}
