//go:build darwin && cgo

package fsevents

// This file has the callback of the FSEvents stream. cgo allows only
// declarations in the preamble of a file with an export, so the C code is
// in fsevents_darwin.go.

/*
#include <stddef.h>
#include <stdint.h>
*/
import "C"

import "runtime/cgo"

// sandpitFSEvents is the callback of a stream. handle is the cgo.Handle of
// the stream. The Source deletes the handle only after the stream stopped
// and the last callback returned.
//
//export sandpitFSEvents
func sandpitFSEvents(handle C.uintptr_t, n C.size_t, paths **C.char, flags *C.uint32_t) {
	st, ok := cgo.Handle(handle).Value().(*stream)
	if !ok {
		return
	}
	st.deliver(int(min(n, C.size_t(1<<30))), paths, flags)
}
