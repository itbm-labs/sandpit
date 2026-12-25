package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Build secrets (template build --secret). The CLI reads the value on this
// computer, puts it into a folder in the memory of the builder sandbox and
// gives it to docker build as a BuildKit secret. A RUN step with
// --mount=type=secret can read it, and BuildKit writes it neither to the
// image nor to the build cache. A Dockerfile can still copy the value, so
// the CLI hides it in the output of the build (maskWriter), and looks for it
// in the image before the import (checkImageSecrets).
//
// A step that copies the value puts it into a layer of the build cache, also
// when the build fails or the layer is not in the image. BuildKit does not
// make the secret a part of the cache key, so a later build with no --secret
// would get that layer with no check. Thus a build with a secret has a
// builder sandbox with no build cache, which goes at the end of the build.
//
// No message, error or log of the CLI has a value.

const (
	// maxBuildSecret is the largest build secret, as in Docker.
	maxBuildSecret = 500 << 10
	// maxBuildSecrets limits the secrets of one build.
	maxBuildSecrets = 64
	// minFindSecret is the shortest value that checkImageSecrets looks for.
	// A shorter value is in almost each image.
	minFindSecret = 8
	// minMaskSecret is the shortest value that the output does not show.
	minMaskSecret = 4
	// secretMask takes the place of a value in the output.
	secretMask = "[secret]"
	// secretFolder starts the name of the folder of the build secrets in
	// the builder sandbox. /dev/shm is in memory, so a value never goes to
	// the disk with the build cache.
	secretFolder = "/dev/shm/sandpit-secrets-"
	// maxSecretFindings limits the files that an error names.
	maxSecretFindings = 5
)

// buildSecretID is the form of the ID of a build secret.
var buildSecretID = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

type buildSecret struct {
	id    string
	value []byte
}

type buildSecrets []buildSecret

// parseBuildSecrets reads the values of the --secret flags. The syntax is
// the one of docker build: id=ID[,src=FILE|,env=NAME][,type=file|env]. With
// only an ID, the value comes from the environment variable ID, or from the
// file ID.
func (a *app) parseBuildSecrets(cmd *cobra.Command, list []string) (buildSecrets, error) {
	if len(list) > maxBuildSecrets {
		return nil, usagef(cmd, "%d build secrets are given; the limit is %d", len(list), maxBuildSecrets)
	}
	var out buildSecrets
	for i, spec := range list {
		// An error never has the text of the flag: a user can put the value
		// there.
		bad := func(format string, args ...any) error {
			return usagef(cmd, "bad --secret value %d: %s", i+1, fmt.Sprintf(format, args...))
		}
		var id, src, env, typ string
		for _, f := range strings.Split(spec, ",") {
			k, v, ok := strings.Cut(f, "=")
			if !ok || v == "" {
				return nil, bad("use id=ID,src=FILE or id=ID,env=NAME")
			}
			var dst *string
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "id":
				dst = &id
			case "src", "source":
				dst = &src
			case "env":
				dst = &env
			case "type":
				dst = &typ
			default:
				return nil, bad("use only the keys id, src, env and type")
			}
			if *dst != "" {
				return nil, bad("a key is given twice")
			}
			*dst = v
		}
		if !buildSecretID.MatchString(id) {
			return nil, bad("the ID must have 1 to 64 letters, digits, underscores, periods and hyphens")
		}
		if slices.ContainsFunc(out, func(s buildSecret) bool { return s.id == id }) {
			return nil, bad("the ID %s is given twice", id)
		}
		switch typ {
		case "", "file":
		case "env":
			// docker build: with type=env, src names the variable.
			if env == "" {
				env, src = src, ""
			}
		default:
			return nil, bad("the type must be file or env")
		}
		if src != "" && env != "" {
			return nil, bad("use src or env, not the two")
		}
		if src == "" && env == "" {
			if _, ok := a.d.LookupEnv(id); ok && typ != "file" {
				env = id
			} else {
				src = id
			}
		}
		value, err := a.readBuildSecret(id, src, env)
		if err != nil {
			return nil, err
		}
		out = append(out, buildSecret{id: id, value: value})
	}
	return out, nil
}

