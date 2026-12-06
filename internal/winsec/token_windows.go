package winsec

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tokenIsAppContainer is the token information class TokenIsAppContainer,
// which golang.org/x/sys/windows does not name.
const tokenIsAppContainer = 29

// currentSID caches the user SID of this process: the token of a process
// keeps its user for the life of the process.
var currentSID = sync.OnceValues(func() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read the user of this process: %w", err)
	}
	return u.User.Sid.String(), nil
})

// CurrentUserSID returns the user SID of this process, for example
// S-1-5-21-1004336348-1177238915-682003330-1001.
func CurrentUserSID() (string, error) { return currentSID() }

// TokenInfo reads the access token of the process with the ID pid. It
// fails for a process that this process may not open, for example a
// process of another user.
func TokenInfo(pid int) (Info, error) {
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return Info{}, fmt.Errorf("bad process ID %d", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return Info{}, fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	var t windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t); err != nil {
		return Info{}, fmt.Errorf("open the token of process %d: %w", pid, err)
	}
	defer t.Close()
	return ReadToken(t)
}

// ReadToken reads an access token that has TOKEN_QUERY access.
func ReadToken(t windows.Token) (Info, error) {
	u, err := t.GetTokenUser()
	if err != nil {
		return Info{}, fmt.Errorf("read the user of the token: %w", err)
	}
	info := Info{SID: u.User.Sid.String()}
	if info.Restricted, err = t.IsRestricted(); err != nil {
		return Info{}, fmt.Errorf("read the restrictions of the token: %w", err)
	}
	var ac, n uint32
	if err := windows.GetTokenInformation(t, tokenIsAppContainer, (*byte)(unsafe.Pointer(&ac)), uint32(unsafe.Sizeof(ac)), &n); err != nil {
		return Info{}, fmt.Errorf("read the AppContainer flag of the token: %w", err)
	}
	info.AppContainer = ac != 0
	if info.Integrity, err = integrityLevel(t); err != nil {
		return Info{}, fmt.Errorf("read the integrity level of the token: %w", err)
	}
	return info, nil
}

// maxTokenInfo limits the buffer for one token information class.
const maxTokenInfo = 64 << 10

// integrityLevel returns the last part of the integrity label SID of t.
func integrityLevel(t windows.Token) (uint32, error) {
	n := uint32(64)
	for {
		b := make([]byte, n)
		err := windows.GetTokenInformation(t, windows.TokenIntegrityLevel, &b[0], uint32(len(b)), &n)
		if err == nil {
			label := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&b[0]))
			sid := label.Label.Sid
			if sid == nil || !sid.IsValid() || sid.SubAuthorityCount() == 0 {
				return 0, errors.New("the integrity label has no level")
			}
			level := sid.SubAuthority(uint32(sid.SubAuthorityCount()) - 1)
			runtime.KeepAlive(b)
			return level, nil
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || n <= uint32(len(b)) || n > maxTokenInfo {
			return 0, err
		}
	}
}
