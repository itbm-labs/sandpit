// Command sandpit-update-manifest makes and checks the update manifests of
// the desktop app. The release job runs it.
//
// Usage:
//
//	sandpit-update-manifest write --version VERSION --channel CHANNEL --base-url URL
//	    [--notes-file FILE] [--published TIME] [--output FILE] PLATFORM/ARCH=FILE...
//	sandpit-update-manifest verify --public-key KEY [--files FOLDER] MANIFEST
//	sandpit-update-manifest public-key
//
// "write" makes the manifest of one channel. It signs each artefact with
// the release key in the environment variable SANDPIT_UPDATE_KEY: an
// ed25519 private key in the PKCS#8 PEM form, for example from
// "openssl genpkey -algorithm ed25519". The URL of each artefact is the
// base URL and the file name. The command refuses an archive that the
// updater cannot install: a .zip or .tar.gz file must hold one entry, an
// app bundle (Sandpit.app) for macOS or the program file for Linux and
// Windows.
//
// "verify" checks a manifest with the public release key. With --files,
// it also checks the size and the digest of each artefact file in the
// folder.
//
// "public-key" writes the public release key of SANDPIT_UPDATE_KEY in
// base64. Give it to the build of the app with the linker flag
// -X github.com/itbm-labs/sandpit/desktop/internal/update.publicKeyB64=KEY.
//
// The command never writes the private key or a part of it.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/desktop/internal/update"
)

// KeyEnv is the environment variable with the private release key.
const KeyEnv = "SANDPIT_UPDATE_KEY"

// maxKey is the longest private key in bytes that the command reads.
const maxKey = 16 << 10

// maxArchiveEntries is the largest number of entries in an artefact
// archive. The Wails updater has the same limit.
const maxArchiveEntries = 50000

const usage = `Usage:
  sandpit-update-manifest write --version VERSION --channel CHANNEL --base-url URL
      [--notes-file FILE] [--published TIME] [--output FILE] PLATFORM/ARCH=FILE...
  sandpit-update-manifest verify --public-key KEY [--files FOLDER] MANIFEST
  sandpit-update-manifest public-key

Make and check the update manifests of the Sandpit desktop app.

  write       Make the manifest of a channel. Sign each artefact with the
              release key in SANDPIT_UPDATE_KEY (an ed25519 private key in
              the PKCS#8 PEM form).
  verify      Check a manifest with the public release key.
  public-key  Write the public release key of SANDPIT_UPDATE_KEY.

PLATFORM is darwin, linux or windows. ARCH is amd64 or arm64.
`

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run runs the command and returns its exit code: 0 for success, 1 for
// an error and 2 for a usage error.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "write":
		err = write(args[1:], getenv, stdout, stderr)
	case "verify":
		err = verify(args[1:], stdout, stderr)
	case "public-key":
		err = publicKey(args[1:], getenv, stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "sandpit-update-manifest: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.As(err, &ue):
		fmt.Fprintf(stderr, "sandpit-update-manifest: %v\n", err)
		return 2
	default:
		fmt.Fprintf(stderr, "sandpit-update-manifest: %v\n", err)
		return 1
	}
}

// usageError is an error in the command line.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("sandpit-update-manifest "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseFlags parses the flags, and gives a usage error for a bad flag.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err.Error()}
	}
	return nil
}

// write makes and signs the manifest of a channel.
func write(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	fs := newFlags("write", stderr)
	version := fs.String("version", "", "the version of the release, for example 1.4.0 (no v in front)")
	channel := fs.String("channel", "", "the update channel: stable or beta")
	baseURL := fs.String("base-url", "", "the https URL of the folder of the artefacts, for example https://github.com/itbm-labs/sandpit/releases/download/v1.4.0/")
	notesFile := fs.String("notes-file", "", "a text file with the release notes")
	published := fs.String("published", "", "the publication time in the RFC 3339 form (default: now)")
	output := fs.String("output", "", "the manifest file to write (default: the standard output)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	switch {
	case !update.ValidVersion(*version):
		return usagef("--version must be a semantic version such as 1.4.0, with no v in front")
	case !update.ValidChannel(*channel):
		return usagef("--channel must be %s or %s", update.ChannelStable, update.ChannelBeta)
	case fs.NArg() == 0:
		return usagef("give at least one artefact as PLATFORM/ARCH=FILE")
	case fs.NArg() > update.MaxArtifacts:
		return usagef("give at most %d artefacts", update.MaxArtifacts)
	}
	base, err := checkBaseURL(*baseURL)
	if err != nil {
		return err
	}
	when := time.Now().UTC().Truncate(time.Second)
	if *published != "" {
		if when, err = time.Parse(time.RFC3339, *published); err != nil {
			return usagef("--published must be an RFC 3339 time, for example 2026-12-01T10:00:00Z")
		}
	}
	notes, err := readNotes(*notesFile)
	if err != nil {
		return err
	}
	key, err := loadKey(getenv)
	if err != nil {
		return err
	}
	m := &update.Manifest{
		SchemaVersion: update.SchemaVersion,
		Version:       *version,
		Channel:       *channel,
		Notes:         notes,
		PublishedAt:   when.UTC().Format(time.RFC3339),
	}
	for _, arg := range fs.Args() {
		a, sum, err := artifact(arg, base)
		if err != nil {
			return err
		}
		if err := m.SignArtifact(key, &a, sum); err != nil {
			return fmt.Errorf("%s: %w", arg, err)
		}
		m.Artifacts = append(m.Artifacts, a)
	}
	// Check the result as the app does.
	if err := m.Verify(key.Public().(ed25519.PublicKey)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if *output == "" {
		_, err = stdout.Write(data)
		return err
	}
	return writeFile(*output, data)
}

// checkBaseURL checks the base URL and returns it with a "/" at the end.
func checkBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, usagef("--base-url must be an https URL with no user information, query or fragment")
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
		u.RawPath = ""
	}
	return u, nil
}

