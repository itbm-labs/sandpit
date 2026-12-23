// Package neterr finds the reason of a network error on each system.
//
// On Windows, a socket call fails with a Winsock error number, for example
// WSAEADDRINUSE (10048). The constant syscall.EADDRINUSE of Go is another,
// invented number there, and errors.Is does not match the two. So a check
// such as errors.Is(err, syscall.EADDRINUSE) is never true on Windows. Is
// makes the same check on all systems.
package neterr

import (
	"errors"
	"runtime"
	"syscall"
)

// windowsErrnos are the Windows error numbers for each POSIX error: the
// Winsock errors, and for EPIPE the errors of a named pipe whose other end
// closed.
var windowsErrnos = map[syscall.Errno][]syscall.Errno{
	syscall.EACCES:        {10013},         // WSAEACCES
	syscall.EMFILE:        {10024},         // WSAEMFILE
	syscall.EMSGSIZE:      {10040},         // WSAEMSGSIZE
	syscall.EAFNOSUPPORT:  {10047},         // WSAEAFNOSUPPORT
	syscall.EADDRINUSE:    {10048},         // WSAEADDRINUSE
	syscall.EADDRNOTAVAIL: {10049},         // WSAEADDRNOTAVAIL
	syscall.ENETUNREACH:   {10051},         // WSAENETUNREACH
	syscall.ECONNABORTED:  {10053},         // WSAECONNABORTED
	syscall.ECONNRESET:    {10054},         // WSAECONNRESET
	syscall.ENOBUFS:       {10055},         // WSAENOBUFS
	syscall.ECONNREFUSED:  {10061},         // WSAECONNREFUSED
	syscall.EPIPE:         {109, 232, 233}, // ERROR_BROKEN_PIPE, ERROR_NO_DATA, ERROR_PIPE_NOT_CONNECTED
}

// Is tells if err is one of the POSIX errors errnos, or the Windows error
// for one of them on Windows.
func Is(err error, errnos ...syscall.Errno) bool {
	return is(runtime.GOOS, err, errnos)
}

func is(goos string, err error, errnos []syscall.Errno) bool {
	for _, e := range errnos {
		if errors.Is(err, e) {
			return true
		}
		if goos != "windows" {
			continue
		}
		for _, w := range windowsErrnos[e] {
			if errors.Is(err, w) {
				return true
			}
		}
	}
	return false
}
