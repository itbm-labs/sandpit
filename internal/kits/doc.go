// Package kits reads kits of the Kit Specification v3 and composes them.
//
// A kit is an OCI image with a descriptor in the manifest annotation
// vnd.docker.sandbox.kit.descriptor. A descriptor has the kind workload or
// mixin, and it asks for typed capabilities. This package uses the library
// of the specification (github.com/docker/sandbox-kit-spec/v3, version
// SpecVersion) for the grammar: the packages spec, resolve, assemble, fetch
// and load. It has no grammar of its own, and no dependency on the daemon.
//
// The parts:
//
//   - ParseRef parses a kit reference: a registry reference, an OCI layout
//     ("oci-layout:PATH[:TAG]") or a kit folder. The daemon accepts only
//     the first two kinds. The CLI builds a folder first.
//   - A Source gives kits. A BlobSource also opens the blobs of all its
//     kits by digest. NewLoader turns a Source into a load.Loader that
//     checks the limits of this package and the digests. It refuses a
//     published set (kind: set), because the build turns a set into one
//     kit. NewLayoutSource reads OCI layouts.
//   - Claim records the capability types that Sandpit applies. Each
//     capability handler of the daemon claims its types, and only when it
//     can apply them on this host. Claimed gives the list for the API.
//   - A Selector accepts the capability requests of the claimed types that
//     the user did not turn off. The library refuses a required request
//     that the Selector refuses, and skips an optional one.
//   - Compose loads, selects and composes the kits. The Composition holds
//     the composed image, the selected declarations, the selection records,
//     a deterministic lock and the permission surface. Compose also checks
//     the lifecycle hooks and files against the limits of the guest.
//   - KitState is what the daemon keeps of a composition with the sandbox
//     state. A restart restores it and does not select again. Restore
//     refuses a state in which a descriptor asks for more than the lock
//     and the surface record.
//
// All kit data is untrusted. Each read has a limit (see limits.go), and
// each error message is cleaned. Errors do not repeat kit argument values
// or environment values, because they can be private. Errors remove each
// such value of 4 bytes or more. An error about an argument value that the
// kit refuses gives only the name of the argument.
package kits