// readNotes reads the release notes file and normalises CRLF line endings
// to LF. No file gives no notes.
func readNotes(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	data, err := readLimited(name, update.MaxNotes)
	if err != nil {
		return "", fmt.Errorf("the release notes: %w", err)
	}
	if !utf8.Valid(data) {
		return "", errors.New("the release notes are not UTF-8 text")
	}
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n"), nil
}

// loadKey reads the private release key of SANDPIT_UPDATE_KEY. Its
// errors never contain a part of the key.
func loadKey(getenv func(string) string) (ed25519.PrivateKey, error) {
	raw := getenv(KeyEnv)
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%s is not set; set it to the release key (an ed25519 private key in the PKCS#8 PEM form)", KeyEnv)
	}
	if len(raw) > maxKey {
		return nil, fmt.Errorf("%s is too long for an ed25519 private key", KeyEnv)
	}
	block, _ := pem.Decode([]byte(raw))
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s is not a PEM block of the type PRIVATE KEY (PKCS#8)", KeyEnv)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s is not a PKCS#8 private key", KeyEnv)
	}
	key, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s is not an ed25519 private key", KeyEnv)
	}
	return key, nil
}

// artifact reads the artefact of an argument PLATFORM/ARCH=FILE, and
// returns its manifest entry (with no checks) and its digest.
func artifact(arg string, base *url.URL) (update.Artifact, []byte, error) {
	spec, file, ok := strings.Cut(arg, "=")
	platform, arch, ok2 := strings.Cut(spec, "/")
	if !ok || !ok2 || file == "" {
		return update.Artifact{}, nil, usagef("%q is not PLATFORM/ARCH=FILE", arg)
	}
	if !contains(update.Platforms, platform) {
		return update.Artifact{}, nil, usagef("%q: the platform must be one of %s", arg, strings.Join(update.Platforms, ", "))
	}
	if !contains(update.Arches, arch) {
		return update.Artifact{}, nil, usagef("%q: the architecture must be one of %s", arg, strings.Join(update.Arches, ", "))
	}
	name := filepath.Base(file)
	f, err := os.Open(file)
	if err != nil {
		return update.Artifact{}, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return update.Artifact{}, nil, err
	}
	if !fi.Mode().IsRegular() {
		return update.Artifact{}, nil, fmt.Errorf("%s is not a regular file", file)
	}
	if fi.Size() <= 0 || fi.Size() > update.MaxArtifactSize {
		return update.Artifact{}, nil, fmt.Errorf("%s: the size must be from 1 byte to %d bytes", file, int64(update.MaxArtifactSize))
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return update.Artifact{}, nil, err
	}
	if err := checkLayout(file, name, platform); err != nil {
		return update.Artifact{}, nil, fmt.Errorf("%s: %w", file, err)
	}
	u := base.JoinPath(name)
	return update.Artifact{
		URL:      u.String(),
		Filename: name,
		Size:     fi.Size(),
		Platform: platform,
		Arch:     arch,
	}, h.Sum(nil), nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// checkLayout checks that the updater can install the artefact. The Wails
// updater unpacks a .zip or .tar.gz file and puts its one entry in the
// place of the app: the app bundle on macOS, the program file elsewhere.
// It installs another file as it is.
func checkLayout(file, name, platform string) error {
	lower := strings.ToLower(name)
	var top string
	var dir bool
	var err error
	switch {
	case strings.HasSuffix(lower, ".zip"):
		top, dir, err = zipTop(file)
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		top, dir, err = tarTop(file)
	default:
		if platform == "darwin" {
			return errors.New("an artefact for macOS must be a .zip or .tar.gz file with the app bundle")
		}
		return nil
	}
	if err != nil {
		return err
	}
	if platform == "darwin" {
		if !dir || !strings.HasSuffix(top, ".app") {
			return errors.New("the archive must hold one app bundle, for example Sandpit.app")
		}
		return nil
	}
	if dir {
		return errors.New("the archive must hold one program file, not a folder")
	}
	return nil
}

// topEntries collects the top-level entries of an archive. add takes the
// name of an entry and tells if the entry is a folder.
type topEntries struct {
	names map[string]bool
	count int
}

func (t *topEntries) add(name string, isDir bool) error {
	t.count++
	if t.count > maxArchiveEntries {
		return fmt.Errorf("the archive has more than %d entries", maxArchiveEntries)
	}
	clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(name, `\`, "/"), "/"))
	if clean == "." {
		return nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("the archive has an entry outside its folder: %q", name)
	}
	first, rest, nested := strings.Cut(clean, "/")
	if t.names == nil {
		t.names = map[string]bool{}
	}
	t.names[first] = t.names[first] || nested || (isDir && rest == "")
	return nil
}

func (t *topEntries) one() (string, bool, error) {
	if len(t.names) != 1 {
		return "", false, fmt.Errorf("the archive must hold exactly one entry at the top, not %d", len(t.names))
	}
	for name, dir := range t.names {
		return name, dir, nil
	}
	return "", false, nil
}

func zipTop(file string) (string, bool, error) {
	r, err := zip.OpenReader(file)
	if err != nil {
		return "", false, fmt.Errorf("the archive is not a valid .zip file: %w", err)
	}
	defer r.Close()
	var t topEntries
	for _, f := range r.File {
		if err := t.add(f.Name, f.FileInfo().IsDir()); err != nil {
			return "", false, err
		}
	}
	return t.one()
}

func tarTop(file string) (string, bool, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", false, fmt.Errorf("the archive is not a valid .tar.gz file: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var t topEntries
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", false, fmt.Errorf("the archive is not a valid .tar.gz file: %w", err)
		}
		if err := t.add(h.Name, h.Typeflag == tar.TypeDir); err != nil {
			return "", false, err
		}
	}
	return t.one()
}

// verify checks a manifest with the public release key.
func verify(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("verify", stderr)
	keyText := fs.String("public-key", "", "the public release key (the output of public-key)")
	files := fs.String("files", "", "a folder with the artefact files: check their sizes and digests too")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usagef("give one manifest file")
	}
	pub, err := update.ParsePublicKey(*keyText)
	if err != nil {
		return usagef("--public-key: %v", err)
	}
	data, err := readLimited(fs.Arg(0), update.MaxManifest)
	if err != nil {
		return err
	}
	m, err := update.ParseManifest(data)
	if err != nil {
		return err
	}
	if err := m.Verify(pub); err != nil {
		return err
	}
	if *files != "" {
		for _, a := range m.Artifacts {
			if err := checkFile(*files, a); err != nil {
				return err
			}
		}
	}
	fmt.Fprintf(stdout, "The manifest of version %s on the %s channel is good: %d artefacts.\n", m.Version, m.Channel, len(m.Artifacts))
	return nil
}

// checkFile checks the size and the digest of the file of an artefact in
// dir. The file name is the last part of the artefact URL.
func checkFile(dir string, a update.Artifact) error {
	u, err := url.Parse(a.URL)
	if err != nil {
		return err
	}
	name := path.Base(u.Path)
	if name == "." || name == "/" || name == ".." {
		return fmt.Errorf("the URL of the %s artefact has no file name", a.Key())
	}
	file := filepath.Join(dir, filepath.Base(filepath.FromSlash(name)))
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, update.MaxArtifactSize+1))
	if err != nil {
		return err
	}
	if n != a.Size {
		return fmt.Errorf("%s has %d bytes, but the manifest gives %d", file, n, a.Size)
	}
	want, ok := a.SHA256()
	if !ok || !bytes.Equal(want, h.Sum(nil)) {
		return fmt.Errorf("the digest of %s does not agree with the manifest", file)
	}
	return nil
}

// publicKey writes the public release key of SANDPIT_UPDATE_KEY.
func publicKey(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	fs := newFlags("public-key", stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usagef("public-key takes no arguments")
	}
	key, err := loadKey(getenv)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, update.FormatPublicKey(key.Public().(ed25519.PublicKey)))
	return err
}

// readLimited reads a regular file of at most max bytes.
func readLimited(name string, max int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s has more than %d bytes", name, max)
	}
	return data, nil
}

// writeFile writes data to a new file next to name, and then renames it
// to name.
func writeFile(name string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
