package api

// Space returns the disk space of the template, and the part of it that
// other templates or kits also use. A removal of the template frees the
// difference. A daemon of an earlier version gives only the sizes of the
// root file system and the base disk, and no shared part.
func (t *Template) Space() (disk, shared int64) {
	if t.DiskBytes == nil {
		disk = t.SizeBytes
		if t.BaseDiskBytes != nil {
			disk += *t.BaseDiskBytes
		}
		return disk, 0
	}
	disk = *t.DiskBytes
	if t.SharedBytes != nil {
		shared = min(*t.SharedBytes, disk)
	}
	return disk, shared
}

// TemplatesSpace returns the disk space of the templates of one answer
// together, and the part of it that templates share. It counts the space
// that several templates share one time.
func TemplatesSpace(list []Template) (disk, shared int64) {
	seen := map[string]bool{}
	for i := range list {
		d, sh := list[i].Space()
		disk += d - sh
		if list[i].Shares == nil {
			continue
		}
		for _, s := range *list[i].Shares {
			if !seen[s.Id] {
				seen[s.Id] = true
				disk += s.Bytes
				shared += s.Bytes
			}
		}
	}
	return disk, shared
}
