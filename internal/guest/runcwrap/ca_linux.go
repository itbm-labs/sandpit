package runcwrap

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// The CA certificates of a container.
//
// The gateway answers HTTPS to a host with a credential with a certificate
// of the Sandpit CA. sandpit-init adds this CA to the trust store of the
// sandbox, but an image has its own trust store, and the wrapper must not
// change it. Thus a container gets one more read-only mount and some
// variables:
//
//   - The folder MountDir has a CA bundle and the Sandpit CA. The mount is
//     in /dev, which is a tmpfs in each container. Thus runc makes the
//     mount point in memory, and not in the root file system, where it
//     would go into the layer of a RUN step.
//   - The bundle has the CA certificates of the image and the Sandpit CA.
//     An image with no CA certificates gets the ones of the sandbox: a
//     variable such as REQUESTS_CA_BUNDLE replaces the certificates that a
//     program brings itself, so a bundle with only the Sandpit CA would
//     break HTTPS to all other hosts.
//   - The variables of caVars tell the usual programs to use the bundle. A
//     variable that the container sets itself keeps its value, with one
//     exception: the path of a system bundle (bundlePaths). Some images,
//     for example the distroless images, set SSL_CERT_FILE to it. The
//     bundle has all certificates of that file.
//
// The files are in a folder of StoreDir with the hash of the content as
// its name, so containers of the same image share them. sandpit-init
// empties StoreDir at each start of the sandbox.

const (
	// StoreDir is the folder of the CA files. It is on the disk of the
	// sandbox.
	StoreDir = "/var/lib/sandpit/container-ca"
	// MountDir is the folder of the CA files in a container.
	MountDir = "/dev/.sandpit"

	// bundleName and caName are the files in MountDir: the CA bundle and
	// the Sandpit CA alone.
	bundleName = "ca-certificates.crt"
	caName     = "sandpit-ca.crt"

	// maxBundle is the largest CA file that the wrapper reads.
	maxBundle = 8 << 20
	// maxAnchors is the largest number of files that the wrapper reads
	// from a folder of anchorDirs.
	maxAnchors = 256
	// maxLinks is the largest number of symbolic links in one path.
	maxLinks = 40
)

// bundlePaths are the CA bundles of the usual distributions, in the order
// of preference.
var bundlePaths = []string{
	"/etc/ssl/certs/ca-certificates.crt",                // Debian, Ubuntu, Alpine, distroless
	"/etc/pki/tls/certs/ca-bundle.crt",                  // RHEL, Fedora
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // RHEL, Fedora
	"/etc/ssl/cert.pem",                                 // Alpine
	"/etc/ssl/ca-bundle.pem",                            // openSUSE
}

// anchorDirs are the folders for the CA certificates that an image adds
// itself. The tools of the distribution add them to the bundle. A RUN
// step can run the tool and use the certificate at once, so the bundle of
// the wrapper has them already.
var anchorDirs = []string{
	"/usr/local/share/ca-certificates",
	"/etc/pki/ca-trust/source/anchors",
}

// caVars are the variables that name a CA file. The value tells the file
// in MountDir.
var caVars = []struct{ name, file string }{
	{"SSL_CERT_FILE", bundleName},
	{"CURL_CA_BUNDLE", bundleName},
	{"GIT_SSL_CAINFO", bundleName},
	{"REQUESTS_CA_BUNDLE", bundleName},
	// Node.js adds this file to its own certificates.
	{"NODE_EXTRA_CA_CERTS", caName},
}

