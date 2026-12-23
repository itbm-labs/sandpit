// Package driverplugin is the SDK of Sandpit driver plug-ins.
//
// A driver plug-in is a separate program that gives the Sandpit daemon an
// isolation backend, for example a microVM monitor that Sandpit does not
// have. The daemon starts the program with hashicorp/go-plugin and calls
// it over gRPC. The protocol is in proto/sandpit/driver/v1/driver.proto.
// It mirrors the Go interface of the built-in drivers.
//
// To write a plug-in in Go:
//
//  1. Implement Driver, and the optional interfaces that the backend
//     supports (ChangeExporter, ReviewReader, DiskBuilder, TreeRemover
//     and DiskMover).
//  2. Call Serve in the main function of the program.
//  3. Start a separate helper process for each sandbox. The helper
//     serves the helper protocol of the daemon on a socket in the runtime
//     folder of the sandbox. Package helperkit gives a helper the network
//     stack and the helper protocol.
//  4. Return the helper socket and the guest agent socket from
//     Driver.Endpoints. The daemon connects to them itself, so the data
//     of the sandbox never goes through gRPC.
//
// The helpers and the guests keep running when the plug-in process or the
// daemon stops. A new plug-in process finds them again with
// Driver.Status.
//
// The daemon side uses Client, HostPlugins and DialOptions.
//
// Limits: a request from the daemon is at most MaxRequestSize bytes, and a
// reply or a stream message from the plug-in is at most MaxReplySize
// bytes. Both sides set these limits on gRPC, and both sides check the
// fields of each message (see Spec.Validate). The client treats all text
// from a plug-in as untrusted: it replaces control characters and cuts
// long text.
//
// Package unpack gives a plug-in the safe layer unpacker of the built-in
// drivers.
package driverplugin
