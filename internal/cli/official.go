package cli

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The official agent templates are not published. The daemon makes an
// official agent template at its first use, with no Docker (see
// internal/sandbox/official.go), so run and create do nothing special.
// template build --official asks the daemon to make the template again.
//
// With a change that the daemon cannot make (a build argument, a name, a
// base image of the user) or with --keep, template build --official builds
// the Dockerfile of the template with the machinery of template build: a
// builder sandbox from the base image, BuildKit in the sandbox, the archive
// check and the import. Only for the base image slim, which has no Docker, the
// builder sandbox has the base template docker. The builder runs the target of the template in the embedded bake
// file, as CI does, and gives the copy of the base image in the template
// store to the build as the build context "sandpit-base".

// bakeScript builds one target of the embedded bake file and saves the
// image. The values go as arguments of sh, not into the script, so that no
// value can change the script.
const bakeScript = `set -e
target="$1"; tag="$2"; base="$3"; platform="$4"; shift 4
cd /work
PLATFORMS="$platform" docker buildx bake --file templates/docker-bake.hcl \
  --set "$target.contexts.sandpit-base=$base" --set "$target.tags=$tag" \
  --set "$target.output=type=docker" "$@" "$target"
docker save "$tag" -o /tmp/image.tar`

const (
	// maxStoreManifest limits the manifest blob that the CLI reads from
	// the template store.
	maxStoreManifest = 4 << 20
	// maxStoreLayers limits the layers of the base image, as the template
	// store does.
	maxStoreLayers = 500
)

// buildArgName is a build argument name.
var buildArgName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// officialNames returns the names of the official agent templates, for
// help and error texts.
func officialNames() string {
	var names []string
	for _, t := range officialtemplates.All() {
		names = append(names, t.Name)
	}
	return strings.Join(names, ", ")
}

// daemonView is what the CLI knows about the daemon for a build: its
// settings, its architecture and its template folder.
type daemonView struct {
	settings config.Settings
	arch     string
	storeDir string
	// version is the version of the daemon, or "" when it is not known.
	version string
	// noOfficial tells that the daemon is too old to make the official
	// templates.
	noOfficial bool
	// baseTemplates tells that the daemon makes the official templates on
	// each base template.
	baseTemplates bool
}

// daemonView asks the daemon for its system information and for the base
// image of the templates in its settings (getDaemonSettings). The daemon
// can be on another computer, so the CLI never reads the settings file of
// the daemon. The CLI reads the template folder only for a local daemon
// (see sendBase). When the daemon does not give its settings, the CLI uses
// the defaults and prints a warning: the daemon then reports a template
// that does not exist.
func (a *app) daemonView(ctx context.Context, c *client.Client) daemonView {
	v := daemonView{settings: config.Defaults(), arch: runtime.GOARCH}
	if info, err := c.SystemInfo(ctx); err == nil {
		if info.Arch != "" {
			v.arch = info.Arch
		}
		if !c.Remote() {
			v.storeDir = info.Paths["templates"]
		}
		v.version = info.Version
		v.noOfficial = !slices.Contains(strs(info.Features), api.FeatureOfficialTemplates)
		v.baseTemplates = slices.Contains(strs(info.Features), api.FeatureBaseTemplates)
	}
	ds, err := c.DaemonSettings(ctx)
	if err != nil {
		a.warnf("cannot read the settings of the daemon: %s. The CLI uses the default base image %s.", oneLine(apiMessage(err)), officialtemplates.DefaultBaseImage())
		return v
	}
	if ds.TemplatesBaseImage != nil {
		b := strings.TrimSpace(*ds.TemplatesBaseImage)
		if _, err := officialtemplates.NormaliseBase(b); b != "" && err != nil {
			a.warnf("the daemon gives a base image that is not valid: %s. The CLI uses the default base image %s.", oneLine(err.Error()), officialtemplates.DefaultBaseImage())
			return v
		}
		v.settings.Templates.BaseImage = b
	}
	return v
}

// settingsFor returns the settings of the daemon (see daemonView).
func (a *app) settingsFor(ctx context.Context, c *client.Client) config.Settings {
	return a.daemonView(ctx, c).settings
}

// findTemplate returns the template of the daemon with the reference ref,
// or nil.
func (a *app) findTemplate(ctx context.Context, c *client.Client, ref string) *api.Template {
	want, err := imageref.Normalise(strings.TrimSpace(ref))
	if err != nil {
		return nil
	}
	list, err := c.ListTemplates(ctx)
	if err != nil {
		return nil
	}
	for i, t := range list {
		if hasRef(t, want) {
			return &list[i]
		}
	}
	return nil
}

