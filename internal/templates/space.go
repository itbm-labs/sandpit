package templates

import (
	"os"
	"slices"
	"strings"
)

// Space is the disk space of a template in the store.
type Space struct {
	// Bytes is all the disk space that the template uses: its blobs, its
	// root file systems and its disks.
	Bytes int64
	// Shares are the parts of Bytes that other templates or kits also use.
	// There is one Share for each group of templates.
	Shares []Share
}

// Share is a part of the disk space that a group of templates uses together.
// Each template of the group has the Share with the same ID, so a sum over
// several templates counts each ID one time. An ID is valid only in one
// answer of Store.Space.
type Share struct {
	ID    string
	Bytes int64
}

// Shared returns the bytes that other templates or kits also use. A removal
// of the template does not free them.
func (sp Space) Shared() (n int64) {
	for _, sh := range sp.Shares {
		n += sh.Bytes
	}
	return n
}

// Space returns the disk space of each template and kit, by digest.
func (s *Store) Space() map[string]Space { return s.impl.space() }

func (s *store) space() map[string]Space {
	// A part is a blob, a folder of a root file system or a disk. The
	// records with a part are its users.
	type part struct {
		bytes int64
		users []string
	}
	parts := map[string]*part{}
	s.mu.Lock()
	out := make(map[string]Space, len(s.recs))
	for d, r := range s.recs {
		out[d] = Space{}
		add := func(name string, n int64) {
			p := parts[name]
			if p == nil {
				p = &part{bytes: n}
				parts[name] = p
			}
			if !slices.Contains(p.users, d) {
				p.users = append(p.users, d)
			}
		}
		for _, b := range r.allBlobs() {
			add(b, -1)
		}
		for _, p := range r.trees() {
			add(p.Path, p.Bytes)
		}
		for _, p := range r.disks() {
			add(disksName+"/"+p.Name, p.Bytes)
		}
	}
	s.mu.Unlock()

	shares := map[string]*Share{}
	for name, p := range parts {
		if p.bytes < 0 {
			// A blob. The records do not have the sizes of all blobs.
			p.bytes = 0
			if f, err := s.blobPathStr(name); err == nil {
				if fi, err := os.Lstat(f); err == nil {
					p.bytes = fi.Size()
				}
			}
		}
		for _, d := range p.users {
			sp := out[d]
			sp.Bytes += p.bytes
			out[d] = sp
		}
		if len(p.users) > 1 && p.bytes > 0 {
			slices.Sort(p.users)
			group := strings.Join(p.users, " ")
			sh := shares[group]
			if sh == nil {
				sh = &Share{ID: layersID(nil, p.users)[:12]}
				shares[group] = sh
			}
			sh.Bytes += p.bytes
		}
	}
	for group, sh := range shares {
		for d := range strings.SplitSeq(group, " ") {
			sp := out[d]
			sp.Shares = append(sp.Shares, *sh)
			out[d] = sp
		}
	}
	for _, sp := range out {
		slices.SortFunc(sp.Shares, func(a, b Share) int { return strings.Compare(a.ID, b.ID) })
	}
	return out
}
