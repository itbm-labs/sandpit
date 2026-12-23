//go:build windows

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// writeOrgKeyFiles writes a new key pair of "policy org keygen": the public
// key file and the secret key file. On Windows, the file mode does not
// limit the access, because a new file takes the access list of its
// folder. So the system makes the secret key file with a protected access
// list that gives full access to the current user and to LocalSystem only.
// No other account can open the file, also not for a short time before
// the key is in it. As orgpolicy.WriteKeyFiles does, it never writes over a
// file, and it removes the secret key file when it cannot write the public
// key file.
func writeOrgKeyFiles(pubFile, secFile string, pub, sec []byte) error {
	if pubFile == secFile {
		return errors.New("the public key file and the secret key file must be different files")
	}
	if err := writeOwnerOnlyFile(secFile, sec); err != nil {
		return fmt.Errorf("write the secret key file: %w", err)
	}
	if err := writeNewFile(pubFile, pub); err != nil {
		os.Remove(secFile)
		return fmt.Errorf("write the public key file: %w", err)
	}
	return nil
}

// writeOwnerOnlyFile makes the new file path with the access list of
// winsec.OwnerOnlySDDL, and writes data to it. It refuses a path that
// exists, also a link.
func writeOwnerOnlyFile(path string, data []byte) error {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(winsec.OwnerOnlySDDL(sid))
	if err != nil {
		return fmt.Errorf("make the access list: %w", err)
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s exists; the command does not write over a file", path)
		}
		return &fs.PathError{Op: "create", Path: path, Err: err}
	}
	return writeAndClose(os.NewFile(uintptr(h), path), path, data)
}

// writeNewFile makes the new file path with the access list of its folder,
// and writes data to it. It refuses a path that exists, also a link.
func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s exists; the command does not write over a file", path)
		}
		return err
	}
	return writeAndClose(f, path, data)
}

// writeAndClose writes data to the new file f at path and closes it. On an
// error, it removes the file.
func writeAndClose(f *os.File, path string, data []byte) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	return nil
}