// hasRef tells if want, in its normal form, is a name of the template t.
func hasRef(t api.Template, want string) bool {
	return slices.ContainsFunc(templateNames(t), func(ref string) bool {
		n, err := imageref.Normalise(ref)
		return err == nil && n == want
	})
}

// lockBuild takes the lock of the build of ref, so that two sandpit
// commands of the user never build the same template at the same time. A
// second command waits until the first one ends. The lock is a file in the
// runtime folder of the CLI.
func (a *app) lockBuild(ctx context.Context, ref, name string) (func(), error) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, &sandpitError{msg: "cannot find the runtime folder for the build lock: " + err.Error()}
	}
	if err := paths.MakeDir(p.RuntimeDir); err != nil {
		return nil, &sandpitError{msg: "cannot make the runtime folder for the build lock: " + err.Error()}
	}
	sum := sha256.Sum256([]byte(ref))
	file := filepath.Join(p.RuntimeDir, "template-build-"+hex.EncodeToString(sum[:8])+".lock")
	unlock, err := lockFile(ctx, file, func() {
		a.infof("Another sandpit command builds the %s template. This command waits until that build ends.", name)
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &sandpitError{msg: "cannot take the build lock " + file + ": " + err.Error()}
	}
	return unlock, nil
}

// buildOfficialCmd is template build --official.
func (a *app) buildOfficialCmd(cmd *cobra.Command, o buildOpts) error {
	tp, ok := officialtemplates.Lookup(o.official)
	if !ok {
		// The name of the agent, for example claude for claude-code.
		tp, ok = officialtemplates.ForAgent(o.official)
	}
	if !ok {
		return usagef(cmd, "unknown official template %q: use %s", o.official, officialNames())
	}
	if o.dockerfile != "" {
		return usagef(cmd, "--file does not work with --official: the official template has its own Dockerfile")
	}
	if o.target != "" || o.pull || len(o.secrets) > 0 {
		return usagef(cmd, "--target, --pull and --secret do not work with --official: use them with a Dockerfile of your own")
	}
	for _, kv := range o.buildArgs {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !buildArgName.MatchString(k) {
			return usagef(cmd, "bad --build-arg %q: use K=V", kv)
		}
		// The bake file sets BASE_IMAGE to the build context of the base
		// image.
		if k == "BASE_IMAGE" {
			return usagef(cmd, "--build-arg BASE_IMAGE does not work with --official: use --base")
		}
	}
	if len(o.buildArgs) > 0 && o.tag == "" {
		return usagef(cmd, "--build-arg makes a custom template from the official Dockerfile: give it a name with -t")
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	v := a.daemonView(ctx, c)
	base := v.settings.BaseImage()
	if o.base != "" {
		if base, err = officialtemplates.NormaliseBase(o.base); err != nil {
			return usagef(cmd, "bad --base %q: %v", o.base, err)
		}
	}
	tag := o.tag
	if tag == "" {
		if tag, err = tp.Ref(base); err != nil {
			return err
		}
	} else if err := checkTag(cmd, tag); err != nil {
		return err
	}
	if o.tag == "" && !o.keep {
		// Without --base, the daemon selects the base image: the settings can
		// have another base template for one agent.
		if o.base == "" {
			return a.makeOfficial(ctx, c, v, tp, "")
		}
		setting, err := officialtemplates.NormaliseBase(v.settings.BaseImage())
		if _, ok := officialtemplates.BaseByRef(base); ok && v.baseTemplates || err == nil && setting == base {
			return a.makeOfficial(ctx, c, v, tp, base)
		}
	}
	if _, _, official := officialtemplates.ParseRef(tag); official {
		unlock, err := a.lockBuild(ctx, tag, tp.Name)
		if err != nil {
			return err
		}
		defer unlock()
	}
	a.infof("Building the %s template.", tp.Name)
	op, err := a.buildOfficial(ctx, c, v, tp, base, tag, o.buildArgs, o.keep)
	if err != nil {
		return err
	}
	return a.printBuilt(op, tag)
}

// makeOfficial asks the daemon to make the official agent template tp on the
// newest image of base, or of the base image of the settings when base is
// empty. The settings of the daemon select the version of the agent, so that
// a new sandbox uses the template.
func (a *app) makeOfficial(ctx context.Context, c *client.Client, v daemonView, tp officialtemplates.Template, base string) error {
	if v.noOfficial {
		return oldDaemonError(c, v.version, "cannot make the official templates of this CLI")
	}
	// The digests of the templates before the pull: a pull can find that the
	// template is up to date. This is an extra, so an error does not stop the
	// command.
	before, _ := c.ListTemplates(ctx)
	a.infof("Making the %s template.", tp.Name)
	op, err := a.runPull(ctx, c, "template build", func(ctx context.Context) (*api.Operation, error) {
		return c.MakeAgentTemplate(ctx, tp.Agent, base)
	})
	if err != nil {
		return err
	}
	t := op.Template
	if t == nil {
		return a.printBuilt(op, tp.Name)
	}
	if !a.jsonOut() && !a.quiet && slices.ContainsFunc(before, func(b api.Template) bool { return b.Ref == t.Ref && b.Digest == t.Digest }) {
		_, err := fmt.Fprintf(a.out, "The template %s is up to date (template %s, %s, %s).\n", clean(t.Ref), clean(t.Id), clean(t.Digest), humanSize(t.SizeBytes))
		return err
	}
	return a.printBuilt(op, t.Ref)
}

// checkTag checks the -t value of template build. The registry host of
// the official agent templates is for official builds only.
func checkTag(cmd *cobra.Command, tag string) error {
	if strings.ContainsAny(tag, " \t\n'\"$`\\;&|") {
		return usagef(cmd, "bad --tag %q", tag)
	}
	if b, ok := officialtemplates.LookupBase(tag); ok {
		return usagef(cmd, "bad --tag %q: %s is the name of a base template of Sandpit; give another name, such as my-template:1", tag, b.Name)
	}
	n, err := imageref.Normalise(tag)
	if err != nil {
		return usagef(cmd, "bad --tag %q: %v", tag, err)
	}
	if strings.HasPrefix(n, officialtemplates.Registry+"/") {
		return usagef(cmd, "bad --tag %q: the names of %s are for the official templates; give another name", tag, officialtemplates.Registry)
	}
	return nil
}

// buildOfficial builds the official agent template tp on the base image
// base in a builder sandbox, and imports it with the tag tag. buildArgs are
// K=V values for the build arguments of the Dockerfile.
func (a *app) buildOfficial(ctx context.Context, c *client.Client, v daemonView, tp officialtemplates.Template, base, tag string, buildArgs []string, keep bool) (*api.Operation, error) {
	want, err := imageref.Normalise(tag)
	if err != nil {
		return nil, err
	}
	if err := a.checkBuildHosts(ctx, c, "", "the build of the "+tp.Name+" template", buildHosts(tp)); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "sandpit-official-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := tp.WriteContext(tmp); err != nil {
		return nil, fmt.Errorf("write the build files of the %s template: %w", tp.Name, err)
	}
	builder := officialtemplates.BuilderImage(base)
	job := buildJob{
		base: builder,
		tag:  tag,
		want: want,
		keep: keep,
		prepare: func(ctx context.Context, c *client.Client, name string, sb *api.Sandbox) ([]string, error) {
			if err := a.runBuilder(ctx, c, name, []string{"mkdir", "-p", "/work"}, false); err != nil {
				return nil, fmt.Errorf("prepare the builder: %w", err)
			}
			a.infof("Copying the build files of the %s template...", tp.Name)
			if err := a.sendTar(ctx, c, name, tmp, ".", "/work"); err != nil {
				return nil, fmt.Errorf("copy the build files: %w", err)
			}
			if builder != base {
				// The sandbox has another image than the base image.
				sb = nil
			}
			baseCtx, err := a.sendBase(ctx, c, v, name, base, sb)
			if err != nil {
				return nil, err
			}
			args := []string{"sh", "-c", bakeScript, "sh", tp.Name, tag, baseCtx, "linux/" + v.arch}
			for _, kv := range buildArgs {
				args = append(args, "--set", tp.Name+".args."+kv)
			}
			return args, nil
		},
	}
	return a.runBuildJob(ctx, c, job)
}

