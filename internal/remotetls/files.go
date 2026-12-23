package remotetls

import (
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
)

// joinPath joins a folder and a file name.
func joinPath(dir, name string) string { return filepath.Join(dir, name) }

// ensureDir makes the folder of the certificates with mode 0700, and sets
// the mode of a folder that exists.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("remote TLS: make the folder %s: %w", dir, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("remote TLS: set the mode of the folder %s: %w", dir, err)
		}
	}
	return nil
}

// readLimited reads a regular file of at most MaxFileSize bytes. what is
// the name of the file in errors, for example the settings key. The
// errors never have the data of the file.
func readLimited(path, what string) ([]byte, error) {
	// Check the type before the open, because the open of a FIFO waits
	// for a writer.
	before, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("remote TLS: read %s: %w", what, err)
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("remote TLS: %s (%s) is not a regular file", what, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("remote TLS: read %s: %w", what, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("remote TLS: read %s: %w", what, err)
	}
	if !fi.Mode().IsRegular() || !os.SameFile(before, fi) {
		return nil, fmt.Errorf("remote TLS: %s (%s) changed while the daemon opened it", what, path)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		clear(data)
		return nil, fmt.Errorf("remote TLS: read %s: %w", what, err)
	}
	if len(data) > MaxFileSize {
		clear(data)
		return nil, fmt.Errorf("remote TLS: %s (%s) is larger than %d bytes", what, path, MaxFileSize)
	}
	return data, nil
}

// readCertFile reads the certificates of a PEM file. The first one comes
// first in the result.
func readCertFile(path, what string) ([]*x509.Certificate, error) {
	data, err := readLimited(path, what)
	if err != nil {
		return nil, err
	}
	certs, err := parseCerts(data)
	if err != nil {
		return nil, fmt.Errorf("remote TLS: %s (%s): %w", what, path, err)
	}
	return certs, nil
}

// readKeyFile reads the key file of your own server certificate. It logs
// a warning when other users can read the file. The caller clears the
// result.
func readKeyFile(path string, log *slog.Logger) ([]byte, error) {
	data, err := readLimited(path, "remote.tls.key_file")
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
			log.Warn("other users can read the file of remote.tls.key_file; set its mode to 0600", "path", path, "mode", fmt.Sprintf("%04o", fi.Mode().Perm()))
		}
	}
	return data, nil
}

// writeCertFile writes a public certificate atomically with mode 0644.
func writeCertFile(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("remote TLS: write the certificate %s: %w", path, err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return fmt.Errorf("remote TLS: write the certificate %s: %w", path, err)
	}
	if err = f.Chmod(0o644); err != nil {
		return fmt.Errorf("remote TLS: write the certificate %s: %w", path, err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("remote TLS: write the certificate %s: %w", path, err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("remote TLS: write the certificate %s: %w", path, err)
	}
	if err = os.Rename(tmp, path); err != nil {
		return fmt.Errorf("remote TLS: write the certificate %s: %w", path, err)
	}
	return nil
}
