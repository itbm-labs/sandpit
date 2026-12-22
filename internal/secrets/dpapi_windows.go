package secrets

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Windows fallback for the secret file. Windows has no systemd-creds,
// so the file backend encrypts the file with DPAPI (CryptProtectData) in
// the user scope: only the same Windows user can decrypt it. DPAPI can
// also fail in a logon session with no credentials. Then dpapiCrypters
// finds no crypter, and the file is not encrypted.

func init() {
	findCryptersFn = dpapiCrypters
	// The error of sdcreds.go names systemd-creds, which Windows does not
	// have.
	errNoCrypter = errors.New("the secret file is encrypted with DPAPI, but DPAPI cannot decrypt it for this Windows user and logon session")
}

// dpapiEntropy is extra input to DPAPI. Another program of the same user
// must also know it to decrypt the file with CryptUnprotectData.
var dpapiEntropy = []byte("sandpit-secrets")

// dpapiDescription is the description that DPAPI keeps in the encrypted
// data. It is not secret.
const dpapiDescription = "Sandpit secrets"

// dpapi encrypts the secret file with DPAPI in the user scope.
type dpapi struct{}

func (dpapi) mode() string { return "DPAPI" }

// backendName gives the file backend the name BackendFileDPAPI.
func (dpapi) backendName() string { return BackendFileDPAPI }

func (dpapi) encrypt(plain []byte) ([]byte, error) {
	in, err := dataBlob(plain)
	if err != nil {
		return nil, fmt.Errorf("DPAPI encrypt: %w", err)
	}
	entropy, _ := dataBlob(dpapiEntropy)
	desc, err := windows.UTF16PtrFromString(dpapiDescription)
	if err != nil {
		return nil, fmt.Errorf("DPAPI encrypt: %w", err)
	}
	var out windows.DataBlob
	// No CRYPTPROTECT_LOCAL_MACHINE: the key is the key of the user.
	if err := windows.CryptProtectData(&in, desc, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("DPAPI encrypt: %w", err)
	}
	return takeDataBlob(&out, false), nil
}

func (dpapi) decrypt(data []byte) ([]byte, error) {
	in, err := dataBlob(data)
	if err != nil {
		return nil, fmt.Errorf("DPAPI decrypt: %w", err)
	}
	entropy, _ := dataBlob(dpapiEntropy)
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("DPAPI decrypt: %w", err)
	}
	return takeDataBlob(&out, true), nil
}

// dataBlob points a DataBlob at b. b must not be empty.
func dataBlob(b []byte) (windows.DataBlob, error) {
	if len(b) == 0 {
		return windows.DataBlob{}, errors.New("no data")
	}
	if uint64(len(b)) > math.MaxUint32 {
		return windows.DataBlob{}, errors.New("the data is too large")
	}
	return windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}, nil
}

// takeDataBlob copies the output of DPAPI and frees it. With wipe set, it
// clears the output first, because the output is plain text.
func takeDataBlob(b *windows.DataBlob, wipe bool) []byte {
	if b.Data == nil {
		return nil
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	src := unsafe.Slice(b.Data, b.Size)
	out := bytes.Clone(src)
	if wipe {
		clear(src)
	}
	return out
}

// dpapiCrypters returns DPAPI when it works for this user: it encrypts and
// decrypts a test value.
func dpapiCrypters() []crypter {
	c := dpapi{}
	want := []byte("sandpit-probe")
	enc, err := c.encrypt(want)
	if err != nil {
		return nil
	}
	got, err := c.decrypt(enc)
	if err != nil || !bytes.Equal(got, want) {
		return nil
	}
	return []crypter{c}
}