// ociMount is a mount of an OCI bundle.
type ociMount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type,omitempty"`
	Source      string   `json:"source,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// bind tells if the mount m shows a file or a folder of the sandbox.
func (m ociMount) bind() bool {
	return filepath.IsAbs(m.Source) &&
		(m.Type == "bind" || slices.Contains(m.Options, "bind") || slices.Contains(m.Options, "rbind"))
}

// addCA adds the CA certificates to the container of the OCI bundle in the
// folder dir. It changes config.json in it.
func (w *wrapper) addCA(dir string) error {
	file := filepath.Join(dir, "config.json")
	data, err := readFile(file, maxJSON)
	if err != nil {
		return err
	}
	var root struct {
		Root struct {
			Path string `json:"path"`
		} `json:"root"`
		Mounts []ociMount `json:"mounts"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	if err := checkDev(root.Mounts); err != nil {
		return err
	}
	rootfs := root.Root.Path
	if rootfs == "" {
		return errors.New("the bundle has no root file system")
	}
	if !filepath.IsAbs(rootfs) {
		rootfs = filepath.Join(dir, rootfs)
	}
	src, hasBundle, err := w.caFiles(newContainerFS(rootfs, root.Mounts))
	if err != nil {
		return err
	}
	out, err := editSpec(data, src, hasBundle)
	if err != nil {
		return fmt.Errorf("change %s: %w", file, err)
	}
	return replaceFile(file, out)
}

// checkDev tells if the container has the usual /dev, a tmpfs, for the
// mount point. The last mount at /dev is the one that the container sees.
func checkDev(ms []ociMount) error {
	ok := false
	for _, m := range ms {
		switch path.Clean(m.Destination) {
		case "/dev":
			ok = m.Type == "tmpfs"
		case MountDir:
			return fmt.Errorf("the container has its own mount at %s", MountDir)
		}
	}
	if !ok {
		return errors.New("the /dev folder of the container is not a tmpfs")
	}
	return nil
}

// editSpec returns the config.json data with the mount of the folder src
// at MountDir, and with the CA variables. It keeps all fields that it does
// not know.
func editSpec(data []byte, src string, hasBundle bool) ([]byte, error) {
	var spec, process map[string]json.RawMessage
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(spec["process"], &process); err != nil {
		return nil, fmt.Errorf("the process: %w", err)
	}
	if err := editEnv(process, hasBundle); err != nil {
		return nil, err
	}
	var mounts []json.RawMessage
	if err := json.Unmarshal(spec["mounts"], &mounts); err != nil {
		return nil, fmt.Errorf("the mounts: %w", err)
	}
	mount, err := json.Marshal(ociMount{
		Destination: MountDir, Type: "bind", Source: src,
		Options: []string{"bind", "ro", "nosuid", "nodev", "noexec", "private"},
	})
	if err != nil {
		return nil, err
	}
	if spec["process"], err = json.Marshal(process); err != nil {
		return nil, err
	}
	if spec["mounts"], err = json.Marshal(append(mounts, mount)); err != nil {
		return nil, err
	}
	return json.Marshal(spec)
}

// editEnv adds the CA variables to an OCI process.
func editEnv(process map[string]json.RawMessage, hasBundle bool) error {
	if process == nil {
		return errors.New("there is no process")
	}
	var env []string
	if raw := process["env"]; raw != nil {
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("the environment: %w", err)
		}
	}
	raw, err := json.Marshal(caEnv(env, hasBundle))
	if err != nil {
		return err
	}
	process["env"] = raw
	return nil
}

// caEnv returns env with the CA variables that it does not set itself (see
// the top of the file). With no bundle, it adds only the variables that
// name the Sandpit CA.
func caEnv(env []string, hasBundle bool) []string {
	out := slices.Clone(env)
	for _, v := range caVars {
		if v.file == bundleName && !hasBundle {
			continue
		}
		kv := v.name + "=" + MountDir + "/" + v.file
		i := slices.IndexFunc(out, func(s string) bool { return strings.HasPrefix(s, v.name+"=") })
		switch {
		case i < 0:
			out = append(out, kv)
		case v.file == bundleName && slices.Contains(bundlePaths, path.Clean(out[i][len(v.name)+1:])):
			out[i] = kv
		}
	}
	return out
}

// addExecCA adds the CA variables to the process file of "runc exec", when
// the container has the mount.
func (w *wrapper) addExecCA(c command) error {
	st, err := readState(c)
	if err != nil {
		return err
	}
	src := ""
	for _, m := range st.Config.Mounts {
		if m.Destination == MountDir {
			src = m.Source
		}
	}
	if src == "" {
		return nil // the container has no CA files, see the log of its start
	}
	data, err := readFile(c.process, maxJSON)
	if err != nil {
		return err
	}
	var process map[string]json.RawMessage
	if err := json.Unmarshal(data, &process); err != nil {
		return err
	}
	_, err = os.Lstat(filepath.Join(src, bundleName))
	if err := editEnv(process, err == nil); err != nil {
		return err
	}
	out, err := json.Marshal(process)
	if err != nil {
		return err
	}
	return replaceFile(c.process, out)
}

