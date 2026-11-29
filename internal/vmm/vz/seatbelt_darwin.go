//go:build darwin && cgo

package vz

/*
#include <stdint.h>
#include <stdlib.h>

// The prototypes of <sandbox.h>. The header marks sandbox_init as
// deprecated, but macOS has no other public call that applies a profile
// in the sandbox profile language.
int sandbox_init(const char *profile, uint64_t flags, char **errorbuf);
void sandbox_free_error(char *errorbuf);
*/
import "C"

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"
)

// maxSeatbeltError limits the error text of sandbox_init in an error.
const maxSeatbeltError = 512

// applySeatbelt applies the Seatbelt profile (an SBPL text, see
// seatbeltProfile) to the whole process. A profile cannot be removed, and
// a second profile can only add limits.
func applySeatbelt(profile string) error {
	if strings.IndexByte(profile, 0) >= 0 {
		return errors.New("the Seatbelt profile has a zero byte")
	}
	cs := C.CString(profile)
	defer C.free(unsafe.Pointer(cs))
	var cerr *C.char
	// Flags 0: the profile is an SBPL text, not the name of a profile.
	if C.sandbox_init(cs, 0, &cerr) != 0 {
		msg := "no reason given"
		if cerr != nil {
			msg = cleanLine([]byte(C.GoString(cerr)))
			C.sandbox_free_error(cerr)
		}
		if len(msg) > maxSeatbeltError {
			msg = msg[:cutAt([]byte(msg), maxSeatbeltError)] + "..."
		}
		return fmt.Errorf("sandbox_init: %s", msg)
	}
	return nil
}