// buildHosts returns the hosts, as host:port, that the first build of an
// official template needs.
func buildHosts(tp officialtemplates.Template) []string {
	return append(officialtemplates.FrontendHosts(), tp.Hosts...)
}

// allowCommand returns the command that allows the hosts.
func allowCommand(hosts []string) string {
	return "sandpit policy allow network " + strings.Join(hosts, " ")
}

// policyHosts returns the host:port values of hosts that the network policy
// denies for the sandbox (or for a new sandbox when it is empty), and the
// ones for which it asks the user.
func policyHosts(ctx context.Context, c *client.Client, sandbox string, hosts []string) (denied, ask []string, err error) {
	for _, hp := range hosts {
		host, ps, err := net.SplitHostPort(hp)
		if err != nil {
			return nil, nil, err
		}
		port, err := strconv.Atoi(ps)
		if err != nil {
			return nil, nil, err
		}
		req := api.PolicyCheckRequest{Host: &host, Port: &port}
		if sandbox != "" {
			req.Sandbox = &sandbox
		}
		res, err := c.CheckPolicy(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		switch res.Decision {
		case api.PolicyCheckResultDecisionDeny:
			denied = append(denied, hp)
		case api.PolicyCheckResultDecisionAsk:
			ask = append(ask, hp)
		}
	}
	return denied, ask, nil
}

// checkBuildHosts checks that the network policy allows each host:port of
// hosts for the builder sandbox (sandbox, or a new sandbox when it is
// empty). It does not change the policy. It returns an error that names
// each host that the policy denies, with the command that allows them.
func (a *app) checkBuildHosts(ctx context.Context, c *client.Client, sandbox, what string, hosts []string) error {
	missing, ask, err := policyHosts(ctx, c, sandbox, hosts)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return &cmdError{
			msg:  fmt.Sprintf("the network policy does not allow %s, which %s needs", strings.Join(missing, ", "), what),
			hint: "Allow the hosts, then run the command again: " + allowCommand(missing),
		}
	}
	if len(ask) > 0 {
		a.infof("The network policy asks before it allows %s. Answer the approvals during the build.", strings.Join(ask, ", "))
	}
	return nil
}

