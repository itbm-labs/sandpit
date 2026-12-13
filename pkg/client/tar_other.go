//go:build !unix && !windows

package client

// Open flags of WriteTar. WriteTar still compares each open file with the
// entry that it checked.
const (
	openNonblock = 0
	openNoFollow = 0
)

// setupOS sets no extra rules for ExtractTar on this OS.
func setupOS(*extractor) {}