// caFiles makes the folder with the CA files for a container with the
// file system c. It returns the folder, and tells if the folder has the
// bundle. The bundle is not there when neither the image nor the sandbox
// has public CA certificates.
func (w *wrapper) caFiles(c *containerFS) (string, bool, error) {
	defer c.close()
	caPEM, err := readFile(w.ca, maxBundle)
	if err != nil {
		return "", false, fmt.Errorf("read the Sandpit CA: %w", err)
	}
	var own, all certSet
	own.add(caPEM)
	if len(own.der) == 0 {
		return "", false, errors.New("the file of the Sandpit CA has no certificate")
	}
	seen := map[string]bool{}
	for _, p := range bundlePaths {
		data, where, err := c.readFile(p)
		if err != nil || seen[where] {
			continue
		}
		seen[where] = true
		all.add(data)
	}
	if len(all.der) == 0 {
		for _, p := range w.sysBundles {
			// The names of the bundles are often links.
			if real, err := realpath.Eval(p); err == nil {
				if data, err := readFile(real, maxBundle); err == nil {
					all.add(data)
					break
				}
			}
		}
	}
	for _, d := range anchorDirs {
		for _, data := range c.readDir(d) {
			all.add(data)
		}
	}
	all.add(caPEM)
	hasBundle := len(all.der) > len(own.der)
	files := []caFile{{caName, own.pem()}}
	if hasBundle {
		files = append(files, caFile{bundleName, all.pem()})
	}
	dir, err := storeFiles(w.store, files)
	return dir, hasBundle, err
}

// certSet is a list of certificates with no duplicates.
type certSet struct {
	der  [][]byte
	have map[string]bool
}

// add adds each certificate of the PEM data. It ignores all other data.
func (s *certSet) add(data []byte) {
	if s.have == nil {
		s.have = map[string]bool{}
	}
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return
		}
		if b.Type != "CERTIFICATE" || len(b.Bytes) == 0 || s.have[string(b.Bytes)] {
			continue
		}
		s.have[string(b.Bytes)] = true
		s.der = append(s.der, b.Bytes)
	}
}

// pem returns the certificates in the PEM format.
func (s *certSet) pem() []byte {
	var b bytes.Buffer
	for _, der := range s.der {
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	return b.Bytes()
}

// caFile is a file in a folder of the store.
type caFile struct {
	name string
	data []byte
}

// storeFiles returns the folder of store with the files. It makes the
// folder when it does not exist. More than one container can start at the
// same time, so it makes a temporary folder and renames it.
func storeFiles(store string, files []caFile) (string, error) {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s %d\n", f.name, len(f.data))
		h.Write(f.data)
	}
	dir := filepath.Join(store, hex.EncodeToString(h.Sum(nil)[:16]))
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		return dir, nil
	}
	if err := os.MkdirAll(store, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(store, ".new-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	// Each user of the container reads the files.
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	for _, f := range files {
		p := filepath.Join(tmp, f.name)
		if err := os.WriteFile(p, f.data, 0o644); err != nil {
			return "", err
		}
		if err := os.Chmod(p, 0o644); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, dir); err != nil && !errors.Is(err, fs.ErrExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return "", err
	}
	return dir, nil
}

// replaceFile replaces the file p with data. The new file has the mode and
// the owner of the old one.
func replaceFile(p string, data []byte) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".sandpit-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, werr := f.Write(data)
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 && werr == nil {
		werr = f.Chown(int(st.Uid), int(st.Gid))
	}
	if werr == nil {
		werr = f.Chmod(fi.Mode().Perm())
	}
	if err := f.Close(); werr == nil {
		werr = err
	}
	if werr != nil {
		return werr
	}
	return os.Rename(f.Name(), p)
}