// sendBase gives the base image to the build. It copies the base image
// from the template store into /work/sandpit-base of the builder sandbox,
// as an OCI image layout, and returns the build context
// "oci-layout://sandpit-base@<digest>". sb is the builder sandbox when it
// runs from the base image: then the store has the image. If not, sb is nil,
// and the daemon pulls the image when the store does not have it. When the
// CLI cannot read the store, for example because the daemon is on another
// computer, the build downloads the base image again: sendBase then checks
// the network policy for the registry of the base image, and returns
// "docker-image://<base>".
func (a *app) sendBase(ctx context.Context, c *client.Client, v daemonView, name, base string, sb *api.Sandbox) (string, error) {
	digest := ""
	err := errors.New("the template store has no copy of the base image")
	if c.Remote() {
		err = errors.New("the template store is on the server, and this computer cannot read it")
	} else {
		if sb != nil && sb.Template.Digest != nil {
			digest = *sb.Template.Digest
		}
		if digest == "" {
			if t := a.findTemplate(ctx, c, base); t != nil {
				digest = t.Digest
			}
		}
		if digest == "" && sb == nil {
			a.infof("Pulling the base image %s...", clean(base))
			op, perr := a.pullTemplate(ctx, c, base)
			switch {
			case ctx.Err() != nil:
				return "", ctx.Err()
			case perr != nil:
				err = perr
			case op.Template != nil:
				digest = op.Template.Digest
			}
		}
	}
	if digest != "" {
		a.infof("Copying the base image %s from the template store into the builder...", clean(base))
		if err = a.sendLayout(ctx, c, name, v.storeDir, digest); err == nil {
			return "oci-layout://" + officialtemplates.BaseContext + "@" + digest, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	a.infof("The build downloads the base image %s again: %s.", clean(base), strings.TrimSuffix(oneLine(err.Error()), "."))
	hosts, herr := officialtemplates.BaseHosts(base)
	if herr != nil {
		return "", herr
	}
	if err := a.checkBuildHosts(ctx, c, name, "the download of the base image", hosts); err != nil {
		return "", err
	}
	return "docker-image://" + base, nil
}

// storeDesc is a descriptor in a manifest of the template store.
type storeDesc struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// storeManifest is the part of an image manifest that the CLI reads.
type storeManifest struct {
	MediaType string      `json:"mediaType"`
	Config    storeDesc   `json:"config"`
	Layers    []storeDesc `json:"layers"`
}

// parseStoreManifest checks a manifest blob of the template store and
// returns the manifest. The store keeps the manifest of one platform,
// never an index.
func parseStoreManifest(raw []byte) (storeManifest, error) {
	var m storeManifest
	if len(raw) > maxStoreManifest {
		return m, errors.New("the manifest is too big")
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, errors.New("the manifest is not valid JSON")
	}
	switch m.MediaType {
	case "", "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json":
	default:
		return m, errors.New("the manifest has an unknown media type")
	}
	if !validDigest(m.Config.Digest) || m.Config.Size < 0 {
		return m, errors.New("the manifest has no valid config")
	}
	if len(m.Layers) == 0 || len(m.Layers) > maxStoreLayers {
		return m, fmt.Errorf("the manifest has %d layers", len(m.Layers))
	}
	for _, l := range m.Layers {
		if !validDigest(l.Digest) || l.Size < 0 {
			return m, errors.New("the manifest has a layer with no valid digest")
		}
	}
	return m, nil
}

// validDigest accepts "sha256:" and 64 lower-case hex digits.
func validDigest(d string) bool {
	h, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil && strings.ToLower(h) == h
}

// sendLayout copies the image with the manifest digest digest from the
// template store folder storeDir to /work/sandpit-base of the sandbox, as
// an OCI image layout with only this image. It reads the blobs of the
// store, so it works only when the CLI can read the folder of the daemon.
func (a *app) sendLayout(ctx context.Context, c *client.Client, sandbox, storeDir, digest string) error {
	if storeDir == "" {
		return errors.New("the daemon does not name its template folder")
	}
	if !validDigest(digest) {
		return errors.New("the base image has no valid digest")
	}
	blobs := filepath.Join(storeDir, "layout", "blobs", "sha256")
	blobPath := func(d string) string { return filepath.Join(blobs, strings.TrimPrefix(d, "sha256:")) }
	f, err := os.Open(blobPath(digest))
	if err != nil {
		return fmt.Errorf("the CLI cannot read the template store: %w", errors.Unwrap(err))
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStoreManifest+1))
	f.Close()
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(raw); "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return errors.New("the manifest in the template store does not have its digest")
	}
	m, err := parseStoreManifest(raw)
	if err != nil {
		return err
	}
	blobsList := append([]storeDesc{m.Config}, m.Layers...)
	for _, b := range blobsList {
		fi, err := os.Stat(blobPath(b.Digest))
		if err != nil {
			return fmt.Errorf("the CLI cannot read the template store: %w", errors.Unwrap(err))
		}
		if !fi.Mode().IsRegular() || fi.Size() != b.Size {
			return fmt.Errorf("the blob %s in the template store has the wrong size", b.Digest)
		}
	}
	mediaType := m.MediaType
	if mediaType == "" {
		mediaType = "application/vnd.oci.image.manifest.v1+json"
	}
	index, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     []storeDesc{{MediaType: mediaType, Digest: digest, Size: int64(len(raw))}},
	})
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(writeLayoutTar(pw, officialtemplates.BaseContext, index, digest, raw, blobsList, blobPath))
	}()
	err = c.CopyTo(ctx, sandbox, "/work", pr)
	pr.CloseWithError(errors.New("upload ended"))
	return err
}

