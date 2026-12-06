package guestproto

// Layer export.
//
// An export VM reads the read-write disk of a stopped microVM sandbox and
// writes its changes as one OCI layer. The daemon boots the VM with a
// BootConfig of mode BootModeExport: one disk, no base disk, no shares and
// no network card. The guest agent of an export VM serves only hello,
// health, shutdown and OpLayerExport.
//
//   - OpLayerExport: Request.Exclude gives the guest paths to leave out.
//     After an OK Response frame, the guest writes the tar stream of the
//     layer in FrameLayerData frames (typed frames, see WriteTyped), each
//     with at most MaxLayerData bytes. At the end, it writes one
//     FrameLayerEnd frame with a LayerEnd as JSON. A frame of another type
//     ends the stream with an error.
//
// The layer comes from the guest and is untrusted. The daemon parses it
// again before it makes a template.

// Boot mode, operation and feature of the layer export.
const (
	// BootModeExport boots an export VM.
	BootModeExport = "export"
	// OpLayerExport writes the changes of the disk as an OCI layer.
	// Feature: FeatureLayerExport.
	OpLayerExport = "layer.export"
	// FeatureLayerExport is the feature of OpLayerExport. Only an export
	// VM lists it.
	FeatureLayerExport = "layer-export"
)

// Frame types of an OpLayerExport stream.
const (
	// FrameLayerData carries data of the tar stream.
	FrameLayerData byte = 32
	// FrameLayerEnd ends the stream. Its data is a LayerEnd as JSON.
	FrameLayerEnd byte = 33
)

// MaxLayerData is the largest data of a FrameLayerData frame.
const MaxLayerData = 256 << 10

// LayerEnd is the data of the FrameLayerEnd frame. The data is untrusted.
type LayerEnd struct {
	// OK tells that the guest wrote the whole layer.
	OK bool `json:"ok"`
	// Error tells why the export failed.
	Error string `json:"error,omitempty"`
	// Entries is the number of tar entries of the layer.
	Entries int64 `json:"entries"`
	// Bytes is the number of bytes of the tar stream.
	Bytes int64 `json:"bytes"`
}