// readBuildSecret reads the value of the build secret id from the file src
// or from the environment variable env.
func (a *app) readBuildSecret(id, src, env string) ([]byte, error) {
	if env != "" {
		v, ok := a.d.LookupEnv(env)
		if !ok {
			return nil, &cmdError{msg: fmt.Sprintf("the build secret %s needs the environment variable %s, which is not set", id, clean(env))}
		}
		if len(v) > maxBuildSecret {
			return nil, &cmdError{msg: fmt.Sprintf("the build secret %s is larger than %s", id, humanSize(maxBuildSecret))}
		}
		return []byte(v), nil
	}
	file, err := a.hostPath(src)
	if err != nil {
		return nil, err
	}
	v, err := readSmallFile(file, maxBuildSecret)
	if err != nil {
		return nil, &cmdError{msg: fmt.Sprintf("cannot read the file %s of the build secret %s: %s", clean(file), id, oneLine(err.Error()))}
	}
	return v, nil
}

// warnShort tells the user which values are too short to look for.
func (s buildSecrets) warnShort(a *app) {
	for _, x := range s {
		if v := bytes.TrimSpace(x.value); len(v) < minFindSecret {
			a.warnf("the build secret %s has fewer than %d bytes. Sandpit does not look for it in the image.", x.id, minFindSecret)
		}
	}
}

// lines returns the lines of a value with more than one line. The build
// output has a prefix before each line, so it never shows such a value in
// one piece. A short line, for example "[default]", is not the secret.
func (x buildSecret) lines() [][]byte {
	var out [][]byte
	for _, l := range bytes.FieldsFunc(bytes.TrimSpace(x.value), func(r rune) bool { return r == '\n' || r == '\r' }) {
		if l = bytes.TrimSpace(l); len(l) >= 2*minFindSecret && !bytes.HasPrefix(l, []byte("-----")) {
			out = append(out, l)
		}
	}
	return out
}

// sendSecrets copies the secrets into a new folder in the memory of the
// builder sandbox, and returns the folder. With no secrets, it returns "".
func (a *app) sendSecrets(ctx context.Context, c *client.Client, name string, s buildSecrets) (string, error) {
	if len(s) == 0 {
		return "", nil
	}
	dir := secretFolder + randomHex(8)
	if err := a.prepareBuilder(ctx, c, name, "mkdir", "-m", "700", dir); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, x := range s {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: x.id, Mode: 0o600, Size: int64(len(x.value))}); err != nil {
			return "", err
		}
		if _, err := tw.Write(x.value); err != nil {
			return "", err
		}
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := c.CopyTo(ctx, name, dir, &buf); err != nil {
		return "", fmt.Errorf("copy the build secrets: %w", err)
	}
	return dir, nil
}

// args returns the arguments of docker build for the secrets in dir.
func (s buildSecrets) args(dir string) []string {
	var out []string
	for _, x := range s {
		out = append(out, "--secret", "id="+x.id+",src="+path.Join(dir, x.id))
	}
	return out
}

// dropSecrets removes the folder of sendSecrets. The stop of the builder
// sandbox also removes it, so this is for a builder that stays (--keep).
func (a *app) dropSecrets(ctx context.Context, c *client.Client, name, dir string) {
	if dir == "" {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), builderCallTimeout)
	defer cancel()
	_ = a.runBuilder(cctx, c, name, []string{"rm", "-rf", dir}, false)
}

