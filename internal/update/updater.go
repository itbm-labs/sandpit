package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/packaging/release"
)

// maxFile is the largest size of a file of a release. A tarball has about
// 200 MB.
const maxFile = 2 << 30

// ErrNoKey tells that this computer cannot check the signature of a
// release: this build has no public key, and there is no cosign program.
var ErrNoKey = errors.New("this build of Sandpit has no public key to check the signature of a release, and cosign is not installed")

// Updater downloads the files of a release and checks them.
type Updater struct {
	Source *Source
	// Keys are the public keys that sign the releases.
	Keys []ssh.PublicKey
	// Cosign is the path of the cosign program, or empty. Updater uses it
	// only when there are no Keys.
	Cosign string
	// Progress gets the state of a download, or is nil. total is -1 when
	// the server does not tell the size.
	Progress func(done, total int64)
}

// New returns an updater with the public keys of this build.
func New(src *Source) (*Updater, error) {
	keys, err := ParseSigners(release.AllowedSigners)
	if err != nil {
		return nil, err
	}
	u := &Updater{Source: src, Keys: keys}
	if p, err := exec.LookPath("cosign"); err == nil {
		u.Cosign = p
	}
	return u, nil
}

// CanVerify tells if this computer can check the signature of a release.
func (u *Updater) CanVerify() bool { return len(u.Keys) > 0 || u.Cosign != "" }

// checksums downloads checksums.txt of a release, checks its signature, and
// returns the SHA-256 of the files. dir is a folder for temporary files.
func (u *Updater) checksums(ctx context.Context, v Version, dir string) (map[string]string, error) {
	if !u.CanVerify() {
		return nil, ErrNoKey
	}
	s := u.Source
	sums, err := s.get(ctx, s.file(v, "checksums.txt"), maxChecksums)
	if err != nil {
		return nil, err
	}
	if len(u.Keys) > 0 {
		sig, err := s.get(ctx, s.file(v, "checksums.txt.sig"), maxSignature)
		if errors.Is(err, errNotFound) {
			return nil, fmt.Errorf("the release %s has no signature, so it is possibly not from the Sandpit project", v)
		}
		if err != nil {
			return nil, err
		}
		if err := VerifySignature(u.Keys, sums, sig); err != nil {
			return nil, fmt.Errorf("the release %s is possibly not from the Sandpit project: %w", v, err)
		}
	} else if err := u.cosign(ctx, v, sums, dir); err != nil {
		return nil, err
	}
	return ParseChecksums(sums), nil
}

// cosign checks the keyless signature of checksums.txt with the cosign
// program. The certificate must be for the release workflow and for the tag
// of this version.
func (u *Updater) cosign(ctx context.Context, v Version, sums []byte, dir string) error {
	bundle, err := u.Source.get(ctx, u.Source.file(v, "checksums.txt.sigstore.json"), maxChecksums)
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "checksums.txt")
	for name, data := range map[string][]byte{file: sums, file + ".sigstore.json": bundle} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			return err
		}
		defer os.Remove(name)
	}
	out, err := exec.CommandContext(ctx, u.Cosign, "verify-blob", "--bundle", file+".sigstore.json",
		"--certificate-identity", "https://github.com/itbm-labs/sandpit/.github/workflows/release.yml@refs/tags/v"+v.String(),
		"--certificate-oidc-issuer", "https://token.actions.githubusercontent.com", file).CombinedOutput()
	if err != nil {
		return fmt.Errorf("the release %s is possibly not from the Sandpit project: cosign says: %.2000s", v, strings.TrimSpace(string(out)))
	}
	return nil
}

// errSum tells that a download is not the file of the release.
var errSum = errors.New("the download does not agree with its SHA-256 in checksums.txt. It is possibly not complete, or a proxy changed it")

// download gets a file of a release into the folder dir. names are the
// possible names of the file. It returns the path. The file is complete and
// agrees with the signed checksums.txt.
func (u *Updater) download(ctx context.Context, v Version, names []string, dir string) (string, error) {
	sums, err := u.checksums(ctx, v, dir)
	if err != nil {
		return "", err
	}
	for _, name := range names {
		sum, ok := sums[name]
		if !ok {
			continue
		}
		file := filepath.Join(dir, name)
		if have, err := fileSum(file); err == nil && have == sum {
			return file, nil
		}
		err := u.fetch(ctx, u.Source.file(v, name), file, sum)
		if errors.Is(err, errNotFound) && strings.Contains(name, "~") {
			// GitHub writes a "~" in the name of a release file as ".".
			err = u.fetch(ctx, u.Source.file(v, strings.ReplaceAll(name, "~", ".")), file, sum)
		}
		return file, err
	}
	return "", fmt.Errorf("the release %s has no file %s for this computer", v, names[0])
}

// fileSum returns the SHA-256 of a file.
func fileSum(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fetch downloads addr to file and checks its SHA-256.
func (u *Updater) fetch(ctx context.Context, addr, file, sum string) (err error) {
	body, total, err := u.Source.open(ctx, addr)
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(file)
		}
	}()
	w := &progressWriter{hash: sha256.New(), total: total, report: u.Progress}
	n, err := io.Copy(io.MultiWriter(f, w), io.LimitReader(body, maxFile+1))
	if err != nil {
		return fmt.Errorf("download %s: %w", addr, err)
	}
	if n > maxFile {
		return fmt.Errorf("download %s: the file is too large", addr)
	}
	if hex.EncodeToString(w.hash.Sum(nil)) != sum {
		return fmt.Errorf("download %s: %w", addr, errSum)
	}
	return nil
}

// progressWriter computes the SHA-256 of a download and reports its state.
type progressWriter struct {
	hash        hash.Hash
	done, total int64
	report      func(done, total int64)
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.hash.Write(p)
	w.done += int64(len(p))
	if w.report != nil {
		w.report(w.done, w.total)
	}
	return len(p), nil
}

// Package downloads the .deb or .rpm package of a release into the folder
// dir, for the package manager. It does not download a package again that dir
// has already. It removes the other files of dir.
func (u *Updater) Package(ctx context.Context, kind Kind, v Version, dir string) (string, error) {
	names := packageNames(kind, v)
	if names == nil {
		return "", fmt.Errorf("a release has no %s package", kind)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	file, err := u.download(ctx, v, names, dir)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(file) {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	return file, nil
}
