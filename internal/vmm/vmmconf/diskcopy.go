package vmmconf

// DiskCopyMessage is one JSON line on the standard output of
// "sandpit-vmm disk-copy".
type DiskCopyMessage struct {
	// Done are the bytes that the command copied until now.
	Done int64 `json:"done,omitempty"`
	// Pause tells that the command waits for a line on its standard
	// input: the driver must stop the writes of the guest first.
	Pause bool `json:"pause,omitempty"`
	// Resume tells that the guest can write again.
	Resume bool `json:"resume,omitempty"`
	// End tells that the copy is complete.
	End bool `json:"end,omitempty"`
	// Cloned tells that the copy shares its blocks with the source. Only
	// the last message has it.
	Cloned bool `json:"cloned,omitempty"`
	// Full tells that the command ends with an error because the disk of
	// the host is full.
	Full bool `json:"full,omitempty"`
}