// checkImageSecrets looks for the values of the secrets in each layer and in
// the config of the image archive file, a Docker archive or the tar of an
// OCI layout. It returns an error when the image has one.
func (a *app) checkImageSecrets(ctx context.Context, file string, s buildSecrets) error {
	var pats []savelayer.Pattern
	for _, x := range s {
		// Only the complete value: a line of a configuration file, for
		// example the address of a registry, is also in other images.
		if v := bytes.TrimSpace(x.value); len(v) >= minFindSecret {
			pats = append(pats, savelayer.Pattern{Name: x.id, Value: v})
		}
	}
	if len(pats) == 0 {
		return nil
	}
	a.infof("Looking for the build secrets in the image...")
	res, err := scanArchive(ctx, file, savelayer.NewScanner(pats))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return &sandpitError{msg: "cannot look for the build secrets in the image: " + oneLine(err.Error()),
			hint: "Sandpit did not import the image. Look at the output of the build, and build again."}
	}
	if len(res.Findings) == 0 {
		return nil
	}
	var where []string
	for _, f := range res.Findings {
		if w := fmt.Sprintf("%s in %s", f.Name, f.Path); !slices.Contains(where, w) {
			where = append(where, w)
		}
	}
	more := ""
	if n := len(where) - maxSecretFindings; n > 0 {
		more = fmt.Sprintf(" and %d more", n)
		where = where[:maxSecretFindings]
	}
	return &cmdError{
		msg:  fmt.Sprintf("the image has the value of a build secret: %s%s. Sandpit did not import the image", strings.Join(where, ", "), more),
		hint: "Change the Dockerfile. Read the secret only in a RUN step with --mount=type=secret, and do not write it to a file, a variable or a label.",
	}
}

// scanArchive scans each blob of the image archive file.
func scanArchive(ctx context.Context, file string, sc *savelayer.Scanner) (savelayer.Result, error) {
	f, err := os.Open(file)
	if err != nil {
		return savelayer.Result{}, errors.New(pathErrText(err))
	}
	defer f.Close()
	is := savelayer.NewImageScanner(sc, 0)
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return is.Result(), nil
		}
		if err != nil {
			return savelayer.Result{}, err
		}
		// A link points to another blob of the archive. The file VERSION of
		// an archive of an earlier Docker has only a number.
		if hdr.Typeflag != tar.TypeReg || path.Base(hdr.Name) == "VERSION" && hdr.Size < 16 {
			continue
		}
		if err := is.Blob(ctx, "the image config", tr); err != nil {
			return savelayer.Result{}, err
		}
	}
}

// maskWriter writes to w and replaces each value of a build secret with
// secretMask, also when a value comes in more than one Write. It holds back
// only the end of the data that can be the start of a value. Close writes
// the rest. It does not close w.
type maskWriter struct {
	w io.Writer
	// pats are the values, the longest first.
	pats [][]byte
	// first tells which bytes start a value.
	first [256]bool
	buf   []byte
}

// mask returns the maskWriter for the secrets.
func (s buildSecrets) mask(w io.Writer) *maskWriter {
	m := &maskWriter{w: w}
	for _, x := range s {
		if v := bytes.TrimSpace(x.value); len(v) >= minMaskSecret {
			m.pats = append(append(m.pats, v), x.lines()...)
		}
	}
	slices.SortStableFunc(m.pats, func(x, y []byte) int { return len(y) - len(x) })
	for _, p := range m.pats {
		m.first[p[0]] = true
	}
	return m
}

func (m *maskWriter) Write(p []byte) (int, error) {
	if len(m.pats) == 0 {
		return m.w.Write(p)
	}
	m.buf = append(m.buf, p...)
	if err := m.flush(false); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (m *maskWriter) Close() error { return m.flush(true) }

// flush writes the data that is ready. With all, it writes everything.
func (m *maskWriter) flush(all bool) error {
	var out []byte
	i := 0
scan:
	for i < len(m.buf) {
		if m.first[m.buf[i]] {
			rest := m.buf[i:]
			for _, p := range m.pats {
				if bytes.HasPrefix(rest, p) {
					out = append(out, secretMask...)
					i += len(p)
					continue scan
				}
				if !all && len(rest) < len(p) && bytes.HasPrefix(p, rest) {
					break scan
				}
			}
		}
		out = append(out, m.buf[i])
		i++
	}
	m.buf = append(m.buf[:0], m.buf[i:]...)
	if len(out) == 0 {
		return nil
	}
	_, err := m.w.Write(out)
	return err
}