// writeLayoutTar writes an OCI image layout as a tar stream into the folder
// dir: oci-layout, index.json, the manifest and the blobs.
func writeLayoutTar(w io.Writer, dir string, index []byte, digest string, manifest []byte, blobs []storeDesc, blobPath func(string) string) error {
	tw := tar.NewWriter(w)
	for _, d := range []string{dir, path.Join(dir, "blobs"), path.Join(dir, "blobs", "sha256")} {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755}); err != nil {
			return err
		}
	}
	file := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := file(path.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`)); err != nil {
		return err
	}
	if err := file(path.Join(dir, "index.json"), index); err != nil {
		return err
	}
	blobName := func(d string) string { return path.Join(dir, "blobs", "sha256", strings.TrimPrefix(d, "sha256:")) }
	if err := file(blobName(digest), manifest); err != nil {
		return err
	}
	done := map[string]bool{digest: true}
	for _, b := range blobs {
		if done[b.Digest] {
			continue
		}
		done[b.Digest] = true
		f, err := os.Open(blobPath(b.Digest))
		if err != nil {
			return err
		}
		err = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: blobName(b.Digest), Mode: 0o644, Size: b.Size})
		if err == nil {
			var n int64
			n, err = io.Copy(tw, io.LimitReader(f, b.Size))
			if err == nil && n != b.Size {
				err = fmt.Errorf("the blob %s in the template store is shorter than its size", b.Digest)
			}
		}
		f.Close()
		if err != nil {
			return err
		}
	}
	return tw.Close()
}
