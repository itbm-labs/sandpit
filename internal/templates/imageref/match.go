package imageref

import "strings"

// Match tells if the pattern of an image reference matches ref. The pattern
// matches the whole reference. "*" matches any text in one part between "/"
// characters, and a part "**" matches any number of parts. A pattern with no
// tag and no digest also matches the reference with a tag or a digest:
// "ghcr.io/acme/node" matches "ghcr.io/acme/node:1.2" and
// "ghcr.io/acme/node@sha256:...".
func Match(pattern, ref string) bool {
	if pattern == "" || ref == "" {
		return false
	}
	if matchParts(strings.Split(pattern, "/"), strings.Split(ref, "/")) {
		return true
	}
	// A pattern with no tag and no digest also matches the reference
	// with them.
	if name, ok := refName(ref); ok && !hasTagOrDigest(pattern) {
		return matchParts(strings.Split(pattern, "/"), strings.Split(name, "/"))
	}
	return false
}

// refName returns ref without its tag and digest. It returns false when
// ref has neither.
func refName(ref string) (string, bool) {
	name := ref
	if i := strings.IndexByte(name, '@'); i >= 0 {
		name = name[:i]
	}
	last := strings.LastIndexByte(name, '/')
	if i := strings.LastIndexByte(name, ':'); i > last {
		name = name[:i]
	}
	return name, name != ref
}

// hasTagOrDigest tells if a pattern has a tag or a digest in its last
// part.
func hasTagOrDigest(pattern string) bool {
	last := pattern[strings.LastIndexByte(pattern, '/')+1:]
	return strings.ContainsAny(last, ":@")
}

// matchParts matches the parts of a pattern against the parts of a
// reference. A part "**" matches any number of parts, also none.
func matchParts(pat, parts []string) bool {
	// The number of "**" parts is small, because the callers limit the
	// length of a pattern. But a plain recursion could take time for many
	// of them. This loop backtracks to the last "**" only, which is enough
	// because each "**" matches any number of parts.
	pi, ri := 0, 0
	starP, starR := -1, 0
	for ri < len(parts) {
		switch {
		case pi < len(pat) && pat[pi] == "**":
			starP, starR = pi, ri
			pi++
		case pi < len(pat) && matchPart(pat[pi], parts[ri]):
			pi++
			ri++
		case starP >= 0:
			starR++
			pi, ri = starP+1, starR
		default:
			return false
		}
	}
	for pi < len(pat) && pat[pi] == "**" {
		pi++
	}
	return pi == len(pat)
}

// matchPart matches one part of a pattern, where "*" matches any text,
// against one part of a reference.
func matchPart(pat, s string) bool {
	pi, si := 0, 0
	starP, starS := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pat) && pat[pi] == '*':
			starP, starS = pi, si
			pi++
		case pi < len(pat) && pat[pi] == s[si]:
			pi++
			si++
		case starP >= 0:
			starS++
			pi, si = starP+1, starS
		default:
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}
